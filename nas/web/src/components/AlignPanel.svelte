<script module lang="ts">
  // 換句時面板會重開；波形只解碼一次（只留最近一首）
  let cache: { url: string; peaks: Float32Array } | null = null
  const RATE = 100 // 波形資料每秒幾格

  async function loadPeaks(urls: string[]) {
    if (cache && urls.includes(cache.url)) return cache.peaks
    const ctx = new AudioContext()
    try {
      for (const url of urls) {
        try {
          const res = await fetch(url)
          if (!res.ok) continue
          const buf = await ctx.decodeAudioData(await res.arrayBuffer())
          const data = buf.getChannelData(0)
          const step = buf.sampleRate / RATE
          const peaks = new Float32Array(Math.ceil(data.length / step))
          let max = 0
          for (let i = 0; i < data.length; i++) {
            const k = Math.floor(i / step)
            const v = Math.abs(data[i])
            if (v > peaks[k]) peaks[k] = v
            if (v > max) max = v
          }
          if (max) for (let k = 0; k < peaks.length; k++) peaks[k] /= max
          cache = { url, peaks }
          return peaks
        } catch {
          /* 這個格式解不開：試下一個 */
        }
      }
      return null
    } finally {
      ctx.close()
    }
  }

  /** 一步之前的樣子：字的切法與時間、敲到第幾個字。 */
  export type AlignStep = { words: Beat[]; next: number }
</script>

<script lang="ts">
  // 手動對齊（AI 對不上的時候）：邊聽邊敲每個字的開唱點（敲拍子），或在波形上拉這一句的範圍與字的界線；
  // 前後一句只顯示、不能拉。一個詞想分開設定時可以切開（切開後每一段就是一個「字」）。沒在敲拍子時循環播放這句的前後一秒。只改這裡的複本，換句或儲存時才交給播放畫面。
  import { onMount, untrack } from 'svelte'
  import { cellsOf, kanaSpans, piecesOf, toggleCut, type Beat, type Span } from '../lib/beats'
  import type { History } from '../lib/history.svelte'
  import Icon from './Icon.svelte'
  import UndoButtons from './UndoButtons.svelte'

  type Line = { index: number; text: string; words: Beat[]; rubies: Span[]; editable: boolean }
  let props: {
    line: Line
    /** 這一句的復原紀錄（換到別句再回來還在） */
    history: History<AlignStep>
    prev?: Line
    next?: Line
    /** 人聲的網址（依序試到能解碼的為止） */
    audio: string[]
    duration: number
    now: number
    paused: boolean
    /** 其他句子已經改過、還沒儲存 */
    edited: boolean
    busy: boolean
    time: () => number
    seek: (t: number) => void
    play: () => void
    pause: () => void
    onpick: (index: number) => void
    onsave: () => void
    oncancel: () => void
  } = $props()

  const original = untrack(() => props.line.words.map((w) => ({ ...w })))
  const label = (w: Beat) => w.kana ?? w.text.trim()
  let words = $state<Beat[]>(original.map((w) => ({ ...w })))
  let n = $derived(words.length)
  let changed = $derived(
    n !== original.length || words.some((w, i) => w.text !== original[i].text || w.kana !== original[i].kana || w.start !== original[i].start || w.end !== original[i].end),
  )

  /** 改過的話回傳逐字時間。 */
  export const result = () => (changed ? $state.snapshot(words) : null)

  const r3 = (x: number) => Math.round(x * 1000) / 1000
  const MIN = 0.08 // 被推擠的字至少留這麼長
  const BAR = 22 // 上緣整句橫條的高度

  let peaks = $state.raw<Float32Array | null>(null)
  let waveState = $state<'loading' | 'ready' | 'failed'>('loading')
  let canvas = $state<HTMLCanvasElement>()
  let width = $state(0)

  // 看得到的範圍：拉的時候固定，放開才重算
  function frame() {
    const start = words[0].start
    const end = words[n - 1].end
    const before = props.prev?.words.at(-1)?.end
    const after = props.next?.words[0]?.start
    const from = Math.min(start - 1.5, before === undefined ? Infinity : Math.max(before - 1, start - 8))
    const to = Math.max(end + 1.5, after === undefined ? -Infinity : Math.min(after + 1, end + 8))
    return { from: Math.max(0, from), to }
  }
  let view = $state(untrack(frame))
  let pps = $derived(width / (view.to - view.from))
  const xOf = (t: number) => (t - view.from) * pps
  const tOf = (x: number) => Math.min(view.to, Math.max(view.from, view.from + x / pps))

  // ---- 切開 / 合併 ----
  let cutting = $state(false)
  // 對時的文字和歌詞可能差在空白：以對時的為準（差了就對不上讀音，改成照字切）
  const text = original.map((w) => w.text).join('')
  const known = untrack(() => (text === props.line.text ? props.line.rubies : []))
  let rubies = $derived(kanaSpans(words, known))
  let cells = $derived(cellsOf(text, rubies))
  // 國語一個字就是一段，沒有東西可以切
  let cuttable = $derived(
    cells.filter((c) => c.label.trim()).length > n ||
    /[^\p{Script=Han}\s]{2}/u.test(text) ||
    rubies.some((_, k) => cells.filter((c) => c.span === k).length > 1),
  )
  let cuts = $derived(new Set(piecesOf(words, cells, rubies).map((p) => p.at)))
  // 以空白分組（空白的地方本來就是分開的），組裡再分成有讀音的詞和其他字
  let groups = $derived.by(() => {
    const out: { span: number; cells: { label: string; at: number }[] }[][] = [[]]
    cells.forEach((c, at) => {
      if (!c.label.trim()) return void out.push([])
      const g = out.at(-1)!
      if (!g.length || g.at(-1)!.span !== c.span) g.push({ span: c.span, cells: [] })
      g.at(-1)!.cells.push({ label: c.label, at })
    })
    return out.filter((g) => g.length)
  })

  function toggle(at: number) {
    props.history.record(step(0))
    next = 0
    words = toggleCut($state.snapshot(words), text, rubies, at)
  }

  // ---- 復原 ----
  const step = (at = next): AlignStep => ({ words: $state.snapshot(words), next: at })

  export function undo(way: 'undo' | 'redo') {
    if (drag || props.busy) return
    const was = next
    const s = props.history.step(way, () => step())
    if (!s) return
    words = s.words.map((w) => ({ ...w }))
    next = s.next
    view = frame()
    // 敲錯退回來：從那個字前面一點重播，接著再敲
    if (next > n) return
    if (was || next) seek(Math.max(0, words[Math.max(0, next - 1)].start - 1.5))
    else if (props.time() >= loopTo()) seek(loopFrom())
  }

  // ---- 敲拍子 ----
  let next = $state(0) // 下一次按下是第幾個字開唱；n = 整句唱完；n + 1 = 敲完了
  let tapping = $derived(next > 0 && next <= n) // 敲到一半不循環

  /** 從第 from 個字起整理成不重疊、不倒退。 */
  function tidy(from: number) {
    for (let i = Math.max(1, from); i < n; i++) {
      const w = words[i]
      const prev = words[i - 1]
      w.start = Math.max(w.start, prev.start)
      prev.end = Math.min(prev.end, w.start)
      w.end = Math.max(w.end, w.start)
    }
  }

  export function tap() {
    cutting = false
    if (props.paused) return props.play() // 暫停時按是開始播，不記時間
    if (next > n) return
    props.history.record(step())
    const k = next
    let t = r3(props.time())
    if (k < n) {
      if (k > 0) {
        t = Math.max(t, r3(words[k - 1].start + 0.02))
        words[k - 1].end = t
      }
      words[k].start = t
      words[k].end = Math.max(words[k].end, r3(t + 0.1))
      tidy(k + 1)
    } else {
      words[n - 1].end = Math.max(t, r3(words[n - 1].start + 0.05))
      view = frame()
    }
    next = k + 1
  }

  /** 從第 k 個字重敲：退回它前面一點開始播。 */
  function from(k: number) {
    next = k
    seek(Math.max(0, words[Math.max(0, k - 1)].start - 1.5))
    props.play()
  }

  // ---- 循環播放 ----
  const loopFrom = () => Math.max(0, words[0].start - 1)
  const loopTo = () => Math.min(words[n - 1].end + 1, (props.duration || Infinity) - 0.1)
  let last = 0 // 上一次看到的播放位置：只有播著跨過結尾才跳回去，自己拉到後面聽的不跳

  function seek(t: number) {
    last = t
    props.seek(t)
  }

  $effect(() => {
    void props.now
    untrack(() => {
      // 位置要讀現在的（剛跳播時 now 還是舊的）
      const t = props.time()
      const to = loopTo()
      const crossed = last < to && t >= to && t - last < 1.5
      // 原本看得到、播著播著走出去的才翻頁（剛開面板、剛跳播不算）
      const left = last >= view.from && last <= view.to && Math.abs(t - last) < 2.5 && (t < view.from || t > view.to)
      last = t
      if (drag || props.paused) return
      if (crossed && !tapping) return seek(loopFrom())
      // 播到看得到的範圍外：波形翻頁
      const span = view.to - view.from
      if (left) view = { from: Math.max(0, t - span * 0.1), to: Math.max(0, t - span * 0.1) + span }
    })
  })

  onMount(() => {
    props.pause()
    seek(loopFrom())
    props.play()
    loadPeaks(props.audio).then((p) => {
      peaks = p
      waveState = p ? 'ready' : 'failed'
    })
  })

  // ---- 波形上拖曳 ----
  // 字的時間攤平成 [開頭0, 結尾0, 開頭1, …]；edge 是拖的那一格，both 表示和下一格相接、一起動
  type Drag =
    | { kind: 'seek' }
    | { kind: 'move' | 'edge'; x: number; from: number[]; edges: { i: number; both: boolean }[]; moved: boolean }
  let drag: Drag | null = null

  const times = () => words.flatMap((w) => [w.start, w.end])

  function apply(t: number[]) {
    words.forEach((w, k) => {
      w.start = r3(t[k * 2])
      w.end = r3(t[k * 2 + 1])
    })
  }

  function edgesAt(x: number, y: number, slack: number) {
    const t = times()
    const found: { i: number; both: boolean; d: number }[] = []
    for (let i = 0; i < t.length; i++) {
      const both = i % 2 === 1 && i + 1 < t.length && t[i + 1] - t[i] < 0.001
      const d = Math.abs(xOf(t[i]) - x)
      // 上緣橫條上只有整句的頭尾能拉，中間留給整句移動
      if (d <= slack && (y >= BAR || i === 0 || (both ? i + 1 : i) === t.length - 1)) found.push({ i, both, d })
      if (both) i++
    }
    const best = Math.min(...found.map((e) => e.d))
    return found.filter((e) => e.d - best < 1)
  }

  const onBar = (x: number, y: number) => y < BAR && x >= xOf(words[0].start) && x <= xOf(words[n - 1].end)

  function down(e: PointerEvent) {
    canvas!.setPointerCapture(e.pointerId)
    const edges = edgesAt(e.offsetX, e.offsetY, e.pointerType === 'touch' ? 14 : 7)
    if (edges.length) drag = { kind: 'edge', x: e.offsetX, from: times(), edges, moved: false }
    else if (onBar(e.offsetX, e.offsetY)) drag = { kind: 'move', x: e.offsetX, from: times(), edges, moved: false }
    else {
      drag = { kind: 'seek' }
      next = 0 // 在波形上操作就是不敲了，回到循環
      seek(tOf(e.offsetX))
    }
  }

  function move(e: PointerEvent) {
    if (!drag) {
      canvas!.style.cursor = edgesAt(e.offsetX, e.offsetY, 7).length ? 'ew-resize' : onBar(e.offsetX, e.offsetY) ? 'grab' : 'text'
      return
    }
    if (drag.kind === 'seek') return seek(tOf(e.offsetX))
    const dx = e.offsetX - drag.x
    if (!drag.moved && Math.abs(dx) < 3) return
    if (!drag.moved) props.history.record(step(0))
    drag.moved = true
    const t = [...drag.from]
    if (drag.kind === 'move') {
      const d = Math.min(view.to - t[t.length - 1], Math.max(view.from - t[0], dx / pps))
      return apply(t.map((v) => v + d))
    }
    // 好幾條線疊在一起（零長度的字）：往右拖拿最後面那條，往左拖拿最前面那條
    if (drag.edges.length > 1) drag.edges = [drag.edges.at(dx > 0 ? -1 : 0)!]
    const { i, both } = drag.edges[0]
    const last = both ? i + 1 : i
    t[i] = t[last] = tOf(e.offsetX)
    // 拉過頭就把旁邊的字一起推走（每次從拖之前的時間算，拉回來會復原）
    const gap = (k: number) => (k % 2 === 1 ? MIN : 0) // k 和 k-1 之間最少隔多久
    for (let k = last + 1; k < t.length; k++) t[k] = Math.max(t[k], t[k - 1] + gap(k))
    for (let k = i - 1; k >= 0; k--) t[k] = Math.min(t[k], t[k + 1] - gap(k + 1))
    if (t[0] >= 0) apply(t)
  }

  function up() {
    const d = drag
    drag = null
    if (!d || d.kind === 'seek') return
    next = 0
    if (!d.moved) return seek(tOf(d.x))
    view = frame()
    if (props.time() >= loopTo()) seek(loopFrom()) // 範圍拉到播放位置前面了
  }

  $effect(() => {
    const c = canvas
    if (!c || !width) return
    const dpr = window.devicePixelRatio || 1
    const h = c.clientHeight
    c.width = width * dpr
    c.height = h * dpr
    const g = c.getContext('2d')!
    g.scale(dpr, dpr)
    const css = getComputedStyle(c)
    const color = (name: string) => css.getPropertyValue(name)
    const block = (from: number, to: number, fill: string, alpha: number, y = 0, height = h) => {
      g.fillStyle = color(fill)
      g.globalAlpha = alpha
      g.fillRect(xOf(from), y, (to - from) * pps, height)
      g.globalAlpha = 1
    }

    for (const l of [props.prev, props.next]) {
      if (!l?.words.length) continue
      block(l.words[0].start, l.words.at(-1)!.end, '--muted', 0.16)
      block(l.words[0].start, l.words.at(-1)!.end, '--muted', 0.3, 0, BAR)
    }
    words.forEach((w, i) => block(w.start, w.end, '--accent', tapping && i === next ? 0.35 : i % 2 ? 0.1 : 0.2))
    block(words[0].start, words[n - 1].end, '--accent', 0.5, 0, BAR)

    if (peaks) {
      g.fillStyle = color('--muted')
      const room = h - BAR - 24
      for (let x = 0; x < width; x++) {
        // 一個 px 可能蓋好幾格：取最大的
        let v = 0
        for (let k = Math.floor(tOf(x) * RATE); k <= tOf(x + 1) * RATE; k++) v = Math.max(v, peaks[k] ?? 0)
        const bar = Math.max(1, v * room)
        g.fillRect(x, BAR + 22 + (room - bar) / 2, 1, bar)
      }
    }

    g.fillStyle = color('--accent')
    for (const w of words) for (const t of [w.start, w.end]) g.fillRect(xOf(t) - 1, BAR, 2, h - BAR)
    g.font = `13px ${color('--lyric-font')}`
    const write = (w: Beat, fill: string) => {
      const room = (w.end - w.start) * pps
      if (room < 8) return
      g.fillStyle = color(fill)
      g.fillText(label(w), xOf(w.start) + 3, BAR + 15, room - 4)
    }
    for (const w of words) write(w, '--text')
    for (const l of [props.prev, props.next]) for (const w of l?.words ?? []) write(w, '--muted')

    g.fillStyle = color('--err')
    const x = xOf(props.now)
    g.fillRect(x - 1, 0, 2, h)
    g.beginPath()
    g.arc(x, h - 6, 6, 0, Math.PI * 2)
    g.fill()
  })

  const fill = (w: Beat) => (w.end <= w.start ? (props.now >= w.end ? 100 : 0) : Math.min(1, Math.max(0, (props.now - w.start) / (w.end - w.start))) * 100)
</script>

{#snippet knife(at: number)}
  {@const on = cuts.has(at)}
  <button type="button" class:on title={on ? '合併' : '切開'} aria-label={on ? '合併' : '切開'} onclick={() => toggle(at)}></button>
{/snippet}

{#snippet neighbor(l: Line | undefined)}
  {#if l}
    <button type="button" class="align-neighbor" disabled={!l.editable || props.busy} title="改這一句" onclick={() => props.onpick(l.index)}
      ><span class="line-no">{l.index + 1}</span><span class="ellipsis">{l.text}</span></button
    >
  {:else}<div class="align-neighbor"></div>{/if}
{/snippet}

<div class="align-panel">
  <div>
    {@render neighbor(props.prev)}
    <div class="align-current">
      <span class="line-no">{props.line.index + 1}</span>
      {#if cutting}
        <span class="align-chars">
          {#each groups as g}
            <span class="align-group">
              {#each g as part, p}
                {#if p}{@render knife(part.cells[0].at)}{/if}
                <span class="align-part">
                  <span>
                    {#each part.cells as c, j}
                      {#if j}{@render knife(c.at)}{/if}<span>{c.label}</span>
                    {/each}
                  </span>
                  {#if part.span >= 0}<small>{Array.from(text).slice(rubies[part.span].start, rubies[part.span].end).join('')}</small>{/if}
                </span>
              {/each}
            </span>
          {/each}
        </span>
      {:else}
        <span class="align-words">
          {#each words as w, k}
            <button type="button" class:next={tapping && k === next} title="從這個字重敲" style="--p:{fill(w)}%" onclick={() => from(k)}>{label(w) || '␣'}</button>
          {/each}
        </span>
      {/if}
      {#if cuttable}
        <button type="button" class="btn small" class:on={cutting} aria-pressed={cutting} title="把一個詞切成幾段分開設定；點字中間的線切開或合併" onclick={() => (cutting = !cutting)}
          ><Icon name="cut" />切開</button
        >
      {/if}
    </div>
    {@render neighbor(props.next)}
  </div>
  <div class="align-wave" bind:clientWidth={width}>
    <canvas
      bind:this={canvas}
      aria-label="波形：拉直線調整字的時間，拉上緣橫條移動整句，其他地方點或拖可以跳播"
      title={'拉直線：調整字的時間\n拉上緣橫條：整句移動\n其他地方點或拖：跳播'}
      onpointerdown={down}
      onpointermove={move}
      onpointerup={up}
      onpointercancel={() => (drag = null)}
    ></canvas>
    {#if waveState !== 'ready'}<span class="align-wave-state">{waveState === 'loading' ? '讀取波形…' : '讀不到波形'}</span>{/if}
  </div>
  <button type="button" class="btn primary align-tap" disabled={!props.paused && next > n} onclick={tap}>
    {#if props.paused}<Icon name="play" />播放
    {:else if next < n}「{label(words[next])}」開唱
    {:else if next === n}整句唱完
    {:else}敲完了{/if}
    <kbd class="desk-only">空白鍵</kbd>
  </button>
  <div class="align-foot">
    <UndoButtons history={props.history} disabled={props.busy} onstep={undo} />
    <button type="button" class="btn" disabled={props.busy} onclick={props.oncancel}>取消</button>
    <button type="button" class="btn primary" disabled={props.busy || !(changed || props.edited)} onclick={props.onsave}>儲存</button>
  </div>
</div>
