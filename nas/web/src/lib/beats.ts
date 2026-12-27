// 逐字時間的切法。一段（Beat）通常是一個詞；手動對齊可以切細。有假名的漢字照讀音一拍一拍切：
// 第一段帶著整個詞的文字，後面幾段文字是空的，各自的 kana 記是哪幾拍（心 → {心,こ}{'',こ}{'',ろ}）。
// worker 的 subtitles.join_kana 用同樣的規則。
export type Beat = { text: string; kana?: string; start: number; end: number }
export type Span = { start: number; end: number; ruby: string }

const SMALL_KANA = new Set('ゃゅょぁぃぅぇぉゎャュョァィゥェォヮ')

/** 讀音切成一拍一拍（拗音的小假名跟著前一個字）。 */
export function morae(reading: string) {
  const units: string[] = []
  for (const c of Array.from(reading)) {
    if (SMALL_KANA.has(c) && units.length) units[units.length - 1] += c
    else units.push(c)
  }
  return units
}

/** 把照假名切開的幾段合回一個詞，原本的幾段放在 kana。 */
export function joinKana(words: Beat[]) {
  const out: { text: string; start: number; end: number; kana?: Beat[] }[] = []
  for (const w of words) {
    const last = out.at(-1)
    if (!w.text && w.kana && last?.kana) {
      last.kana.push(w)
      last.end = w.end
    } else out.push({ text: w.text, start: w.start, end: w.end, ...(w.kana ? { kana: [w] } : {}) })
  }
  return out
}

/** 每一拍的時間（一段裡有好幾拍的平均分）。 */
export const moraTimes = (kana: Beat[]) =>
  kana.flatMap((b) => {
    const units = morae(b.kana!)
    const d = (b.end - b.start) / units.length
    return units.map((text, k) => ({ text, s: b.start + d * k, e: b.start + d * (k + 1) }))
  })

/** 唱到整段的 f（0–1）是什麼時候。 */
function timeAt(times: { s: number; e: number }[], f: number) {
  const pos = f * times.length
  const k = Math.min(Math.floor(pos), times.length - 1)
  return times[k].s + (pos - k) * (times[k].e - times[k].s)
}

/** 一個詞分給它的 n 個字元的時間。 */
export function spread(w: { start: number; end: number; kana?: Beat[] }, n: number) {
  const times = w.kana ? moraTimes(w.kana) : [{ s: w.start, e: w.end }]
  return Array.from({ length: n }, (_, k) => ({ s: timeAt(times, k / n), e: timeAt(times, (k + 1) / n) }))
}

// ---- 切開 / 合併 ----

/** 可以照假名切的讀音：已經照漢字切開、又切在一拍中間的（明|日，あした）先照漢字切，合併之後才照假名，免得弄丟原本的切點。 */
export function kanaSpans(words: Beat[], spans: Span[]) {
  const at: number[] = []
  let char = 0
  for (const w of joinKana(words)) at.push((char += Array.from(w.text).length))
  return spans.filter((s) => !at.some((c) => s.start < c && c < s.end && ((c - s.start) * morae(s.ruby).length) % (s.end - s.start) !== 0))
}

/** 能切的最小單位：有讀音的漢字是一拍，其他是一個字元。span 是第幾段讀音。 */
export type Cell = { label: string; char: number; span: number }
type Piece = { at: number; start: number; end: number } // 從第 at 格開始

export function cellsOf(text: string, spans: Span[]) {
  const cells: Cell[] = []
  const chars = Array.from(text)
  for (let i = 0; i < chars.length; ) {
    const k = spans.findIndex((s) => s.start === i && s.end > i)
    if (k < 0) cells.push({ label: chars[i], char: i++, span: -1 })
    else {
      for (const label of morae(spans[k].ruby)) cells.push({ label, char: i, span: k })
      i = spans[k].end
    }
  }
  return cells
}

export function piecesOf(words: Beat[], cells: Cell[], spans: Span[]) {
  const out: Piece[] = []
  const add = (at: number, w: { start: number; end: number }) => {
    const last = out.at(-1)
    if (last && at <= last.at) last.end = w.end
    else if (at >= cells.length) last!.end = w.end
    else out.push({ at, start: w.start, end: w.end })
  }
  const cellAt = (char: number) => {
    const k = spans.findIndex((s) => s.start < char && char < s.end)
    if (k < 0) return cells.findIndex((c) => c.char >= char)
    const { start, end, ruby } = spans[k]
    return cells.findIndex((c) => c.span === k) + Math.round(((char - start) / (end - start)) * morae(ruby).length)
  }
  let char = 0
  for (const w of joinKana(words)) {
    const n = Array.from(w.text).length
    const k = w.kana ? spans.findIndex((s) => s.start >= char && s.end <= char + n && s.ruby === w.kana!.map((b) => b.kana).join('')) : -1
    if (k < 0) add(cellAt(char), w)
    else {
      let at = cells.findIndex((c) => c.span === k)
      w.kana!.forEach((b, j) => {
        add(j ? at : cellAt(char), b)
        at += morae(b.kana!).length
      })
    }
    char += n
  }
  if (out.length) out[0].at = 0
  return out
}

const sung = (c: Cell) => c.label.trim() !== ''

/** 在第 at 格前面切開（時間依格數分）。 */
function cut(pieces: Piece[], cells: Cell[], at: number) {
  const k = pieces.findLastIndex((p) => p.at <= at)
  const p = pieces[k]
  if (p.at === at) return
  const count = (a: number, b: number) => cells.slice(a, b).filter(sung).length
  const all = count(p.at, pieces[k + 1]?.at ?? cells.length)
  const t = Math.round((p.start + ((p.end - p.start) * count(p.at, at)) / all) * 1000) / 1000
  pieces.splice(k, 1, { ...p, end: t }, { at, start: t, end: p.end })
}

function join(pieces: Piece[], at: number) {
  const k = pieces.findIndex((p) => p.at === at)
  if (k > 0) pieces.splice(k - 1, 2, { ...pieces[k - 1], end: pieces[k].end })
}

/** 第 at 格（cellsOf 的順序）前面切開；已經切開的話合併。 */
export function toggleCut(words: Beat[], text: string, spans: Span[], at: number): Beat[] {
  const cells = cellsOf(text, spans)
  const pieces = piecesOf(words, cells, spans)
  const range = spans.map((_, k) => [cells.findIndex((c) => c.span === k), cells.findLastIndex((c) => c.span === k) + 1])
  // 切的地方不是剛好在兩個漢字之間的讀音：要照假名記
  const byKana = (k: number) => {
    const [a, b] = range[k]
    const n = spans[k].end - spans[k].start
    return pieces.some((p) => p.at > a && p.at < b && ((p.at - a) * n) % (b - a) !== 0)
  }
  if (pieces.some((p) => p.at === at)) {
    // 和旁邊的字合併：讀音裡面切開的也一起合起來
    spans.forEach((_, k) => {
      const [a, b] = range[k]
      if ((at === a || at === b) && byKana(k)) for (let i = a + 1; i < b; i++) join(pieces, i)
    })
    join(pieces, at)
  } else cut(pieces, cells, at)

  // 照假名切的詞自成一組：和前後的字分開（空白、標點留在一起）
  const kana = spans.map((_, k) => byKana(k))
  const letter = (c?: Cell) => Boolean(c && /[\p{L}\p{N}]/u.test(c.label))
  range.forEach(([a, b], k) => {
    if (!kana[k]) return
    if (letter(cells[a - 1])) cut(pieces, cells, a)
    if (letter(cells[b])) cut(pieces, cells, b)
  })

  const chars = Array.from(text)
  // 這一格從第幾個字元開始
  const charAt = (i: number) => {
    if (i >= cells.length) return chars.length
    const { char, span } = cells[i]
    if (span < 0) return char
    const [a, b] = range[span]
    return char + Math.floor(((i - a) * (spans[span].end - spans[span].start)) / (b - a))
  }
  const out: Beat[] = []
  let group = -1
  pieces.forEach((p, i) => {
    const to = pieces[i + 1]?.at ?? cells.length
    const inside = cells.slice(p.at, to).filter((c) => c.span >= 0 && kana[c.span])
    if (!inside.length) {
      group = -1
      return out.push({ text: chars.slice(charAt(p.at), charAt(to)).join(''), start: p.start, end: p.end })
    }
    const k = inside[0].span
    let word = ''
    if (k !== group) {
      let j = i
      while (j + 1 < pieces.length && pieces[j + 1].at < range[k][1]) j++
      word = chars.slice(charAt(p.at), charAt(pieces[j + 1]?.at ?? cells.length)).join('')
    }
    group = k
    out.push({ text: word, kana: inside.map((c) => c.label).join(''), start: p.start, end: p.end })
  })
  return out
}
