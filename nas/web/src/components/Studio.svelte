<script lang="ts">
  // 播放畫面：左邊播放影片，右邊歌詞清單，可以邊聽邊改歌詞、演唱者、時間、讓 AI 重對。
  // 播放沒燒字幕的版本時，網頁即時畫逐字填色的字幕（含假名、翻譯、演唱者顏色），調整後立刻看得到；
  // 已燒字幕的成品不另外疊字幕，一調整就自動切到伴奏預覽。
  import { onMount, tick } from 'svelte'
  import { api, enc, type EditorLine, type JobSummary, type LyricsViews, type QAView, type RetimeResult, type TimingView } from '../lib/api'
  import { menu } from '../lib/menu.svelte'
  import { choose, MODES, plan, TRACKS, type Mode, type Track } from '../lib/playback'
  import { prefs } from '../lib/prefs.svelte'
  import { store } from '../lib/state.svelte'
  import { ui, type StudioOpts } from '../lib/ui.svelte'
  import { joinKana, morae, moraTimes, spread, type Beat, type Span } from '../lib/beats'
  import { fmtClock, nextSinger, sameText } from '../lib/util'
  import { History, historyKey } from '../lib/history.svelte'
  import AlignPanel, { type AlignStep } from './AlignPanel.svelte'
  import Icon from './Icon.svelte'
  import UndoButtons from './UndoButtons.svelte'

  let props: { id: string; opts: StudioOpts } = $props()
  // 一個元件只對應一首歌（App 用 {#key}）：關閉時外面會先把 ui.* 清空，props 也會跟著變空，所以開啟時就記下來
  // svelte-ignore state_referenced_locally
  const { id, opts } = props
  let song = $derived(store.songs.get(id)!)

  const SUB_PREVIEW = 4 // 還沒開始唱時，提前幾秒先顯示第一句
  const SUB_LONG_GAP = 8 // 兩句之間空這麼久算間奏：唱完 SUB_LINGER 秒後先收起來
  const SUB_LINGER = 2
  const BREAK_GAP = 6 // 和 worker 的 subtitles.Style.break_gap 相同：句間超過這麼久算新的一段
  const BASE_RATIO = 0.075
  const FONT_SCALE = 0.69 // 讀不到字型的縮放時用 Noto Sans CJK 的值

  let lines = $state<EditorLine[]>([])
  let language = $state<string | null>(null)
  let pendingReadings = $state(0) // 自動讀音還沒算好的句數（AI 伺服器算好會通知）
  let timing = $state<TimingView['lines']>([])
  let qa = $state(new Map<number, QAView['lines'][number]>())
  // 播放的版本：字幕（模擬 / 燒錄）× 聲音（伴唱 / 人聲 / 原始影片）；聲音不是畫面本身的時候，畫面靜音、另外播放（extAudio）
  let mode = $state<Mode>('burned')
  let track = $state<Track>('instrumental')
  let extAudio = $state(false)
  let holding = false // 畫面暫停在等另外播放的聲音載入（使用者是要播放的）
  let sheetOpen = $state(false) // 手機：「⋯」打開的面板（標題列、版本、速度、音量、提示都收在裡面）
  let audio = $state<HTMLAudioElement>()
  let selected = $state(0)
  let playing = $state(-1)
  // 沒有句子在唱時（前奏、間奏、尾奏）現在位置在第幾句前面（= 句數是最後一句之後；-1 = 有句子在唱）
  let gap = $state(-1)
  let list = $state<HTMLElement>()
  let mark = $state<HTMLElement>()
  let away = $state(false) // 現在位置捲出歌詞欄了
  let follow = $state(prefs.studioFollow)
  let retimed = $state(false)
  let textChanged = $state(false)
  // 還沒儲存的調整（按「儲存」才送出，避免誤觸）：時間的調整（移動、AI 重對的結果）依序記在 ops，
  // NAS 用 dry run 算出預覽（連鎖推動和存檔時相同）；文字、演唱者記在 edits。saved* 是 NAS 上目前的內容，復原時用
  type TimingOp = { line: number; delta?: number; retime?: RetimeResult; words?: Beat[] }
  let ops = $state<TimingOp[]>([])
  let edits = $state(new Map<number, { text?: string; singer?: string }>())
  let savedLines: EditorLine[] = []
  let savedTiming = $state<TimingView['lines']>([])
  let saving = $state(false)
  /** 和存檔不同的句子（時間變了，或文字、演唱者改了）。 */
  let draftLines = $derived.by(() => {
    const out = new Set(edits.keys())
    timing.forEach((t, i) => {
      const s = savedTiming[i]
      const moved = (a: { start: number; end: number }, b?: { start: number; end: number }) =>
        !b || Math.abs(a.start - b.start) > 0.0005 || Math.abs(a.end - b.end) > 0.0005
      if (moved(t, s) || t.words.length !== s.words.length || t.words.some((w, k) => moved(w, s.words[k]))) out.add(i)
    })
    return out
  })
  let draftCount = $derived(draftLines.size)
  let dirty = $derived(ops.length > 0 || edits.size > 0)
  // 復原：每一步之前的草稿與剪頭尾；line 是那一步改的句子（-1 = 不是單一句）。儲存或重新讀取後重新開始記
  type Step = { line: number; ops: TimingOp[]; edits: typeof edits; timing: typeof timing; trim: [number, number]; status: string }
  const history = new History<Step>()
  let previewing = $state(false)
  let editingText = $state<number | null>(null)
  let pendingJob = $state<{ id: string; index: number; mode: string; count: number } | null>(null)
  let statusText = $state('')
  let rate = $state(prefs.studioRate) // 從設定的預設速度開始；這裡調整只影響這一次
  let volume = $state(prefs.volume)
  let muted = $state(prefs.muted)
  let paused = $state(true)
  let now = $state(0) // 播放到來源的第幾秒
  let duration = $state(1) // 畫面播到來源的第幾秒為止
  let offset = $state(0) // 畫面的 0 秒是來源的第幾秒（剪過開頭的伴唱帶）
  let seeking = false
  // 時間一律以來源（沒剪的影片）為準：讀寫播放位置都經過這兩個
  const pos = () => (video?.currentTime ?? 0) + offset
  function seekTo(t: number) {
    if (video) video.currentTime = Math.max(0, t - offset)
  }

  // 剪頭尾（伴唱帶只保留來源的這一段；改了只需重燒）
  let trimStart = $derived(song?.info.trim?.start ?? 0)
  let trimEnd = $derived(song?.info.trim?.end || 0) // 0 = 不剪結尾
  const outside = (t: { start: number; end: number }) => t.end <= trimStart || (trimEnd > 0 && t.start >= trimEnd)
  const partly = (t: { start: number; end: number }) =>
    !outside(t) && (t.start < trimStart || (trimEnd > 0 && t.end > trimEnd))
  let cutLines = $derived(timing.flatMap((t, i) => (outside(t) ? [i] : [])))
  let partLines = $derived(timing.flatMap((t, i) => (partly(t) ? [i] : [])))
  // 模擬・伴唱就是在預覽伴唱帶：剪掉的部分直接跳過
  let skipCut = $derived(mode === 'live' && track === 'instrumental')
  // 進度條下緣標出伴唱帶保留的範圍（畫面本身就是剪好的伴唱帶時不必標）
  let keptBar = $derived.by(() => {
    const span = duration - offset
    if (!(trimStart || trimEnd) || span <= 0) return null
    const a = Math.min(1, Math.max(0, (trimStart - offset) / span))
    const b = Math.min(1, Math.max(0, ((trimEnd || duration) - offset) / span))
    return a <= 0.001 && b >= 0.999 ? null : { left: a * 100, width: (b - a) * 100 }
  })

  /** 設定伴唱帶保留的範圍（都是 0 = 不剪）：馬上存到 NAS，按「更新伴唱帶」重燒。 */
  async function setTrim(start: number, end: number, record = true) {
    const r2 = (x: number) => Math.round(x * 100) / 100
    const before = snap(-1)
    const msg =
      !start && !end ? '不剪頭尾了' : `伴唱帶保留 ${fmtClock(start)} – ${end ? fmtClock(end) : '結尾'}`
    const ok = await store.attempt(
      () => api(`/songs/${enc(id)}`, { method: 'PATCH', body: { trim: { start: r2(start), end: r2(end) } } }),
      `${msg}；按「更新伴唱帶」重燒`,
    )
    if (ok && record) history.record(before)
    return ok
  }

  let video = $state<HTMLVideoElement>()
  let frame = $state<HTMLDivElement>()
  let subBox = $state<HTMLDivElement>()
  let rows: HTMLElement[] = $state([])
  let raf = 0
  let subFont = $state(16)
  let transFont = $state(10)
  let transTop = $state(0)
  let subSide = $state(0) // 字幕左右的邊界（px）
  let subBottom = $state(0)

  // 第幾句歌詞（依序）在 lines 裡的位置
  let lyricIdx = $derived(lines.map((l, i) => (l.kind === 'lyric' ? i : -1)).filter((i) => i >= 0))
  let changed = $derived(new Set(song?.approval.status === 'stale' ? (song.approval.changed ?? []) : []))
  let burned = $derived(mode === 'burned')

  function timeOf(i: number) {
    const t = timing[i]
    if (!t) return null
    const l = lines[lyricIdx[i]]
    return { ...t, mismatch: l ? !sameText(t.text, l.text) : true }
  }
  function qaOf(i: number) {
    const c = qa.get(i)
    const l = lines[lyricIdx[i]]
    return c && l && sameText(c.text, l.text) ? c : null
  }
  let qaIndexes = $derived(lyricIdx.map((_, i) => (qaOf(i) ? i : -1)).filter((i) => i >= 0))
  let mismatch = $derived(lyricIdx.length !== timing.length || lyricIdx.some((_, i) => timeOf(i)?.mismatch))

  onMount(() => {
    load()
    ui.pauseStudio = () => video?.pause()
    const off = store.on('job', (j: JobSummary) => watchJob(j))
    const offReadings = store.on('readings', (d: { song: string }) => d.song === id && refreshReadings())
    return () => {
      off()
      offReadings()
      ui.pauseStudio = null
      cancelAnimationFrame(raf)
    }
  })

  /** 讀歌詞、時間、檢查結果（開啟時，以及疊在上面的歌詞編輯器 / 資訊關掉時；不影響播放）。 */
  async function fetchData() {
    const [v, t, q] = await Promise.all([
      api<LyricsViews>(`/songs/${enc(id)}/lyrics`),
      api<TimingView>(`/songs/${enc(id)}/timing`).catch(() => ({ lines: [] }) as unknown as TimingView),
      api<QAView>(`/songs/${enc(id)}/qa`).catch(() => ({ lines: [] }) as unknown as QAView),
    ])
    lines = v.doc.lines
    savedLines = structuredClone($state.snapshot(v.doc.lines))
    language = v.doc.language ?? null
    pendingReadings = v.pending_readings?.length ?? 0
    timing = savedTiming = t.lines
    ops = []
    edits = new Map()
    history.clear()
    qa = new Map(q.lines.map((c) => [c.index, c]))
  }

  /** AI 算好自動讀音：只換上新的假名（還沒儲存的文字、演唱者不動；文字改過的句子等儲存後再算）。 */
  async function refreshReadings() {
    const v = await api<LyricsViews>(`/songs/${enc(id)}/lyrics`).catch(() => null)
    if (!v) return
    pendingReadings = v.pending_readings?.length ?? 0
    v.doc.lines.forEach((fresh, k) => {
      if (lines[k] && savedLines[k] && fresh.text === savedLines[k].text) {
        savedLines[k].segments = fresh.segments
        if (lines[k].text === fresh.text) lines[k].segments = fresh.segments
      }
    })
  }

  // 疊在上面的歌詞編輯器 / 資訊關掉了：重新讀一次（歌詞、語言可能改了），影片照常播
  let overlaid = $derived(Boolean(ui.editor || ui.song))
  let wasOverlaid = false
  $effect(() => {
    const on = overlaid
    if (wasOverlaid && !on)
      fetchData()
        .then(() => select(Math.min(selected, Math.max(0, lyricIdx.length - 1)), { manual: false }))
        .catch((e) => store.notify((e as Error).message, true))
    wasOverlaid = on
  })

  async function load() {
    const media0 = song.media
    if (!media0.length) {
      store.notify('還沒有可以播放的檔案', true)
      ui.studio = null
      return
    }
    try {
      await fetchData()
    } catch (e) {
      store.notify((e as Error).message, true)
      ui.studio = null
      return
    }
    let line = opts.line ?? null
    if (opts.jumpToQa) line = qaIndexes[0] ?? line
    let start = opts.at ?? 0
    if (line != null && timing[line]) {
      start = Math.max(0, timing[line].start - 1.5)
      select(line, { manual: false })
    } else {
      const near = timing.findIndex((t) => t.end >= start)
      select(near >= 0 ? near : 0, { manual: false })
    }
    // 伴唱帶需要重燒時燒好的字幕是舊的：沒指定就用模擬（網頁即時畫的字幕是最新的）
    const stale = song.status.karaoke !== 'done'
    const pick = choose(media0, opts.mode ?? (stale ? 'live' : prefs.studioMode), opts.track ?? prefs.studioTrack)
    if (pick) setSource(pick[0], pick[1], start, true)
    cancelAnimationFrame(raf)
    raf = requestAnimationFrame(loop)
  }

  /** 換成另一個版本，從 at 秒繼續（沒有那個組合時換成最接近的）。 */
  function setSource(m: Mode, t: Track, at: number, autoplay?: boolean) {
    const pick = choose(song.media, m, t)
    if (!pick) return
    ;[mode, track] = pick
    const p = plan(song.media, mode, track)!
    const v = video!
    const play = autoplay ?? !v.paused
    extAudio = Boolean(p.audio)
    holding = false
    offset = p.offset
    if (audio) {
      audio.pause()
      if (p.audio) audio.src = p.audio
      else audio.removeAttribute('src')
    }
    v.src = p.picture
    v.playbackRate = rate
    v.addEventListener(
      'loadedmetadata',
      () => {
        seekTo(at || 0)
        duration = (v.duration || 1) + offset
        fit()
        hardSync()
        if (play) v.play().catch(() => {})
      },
      { once: true },
    )
  }

  // 另外播放的聲音跟著畫面（時間、速度、播放 / 暫停都以畫面為準）。兩邊一起等資料：
  // 聲音在載入時畫面先停住（holding），畫面在載入時聲音也停住，準備好再一起播。
  // 播放中的小誤差用聲音的速度慢慢追上，不跳轉：跳轉要重新載入，載入時又會落後，就會一直跳、斷斷續續。

  /** 聲音直接跳到畫面的時間（換版本、拖進度條、跳句時）。 */
  function hardSync() {
    const v = video
    if (!extAudio || !audio || !v) return
    audio.playbackRate = v.playbackRate
    audio.currentTime = v.currentTime + offset // 另外播放的聲音沒剪過
  }

  /**
   * 播放中跟著畫面：差超過 0.12 秒就微調聲音的速度追上，追到 0.04 秒以內恢復原速（中間不動，避免一直調、音高晃動）；
   * 差超過 1 秒才跳。
   */
  function driftSync() {
    const v = video
    const a = audio
    if (!extAudio || !a || !v || v.paused || a.paused || a.seeking || a.readyState < 3) return
    const d = a.currentTime - (v.currentTime + offset)
    if (Math.abs(d) > 1) return hardSync()
    if (Math.abs(d) > 0.12) a.playbackRate = v.playbackRate * (d > 0 ? 0.97 : 1.03)
    else if (Math.abs(d) < 0.04) a.playbackRate = v.playbackRate
  }

  function togglePlay() {
    const v = video
    if (!v) return
    if (v.paused && !holding) return void v.play().catch(() => {})
    holding = false
    v.pause()
    audio?.pause()
  }

  const media = {
    // 畫面
    play: () => extAudio && !holding && audio?.play().catch(() => {}),
    pause: () => extAudio && !holding && audio?.pause(),
    waiting: () => extAudio && audio?.pause(),
    playing: () => extAudio && audio?.paused && audio.play().catch(() => {}),
    rate: () => extAudio && audio && (audio.playbackRate = video!.playbackRate),
    // 另外播放的聲音
    audioWaiting: () => {
      if (!extAudio || !video || video.paused) return
      holding = true
      video.pause()
    },
    audioReady: () => {
      if (!holding || !video) return
      holding = false
      video.play().catch(() => {})
    },
  }

  // 音量、靜音套用到聽得到的那個：另外播放聲音時畫面一律靜音
  $effect(() => {
    const ext = extAudio
    if (video) {
      video.volume = volume
      video.muted = ext || muted
    }
    if (audio) {
      audio.volume = volume
      audio.muted = muted
    }
  })

  /** 調整時正在看燒好的字幕：換到模擬（同樣的聲音），才看得到調整後的字幕。 */
  function ensureLive() {
    if (mode !== 'burned' || !choose(song.media, 'live', track)) return
    setSource('live', track, pos())
    store.notify('已切換到「模擬」預覽調整')
  }

  /**
   * 即時字幕的大小與位置，照 worker 燒錄時的版面（subtitles.build）：以 16:9 的畫面為準
   * （燒錄時比較窄或比較寬的影片都補黑邊成 16:9，字幕可以排到黑邊上），
   * 字級 = 顯示高度 × 字幕比例 × 字型的 libass 縮放（ASS 的字級是字型「上緣到下緣」的高度，字本身比它小），
   * 左右各留 6%、下緣 7%。
   */
  function fit() {
    if (!frame) return
    const ratio = BASE_RATIO * (store.settings.subtitle_scale ?? 1)
    const fw = frame.clientWidth
    const fh = frame.clientHeight
    const shownH = Math.min(fh, (fw * 9) / 16)
    const shownW = (shownH * 16) / 9
    const em = ratio * (song?.font?.scale || FONT_SCALE)
    subFont = Math.max(10, shownH * em)
    transFont = Math.max(8, shownH * em * 0.6)
    transTop = (fh - shownH) / 2 + shownH * 0.05
    subSide = (fw - shownW) / 2 + shownW * 0.06
    subBottom = (fh - shownH) / 2 + shownH * 0.07
  }

  // 字幕大小的設定或字型換了：重新算
  $effect(() => {
    void store.settings.subtitle_scale
    void song?.font?.scale
    fit()
  })

  $effect(() => {
    if (!frame) return
    const ro = new ResizeObserver(fit)
    ro.observe(frame)
    return () => ro.disconnect()
  })

  // ---- 即時字幕 ----

  let top = $state(-1)
  let bottom = $state(-1)
  // 每句放在上排靠左（0）或下排靠右（1）：同一段輪流放，間奏之後的新段落從上排開始（同 worker 的 _schedule）
  let slots = $derived.by(() => {
    let first = 0
    return timing.map((t, i) => {
      if (i === 0 || t.start - timing[i - 1].end > BREAK_GAP) first = i
      return (i - first) % 2
    })
  })
  let trans = $state('')

  function loop() {
    raf = requestAnimationFrame(loop)
    const v = video
    if (!v) return
    now = pos()
    paused = v.paused && !holding
    if (skipCut && !v.paused) {
      if (now < trimStart - 0.05) seekTo((now = trimStart))
      else if (trimEnd > 0 && now >= trimEnd) v.pause()
    }
    driftSync()
    if (!timing.length) return
    let current = -1
    timing.forEach((t, i) => {
      if (t.start <= now) current = i
    })
    const following = timing[current + 1]
    const longGap = current >= 0 && following && following.start - timing[current].end > SUB_LONG_GAP
    const show =
      current >= 0 && !(longGap && now > timing[current].end + SUB_LINGER) && !(!following && now > timing[current].end + SUB_LINGER) ? current : -1
    const p = current >= 0 && now <= timing[current].end + 0.3 ? current : -1
    const g = p < 0 ? current + 1 : -1
    if (p !== playing || g !== gap) {
      playing = p
      gap = g
      if (follow && p >= 0) selected = p
      tick().then(() => {
        if (follow && !v.paused) showPosition('smooth') // 跟著播放：現在位置放在正中間
        else checkAway()
      })
    }
    let t0 = show
    if (t0 < 0) {
      const next = timing.findIndex((t) => t.start > now)
      if (next >= 0 && timing[next].start - now <= SUB_PREVIEW) t0 = next
    }
    // 下一句和這句在同一段（位置錯開）才一起顯示
    const b = t0 >= 0 && t0 + 1 < timing.length && slots[t0 + 1] !== slots[t0] ? t0 + 1 : -1
    const tl = show >= 0 && song.info.translation !== false ? lines[lyricIdx[show]] : null
    const tr = tl?.translation ?? ''
    if (t0 !== top) top = t0
    if (b !== bottom) bottom = b
    if (tr !== trans) trans = tr
    for (const span of subBox?.querySelectorAll<HTMLElement>('.w') ?? []) {
      const s = parseFloat(span.dataset.s!)
      const e = parseFloat(span.dataset.e!)
      const pr = now <= s ? 0 : now >= e ? 1 : (now - s) / (e - s)
      span.style.setProperty('--p', `${(pr * 100).toFixed(1)}%`)
    }
  }

  /** 把逐字時間攤到歌詞的每個字元上；對不上時回傳 null（改用不加假名的顯示）。 */
  function charTimes(text: string, words: ReturnType<typeof joinKana>) {
    const timed: { c: string; s: number; e: number }[] = []
    for (const w of words) {
      const chars = Array.from(w.text).filter((c) => c.trim())
      spread(w, chars.length).forEach((t, k) => timed.push({ c: chars[k], ...t }))
    }
    const out: { s: number; e: number }[] = []
    let j = 0
    let last = words[0]?.start ?? 0
    for (const c of Array.from(text)) {
      if (!c.trim()) {
        out.push({ s: last, e: last })
        continue
      }
      if (j >= timed.length || timed[j].c !== c) return null
      out.push(timed[j])
      last = timed[j].e
      j++
    }
    return j === timed.length ? out : null
  }

  /** 讀音切成一拍一拍來填色：手動照假名切開過的用各拍的時間，否則依位置對到底下的字取時間；和燒進影片的字幕相同。 */
  function rubyParts(reading: string, words: ReturnType<typeof joinKana>, chars: { s: number; e: number }[], start: number, end: number) {
    let from = 0
    for (const w of words) {
      const to = from + Array.from(w.text).length
      if (w.kana && from <= start && end <= to && w.kana.map((b) => b.kana).join('') === reading) return moraTimes(w.kana)
      from = to
    }
    const units = morae(reading)
    const at = (f: number) => {
      const pos = start + f * (end - start)
      const k = Math.min(Math.floor(pos), end - 1)
      return chars[k].s + (pos - k) * (chars[k].e - chars[k].s)
    }
    return units.map((u, k) => ({ text: u, s: at(k / units.length), e: at((k + 1) / units.length) }))
  }

  function subOf(i: number) {
    const t = timing[i]
    const line = lines[lyricIdx[i]]
    const words = joinKana(t.words.length ? t.words : [{ text: t.text, start: t.start, end: t.end }])
    const ruby = language === 'ja' && line?.segments?.some((s) => s.ruby) && !timeOf(i)?.mismatch
    const chars = ruby ? charTimes(line.text, words) : null
    return { line, words, chars, text: Array.from(line?.text ?? '') }
  }

  // ---- 現在唱到哪 ----

  const position = () => (playing >= 0 ? rows[playing] : mark)

  function showPosition(behavior: ScrollBehavior = 'auto') {
    position()?.scrollIntoView({ block: 'center', behavior })
    checkAway()
  }

  function checkAway() {
    const el = position()
    if (!el || !list) return void (away = false)
    const a = list.getBoundingClientRect()
    const b = el.getBoundingClientRect()
    away = b.bottom < a.top || b.top > a.bottom
  }

  // ---- 選取與調整 ----

  function select(i: number, { seek = false, manual = true } = {}) {
    const count = lyricIdx.length
    if (!count) return
    selected = Math.max(0, Math.min(count - 1, i))
    if (manual) follow = false
    tick().then(() => rows[selected]?.scrollIntoView({ block: manual ? 'nearest' : 'center' })) // 手動點選只捲到看得見，不亂跳
    const t = timing[selected]
    if (seek && t) seekTo(t.start - 1.5)
  }

  function playLine(i: number) {
    select(i, { seek: true })
    video?.play().catch(() => {})
  }

  /** 移動一句（記進草稿）：NAS 算出套用全部草稿後的時間來預覽，移不了的話不記。 */
  async function shift(i: number, delta: number) {
    delta = Math.round(delta * 1000) / 1000
    if (!timing[i] || Math.abs(delta) < 0.01) return false
    const before = snap(i)
    const v = await preview([...ops, { line: i, delta }])
    if (!v) return false
    history.record(before)
    const pushed = v.pushed ?? []
    statusText =
      `第 ${i + 1} 句 ${delta > 0 ? '+' : ''}${delta} 秒` +
      (pushed.length ? `，第 ${[...pushed].sort((a, b) => a - b).map((k) => k + 1).join('、')} 句跟著往${pushed[0] < i ? '前' : '後'}挪` : '')
    ensureLive()
    return true
  }

  /** 用 NAS 的 dry run 算出套用 next 之後的時間；成功才換成新的草稿。 */
  async function preview(next: TimingOp[]) {
    previewing = true
    const v = await store.run(() => api<TimingView>(`/songs/${enc(id)}/timing/edits`, { method: 'POST', body: { edits: next, dry_run: true } }))
    previewing = false
    if (!v) return null
    ops = next
    timing = v.lines
    return v
  }

  const snap = (line: number): Step => ({ line, ops, edits, timing, trim: [trimStart, trimEnd], status: pendingJob ? '' : statusText })

  /** 復原 / 重做一步，並捲到那一步改的句子。 */
  async function undo(way: 'undo' | 'redo') {
    if (previewing || saving) return
    const s = history.step(way, (target) => snap(target.line))
    if (!s) return
    const [start, end] = s.trim
    ops = s.ops
    edits = s.edits
    timing = s.timing
    lines.forEach((line, k) => {
      const saved = savedLines[k]
      const e = edits.get(lyricIdx.indexOf(k))
      line.text = e?.text ?? saved.text
      line.singer = e?.singer ?? saved.singer
    })
    if (!pendingJob) statusText = s.status
    if (s.line >= 0) select(s.line)
    if (start !== trimStart || end !== trimEnd) await setTrim(start, end, false)
  }

  async function setNow(i = selected) {
    const t = timing[i]
    if (!t || !video) return
    if ((await shift(i, pos() - t.start)) && i + 1 < lyricIdx.length) select(i + 1)
  }

  function edit(i: number, change: { text?: string; singer?: string }) {
    const line = lines[lyricIdx[i]]
    Object.assign(line, change)
    const saved = savedLines[lyricIdx[i]]
    const e = { ...edits.get(i), ...change }
    if (e.text === saved.text) delete e.text
    if ((e.singer || null) === (saved.singer || null)) delete e.singer
    const next = new Map(edits)
    if (Object.keys(e).length) next.set(i, e)
    else next.delete(i)
    history.record(snap(i))
    edits = next
  }

  function cycleSinger(i: number) {
    edit(i, { singer: nextSinger(lines[lyricIdx[i]].singer) ?? '' })
    ensureLive()
  }

  function setText(i: number, value: string) {
    editingText = null
    const text = value.trim()
    if (!text || text === lines[lyricIdx[i]].text) return
    edit(i, { text })
  }

  /** 送出草稿：先改文字、演唱者，再依序套用時間的調整。ask 時先確認。 */
  async function save({ ask = true } = {}) {
    if (!dirty || saving) return true
    if (ask && !confirm(`儲存 ${draftCount} 句的調整？`)) return false
    saving = true
    const ok = await store.run(async () => {
      let v: LyricsViews | null = null
      for (const [i, body] of [...edits].sort((a, b) => a[0] - b[0])) {
        v = await api<LyricsViews>(`/songs/${enc(id)}/lines/${i}`, { method: 'PATCH', body })
        if (body.text !== undefined) textChanged = alignSoon = true // NAS 稍後自動重新對時
      }
      if (v) {
        lines = v.doc.lines
        savedLines = structuredClone($state.snapshot(v.doc.lines))
      }
      edits = new Map()
      history.clear()
      if (ops.length) {
        const t = await api<TimingView>(`/songs/${enc(id)}/timing/edits`, { method: 'POST', body: { edits: ops } })
        timing = savedTiming = t.lines
        ops = []
      }
      retimed = true
      return true
    }, '已儲存')
    saving = false
    if (ok) statusText = ''
    return Boolean(ok)
  }

  function discard() {
    history.record(snap(-1))
    lines = structuredClone(savedLines)
    timing = savedTiming
    ops = []
    edits = new Map()
    statusText = ''
  }

  /** 要做會讀寫 NAS 的事之前：有沒儲存的調整就先問要不要儲存（取消就不做）。 */
  async function settle(what: string) {
    if (!dirty) return true
    if (!confirm(`有 ${draftCount} 句的調整還沒儲存，要先儲存再${what}嗎？`)) return false
    return save({ ask: false })
  }

  // ---- 手動逐字對齊 ----

  // 打開期間改過的句子記在 edited；取消時回到打開前的草稿（before）
  type Aligner = { index: number; mode: Mode; track: Track; before: { ops: TimingOp[]; timing: TimingView['lines']; status: string }; edited: number[]; steps: Map<number, History<AlignStep>> } // steps：每一句各自的復原紀錄，換到別句再回來還在
  let aligner = $state<Aligner | null>(null)
  let panel = $state<ReturnType<typeof AlignPanel>>()
  let alignBusy = $state(false)
  let vocals = $derived(song?.media.find((m) => m.kind === 'vocals'))

  const alignLine = (i: number) => {
    const t = timeOf(i)
    if (!t) return undefined
    const line = lines[lyricIdx[i]]
    const rubies: Span[] = language === 'ja' && !t.mismatch ? (line.segments ?? []).flatMap((s) => (s.ruby ? [{ start: s.start, end: s.end, ruby: s.ruby }] : [])) : []
    return { index: i, text: line?.text ?? t.text, words: t.words, rubies, editable: !t.mismatch && t.words.length > 0 }
  }

  /** 打開手動對齊：改聽人聲比較好抓開唱的點。 */
  function openAlign(i: number) {
    select(i)
    follow = false
    aligner = { index: i, mode, track, before: { ops: [...ops], timing, status: statusText }, edited: [], steps: new Map([[i, new History()]]) }
    setSource('live', vocals ? 'vocals' : 'original', Math.max(0, timing[i].start - 1), true)
  }

  /** 面板上這一句改過的話放進草稿。 */
  async function commitAlign() {
    const words = panel?.result()
    if (!aligner || !words) return true
    const i = aligner.index
    if (!(await preview([...ops, { line: i, words }]))) return false
    if (!aligner.edited.includes(i)) aligner.edited.push(i)
    return true
  }

  async function pickAlign(i: number) {
    if (alignBusy) return
    alignBusy = true
    if (aligner && (await commitAlign())) {
      if (!aligner.steps.has(i)) aligner.steps.set(i, new History())
      aligner.index = i
      select(i)
    }
    alignBusy = false
  }

  /** 儲存後關掉面板，從改過的第一句開始播。 */
  async function saveAlign() {
    if (alignBusy || !aligner) return
    alignBusy = true
    if ((await commitAlign()) && (await save({ ask: false }))) {
      const { edited, track: was } = aligner
      const first = Math.min(...edited)
      aligner = null
      follow = prefs.studioFollow
      select(first, { manual: false })
      setSource('live', was, Math.max(0, timing[first].start - 1), true) // 燒好的字幕看不到新的時間
    }
    alignBusy = false
  }

  /** 回傳有沒有關掉（使用者不想丟掉修改時不關）。 */
  function cancelAlign() {
    if (!aligner) return true
    const changed = aligner.edited.length > 0 || Boolean(panel?.result())
    if (changed && !confirm('手動對齊的修改還沒儲存，確定不要了？')) return false
    const { before, edited } = aligner
    if (edited.length) {
      ops = before.ops
      timing = before.ops.length ? before.timing : savedTiming
      statusText = before.status
    }
    const { index, mode: m, track: t } = aligner
    aligner = null
    follow = prefs.studioFollow
    video?.pause()
    setSource(m, t, pos(), false)
    select(index, { manual: false })
    return true
  }

  function retimeMenu(anchor: HTMLElement, i: number) {
    const count = timing.length - i
    menu.show(anchor, '', [
      { label: 'AI 這句重新對時', desc: 'AI 從這句目前的開頭重新抓每個字的時間；其他句子不動，幾秒完成', disabled: !!pendingJob, action: () => retime(i, 'line') },
      { label: `AI 從這句到最後重新對時（${count} 句）`, desc: '這句之前的不動，約 10–30 秒', disabled: !!pendingJob, action: () => retime(i, 'from') },
      { label: '手動逐字對齊', desc: pendingJob ? 'AI 對時做完才能用' : 'AI 對不上時自己來：邊聽邊敲，或在波形上拉', disabled: !!pendingJob, action: () => openAlign(i) },
    ])
  }

  const retimeLabel = (p: { index: number; mode: string; count: number }) =>
    p.mode === 'from' ? `AI 對時：第 ${p.index + 1} 句到最後（${p.count} 句）` : `AI 對時：第 ${p.index + 1} 句`

  /** AI 用的是 NAS 上的歌詞：範圍內有還沒儲存的文字修改時不能重對。 */
  function retimeBlocked(i: number) {
    return [...edits].some(([k, e]) => e.text !== undefined && k >= i)
  }

  /** AI 重對：以畫面上（含還沒儲存的調整）這句的開頭為準；結果放進草稿，按儲存才存檔。 */
  async function retime(i: number, mode: string) {
    if (pendingJob) return
    if (mode === 'line' ? edits.get(i)?.text !== undefined : retimeBlocked(i)) return store.notify('改過的歌詞還沒儲存，AI 對時要用儲存後的歌詞：請先儲存', true)
    const next = mode === 'line' ? timing[i + 1]?.start : undefined
    const res = await store.runJob([id], ['retime'], { line: i, mode, anchor: timing[i].start, ...(next !== undefined ? { next } : {}) })
    const job = res?.created[0]
    if (!job) return
    pendingJob = { id: job.id, index: i, mode, count: timing.length - i }
    statusText = `${retimeLabel(pendingJob)}：排隊中…`
  }

  async function watchJob(j: JobSummary) {
    // 自動對時、對時檢查、燒錄做完：換上新的時間與檢查結果（有還沒儲存的調整就不動，免得蓋掉）
    // 對時（或已經排著、會一起對時的製作伴唱帶）結束了
    if (j.song === id && j.steps.some((s) => s === 'align' || s === 'karaoke') && !['queued', 'running'].includes(j.status)) alignSoon = false
    if (j.song === id && j.status === 'done' && j.steps.some((s) => ['align', 'check', 'karaoke'].includes(s))) {
      if (!dirty) await fetchData().catch(() => {})
      else if (j.steps.includes('align')) store.notify('重新對時完成：儲存或放棄修改後就會看到新的時間')
    }
    const p = pendingJob
    if (!p || j.id !== p.id) return
    if (j.status === 'queued' || j.status === 'running') {
      statusText = `${retimeLabel(p)}：${j.status === 'queued' ? '排隊中' : '處理中'}…`
      return
    }
    pendingJob = null
    if (j.status !== 'done') {
      statusText = ''
      store.notify(j.status === 'failed' ? `${retimeLabel(p)}失敗：${j.error || ''}` : `已取消${retimeLabel(p)}`, j.status === 'failed')
      return
    }
    const r = await store.run(() => api<RetimeResult>(`/jobs/${enc(p.id)}/result`))
    statusText = '' // 復原後不要又寫著「處理中」
    const before = snap(p.index)
    if (!r || !(await preview([...ops, { line: r.line, retime: r }]))) return
    history.record(before)
    statusText = `${retimeLabel(p)}完成，播放確認看看`
    ensureLive()
    playLine(p.index)
  }

  function close() {
    if (aligner) return void cancelAlign() // 手動對齊中的「關閉」只退回歌詞
    if (dirty && !confirm(`有 ${draftCount} 句的調整還沒儲存，確定不儲存就關閉？`)) return
    if (!dirty && pendingJob && !confirm('AI 對時還沒做完，關閉後結果不會留下，確定關閉？')) return
    video?.pause()
    cancelAnimationFrame(raf)
    if (retimed || textChanged) store.notify('已儲存；確認後會自動燒錄伴唱帶')
    ui.studio = null
  }

  async function approve() {
    const on = song.approval.status !== 'approved'
    const msg = !on ? '已取消確認' : song.status.karaoke === 'done' ? '已確認這一版伴唱帶沒問題' : '已確認，伴唱帶在背景燒錄'
    await store.attempt(() => api(`/songs/${enc(id)}/approval`, { method: 'PUT', body: { approved: on } }), msg)
  }

  async function runKaraoke() {
    if (!(await save())) return
    retimed = textChanged = false
    close()
    const res = await store.runJob([id], ['karaoke'], { interactive: true }) // 編輯完在等結果：比批次優先
    if (res?.created.length) store.notify('已排入佇列：製作伴唱帶')
  }

  function onKey(e: KeyboardEvent) {
    if (ui.song || ui.editor) return
    const way = historyKey(e)
    if (way) {
      e.preventDefault()
      return void (aligner ? panel?.undo(way) : undo(way))
    }
    if (aligner) {
      if (e.key === 'Escape') return void cancelAlign()
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
        e.preventDefault()
        return void saveAlign()
      }
      if (e.ctrlKey || e.metaKey || e.altKey) return
      if (e.key === ' ' || e.key === 'Enter') {
        e.preventDefault() // 焦點在按鈕上時也只敲一次
        if (!e.repeat) panel?.tap()
      } else if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
        e.preventDefault()
        seekTo(pos() + (e.key === 'ArrowLeft' ? -2 : 2))
      }
      return
    }
    if (e.key === 'Escape') {
      if (menu.open) return menu.close()
      if (sheetOpen) return (sheetOpen = false)
      return close()
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
      e.preventDefault()
      return save()
    }
    if (e.ctrlKey || e.metaKey || e.altKey) return
    const t = e.target as HTMLElement
    if (t?.closest('input:not([type=range]):not([type=checkbox]), select, textarea')) return
    const actions: Record<string, () => unknown> = {
      ' ': togglePlay,
      ArrowLeft: () => seekTo(pos() - 2),
      ArrowRight: () => seekTo(pos() + 2),
      ArrowUp: () => select(selected - 1),
      ArrowDown: () => select(selected + 1),
      Enter: () => setNow(),
      '[': () => shift(selected, -0.1),
      ']': () => shift(selected, 0.1),
      '{': () => shift(selected, -0.5),
      '}': () => shift(selected, 0.5),
    }
    const a = actions[e.key]
    if (!a) return
    e.preventDefault()
    a()
  }

  let approved = $derived(song?.approval.status === 'approved')
  // 確認看的是對時：對時是最新的（只需重燒也可以）就能確認，確認後在背景燒錄
  let canApprove = $derived(['done', 'needs_render'].includes(song?.status.karaoke ?? ''))
  let alignSoon = $state(false) // 存了改過的歌詞，NAS 稍後（約 1.5 秒）才排對時
  let aligning = $derived(alignSoon || Boolean(song?.job?.steps.includes('align')))
  let unsavedText = $derived([...edits.values()].some((e) => e.text !== undefined))
  let fontFamily = $derived(song?.font ? `kara-${song.font.id.slice(0, 12)}` : '')
</script>

<svelte:window onkeydown={onKey} onbeforeunload={(e) => (dirty || pendingJob || aligner) && e.preventDefault()} />
<svelte:head>
  {#if song?.font}{@html `<style>@font-face { font-family: "${fontFamily}"; src: url("${song.font.url}"); }</style>`}{/if}
</svelte:head>

{#snippet sub(i: number, cls: string)}
  <div class="sub-row {cls}">
    {#if i >= 0}
      {@const s = subOf(i)}
      <span class="sub-line" data-singer={s.line?.singer || undefined}>
        {#if s.chars}
          {#each s.line.segments ?? [] as seg}
            {#if seg.ruby}
              <span class="rb"
                ><span class="rb-text"
                  >{#each rubyParts(seg.ruby, s.words, s.chars, seg.start, seg.end) as r}<span class="w" data-s={r.s} data-e={r.e}>{r.text}</span>{/each}</span
                ><span class="rb-base"
                  >{#each s.text.slice(seg.start, seg.end) as ch, k}<span class="w" data-s={s.chars[seg.start + k].s} data-e={s.chars[seg.start + k].e}>{ch}</span>{/each}</span
                ></span
              >
            {:else}
              {#each s.text.slice(seg.start, seg.end) as ch, k}<span class="w" data-s={s.chars[seg.start + k].s} data-e={s.chars[seg.start + k].e}>{ch}</span>{/each}
            {/if}
          {/each}
        {:else}
          {#each s.words as w}<span class="w" data-s={w.start} data-e={w.end}>{w.text}</span>{/each}
        {/if}
      </span>
    {/if}
  </div>
{/snippet}

{#snippet actions()}
  <button
    type="button"
    class="btn small"
    class:approved
    disabled={!approved && !canApprove}
    title={approved
      ? '已確認這一版沒問題；點一下取消確認'
      : !canApprove
        ? '對時完成後才能確認'
        : '確認這一版沒問題'}
    onclick={approve}><Icon name="check" /><span>{approved ? '已確認' : '確認沒問題'}</span></button
  >
  <button type="button" class="btn small" title="編輯歌名、演唱者、語言" onclick={async () => (await settle('開資訊')) && (ui.song = id)}><Icon name="tag" />資訊</button>
  <button type="button" class="btn small" title="開啟歌詞編輯器（整首的文字、讀音、翻譯）" onclick={async () => (await settle('開歌詞編輯器')) && ui.openEditor(id, { over: true })}><Icon name="lyrics" />編輯歌詞</button>
  <div class="seg-toggle" role="group" aria-label="字幕">
    {#each MODES as [m, label, hint]}
      <button
        type="button"
        class:on={mode === m}
        disabled={!TRACKS.some(([t]) => plan(song.media, m, t))}
        title={TRACKS.some(([t]) => plan(song.media, m, t)) ? hint : '還沒有伴唱帶'}
        onclick={() => setSource(m, track, pos())}>{label}</button
      >
    {/each}
  </div>
  <div class="seg-toggle" role="group" aria-label="聲音">
    {#each TRACKS as [t, label]}
      <button
        type="button"
        class:on={track === t}
        disabled={!plan(song.media, mode, t)}
        title={plan(song.media, mode, t) ? '' : '還沒有去人聲'}
        onclick={() => setSource(mode, t, pos())}>{label}</button
      >
    {/each}
  </div>
{/snippet}

{#snippet playback()}
  <select
    title="播放速度"
    aria-label="播放速度"
    bind:value={rate}
    onchange={() => video && (video.playbackRate = rate)}
  >
    <option value={0.5}>0.5×</option>
    <option value={0.75}>0.75×</option>
    <option value={1}>1×</option>
  </select>
  <button
    type="button"
    class="icon-btn"
    title={muted ? '取消靜音' : '靜音'}
    aria-label={muted ? '取消靜音' : '靜音'}
    onclick={() => ((muted = !muted), prefs.set('muted', muted))}><Icon name={muted || volume === 0 ? 'mute' : 'volume'} size={18} /></button
  >
  <input
    class="studio-volume"
    type="range"
    min="0"
    max="1"
    step="0.05"
    aria-label="音量"
    title="音量 {Math.round(volume * 100)}%"
    bind:value={volume}
    onchange={() => prefs.set('volume', volume)}
  />
{/snippet}

{#snippet trimTools()}
  <div class="trim-tools">
    <span class="trim-range" title="伴唱帶保留的範圍（時間照沒剪的影片算）"
      ><Icon name="cut" />{fmtClock(trimStart)} – {trimEnd ? fmtClock(trimEnd) : '結尾'}</span
    >
    <button type="button" class="btn small" title="伴唱帶從目前播放的位置開始（剪掉前面的非音樂片段）" onclick={() => setTrim(now, trimEnd)}
      >從這裡開始</button
    >
    <button type="button" class="btn small" title="伴唱帶到目前播放的位置結束（剪掉後面的非音樂片段）" onclick={() => setTrim(trimStart, now)}
      >到這裡結束</button
    >
    {#if trimStart || trimEnd}
      <button type="button" class="btn small" title="伴唱帶保留整段影片" onclick={() => setTrim(0, 0)}>不剪</button>
    {/if}
  </div>
{/snippet}

{#snippet notices()}
  <label
    class="time-following studio-follow"
    title="唱到哪句就捲到哪句（放在正中間）；手動點選某一句時會自動關掉"
    ><input type="checkbox" bind:checked={follow} onchange={() => {
        if (!follow) return
        if (playing >= 0) selected = playing
        showPosition()
      }} /> 歌詞跟著播放捲動</label
  >
  {#if song.approval.status === 'stale'}
    <div class="approval-note">
      <Icon name="warn" />{changed.size
        ? `改了第 ${[...changed].map((i) => i + 1).join('、')} 句，看過再確認。`
        : '重新對時過，看過再確認。'}
    </div>
  {/if}
  {#if cutLines.length || partLines.length}
    <div class="studio-note">
      {[
        cutLines.length ? `第 ${cutLines.map((i) => i + 1).join('、')} 句在剪掉的範圍裡，不會出現在伴唱帶` : '',
        partLines.length ? `第 ${partLines.map((i) => i + 1).join('、')} 句被剪到一部分` : '',
      ]
        .filter(Boolean)
        .join('；')}。
    </div>
  {/if}
  {#if skipCut && (trimStart || trimEnd)}
    <div class="studio-note">「模擬・伴唱」播放時跳過剪掉的部分；想聽剪掉的部分請切到「原始影片」。</div>
  {/if}
  {#if pendingReadings && language === 'ja'}
    <div class="studio-note studio-pending">{pendingReadings} 句的假名稍後補上（AI 伺服器算好就會出現）</div>
  {/if}
  {#if lyricIdx.length && !timing.length}
    <div class="studio-warn">還沒有對時結果，可以先邊聽邊改歌詞。</div>
  {:else if lyricIdx.length && (mismatch || unsavedText || aligning)}
    <div class="studio-warn">
      {aligning
        ? '正在重新對時…'
        : unsavedText
          ? '歌詞改過了：儲存後自動重新對時。'
          : song.align_patch
            ? '歌詞改過了，需要重新對時改過的句子。'
            : '歌詞改過了，需要整首重新對時（手動調整的時間會被取代）。'}
    </div>
  {/if}
  {#if qaIndexes.length}
    {@const wrong = qaIndexes.filter((i) => qa.get(i)!.status === 'wrong').length}
    <div class="studio-qa">
      <Icon name="warn" />
      <span class="grow"
        >對時檢查：{[wrong ? `${wrong} 句可能不準` : '', qaIndexes.length - wrong ? `${qaIndexes.length - wrong} 句待確認` : ''].filter(Boolean).join('、')}</span
      >
      <button type="button" class="btn small" onclick={() => playLine([...qaIndexes].reverse().find((i) => i < selected) ?? qaIndexes.at(-1)!)}>上一個</button>
      <button type="button" class="btn small" onclick={() => playLine(qaIndexes.find((i) => i > selected) ?? qaIndexes[0])}>下一個</button>
    </div>
  {/if}
{/snippet}

{#snippet nowMark()}
  {@const wait = timing[gap] ? Math.ceil(timing[gap].start - now) : 0}
  {@const long = !timing[gap] || !timing[gap - 1] || timing[gap].start - timing[gap - 1].end >= 3}
  <div class="now-mark" bind:this={mark}>
    {#if long}
      <span>{!timing[gap] ? '尾奏' : gap === 0 ? `前奏 · ${wait} 秒後開始` : `間奏 · ${wait} 秒後下一句`}</span>
    {/if}
  </div>
{/snippet}

<div class="overlay center" role="presentation" onmousedown={(e) => e.target === e.currentTarget && !aligner && close()}>
  <div class="studio" role="dialog" aria-modal="true" aria-labelledby="studio-heading">
    <header class="sheet-head desk-only">
      <div class="grow">
        <h2 id="studio-heading" class="song-title ellipsis">{song.title}{#if song.artist}<span class="artist">{song.artist}</span>{/if}</h2>
        {#if song.info.note}<div class="muted ellipsis" title={song.info.note}>{song.info.note}</div>{/if}
      </div>
      {@render actions()}
      <button type="button" class="icon-btn" title="關閉（Esc）" aria-label="關閉" onclick={close}><Icon name="close" size={18} /></button>
    </header>
    <div class="studio-body">
      <div class="studio-stage">
        <div class="stage-frame" bind:this={frame}>
          <!-- svelte-ignore a11y_media_has_caption -->
          <video
            bind:this={video}
            preload="auto"
            playsinline
            onclick={togglePlay}
            onplay={media.play}
            onpause={media.pause}
            onwaiting={media.waiting}
            onplaying={media.playing}
            onseeked={hardSync}
            onratechange={media.rate}
          ></video>
          <audio bind:this={audio} preload="auto" onwaiting={media.audioWaiting} oncanplay={media.audioReady} onplaying={media.audioReady}></audio>
          {#if !burned && !aligner}
            <div class="live-trans" style="font-size:{transFont}px;top:{transTop}px;left:{subSide}px;right:{subSide}px">{trans}</div>
            <div
              class="live-sub"
              bind:this={subBox}
              style="font-size:{subFont}px;left:{subSide}px;right:{subSide}px;bottom:{subBottom}px;{fontFamily ? `font-family:'${fontFamily}', var(--lyric-font)` : ''}"
            >
              {#key `${top}|${bottom}|${timing.length}|${lines.length}`}
                {@render sub(slots[top] === 1 ? bottom : top, 'upper')}
                {@render sub(slots[top] === 1 ? top : bottom, 'lower')}
              {/key}
            </div>
          {/if}
        </div>
        <div class="studio-controls">
          <button type="button" class="btn small" title="播放 / 暫停（空白鍵）" onclick={togglePlay}
            ><Icon name={paused ? 'play' : 'pause'} /><span class="desk-only">{paused ? '播放' : '暫停'}</span></button
          >
          <span class="studio-clock">{fmtClock(now)}</span>
          <div class="seek-wrap">
            <input
              type="range"
              class="studio-seek"
              min={offset}
              max={duration}
              step="0.01"
              value={now}
              aria-label="播放位置"
              onpointerdown={() => (seeking = true)}
              onpointerup={() => (seeking = false)}
              oninput={(e) => seekTo(parseFloat((e.currentTarget as HTMLInputElement).value))}
            />
            {#if keptBar}<span class="kept-bar" title="伴唱帶保留的範圍" style="left:{keptBar.left}%;width:{keptBar.width}%"></span>{/if}
          </div>
          <span class="desk-only studio-playback">{@render playback()}</span>
          <button type="button" class="icon-btn phone-only" title="更多" aria-label="更多選項" onclick={() => (sheetOpen = true)}><Icon name="more" size={20} /></button>
          <button type="button" class="icon-btn phone-only" title="關閉" aria-label="關閉" onclick={close}><Icon name="close" size={20} /></button>
        </div>
        <div class="desk-only studio-tools">
          {@render trimTools()}
          <span
            class="keys-hint"
            role="img"
            aria-label="快速鍵"
            title={'快速鍵\n空白　播放 / 暫停\n← →　倒退 / 快轉 2 秒\n↑ ↓　上一句 / 下一句\nEnter　選取的句子這裡開唱\n[ ]　選取的句子 −/+ 0.1 秒（Shift：0.5 秒）\nCtrl+Z　復原（Ctrl+Shift+Z 重做）'}
            ><Icon name="keys" size={18} /></span
          >
        </div>
      </div>
      <div class="studio-side">
        {#if aligner}
          {#key aligner.index}
            <AlignPanel
              bind:this={panel}
              line={alignLine(aligner.index)!}
              history={aligner.steps.get(aligner.index)!}
              prev={alignLine(aligner.index - 1)}
              next={alignLine(aligner.index + 1)}
              audio={[vocals?.audio, vocals?.url].filter((u): u is string => Boolean(u))}
              edited={aligner.edited.length > 0}
              busy={alignBusy}
              {duration}
              {now}
              {paused}
              time={pos}
              seek={seekTo}
              play={() => video?.play().catch(() => {})}
              pause={() => video?.pause()}
              onpick={pickAlign}
              onsave={saveAlign}
              oncancel={cancelAlign}
            />
          {/key}
        {/if}
        <div class="desk-only studio-notices">{@render notices()}</div>
        <div class="studio-lines" bind:this={list} onscroll={checkAway}>
          {#if !lyricIdx.length}
            <div class="empty-lyrics">
              {#if song.info.prebuilt}
                這首本來就是卡拉 OK 版，字幕在影片裡，不需要歌詞（伴唱帶是原影片的畫面加上去人聲後的伴奏）。
              {:else}
                還沒有歌詞。<button type="button" class="view-link attention" onclick={() => ui.openEditor(id, { over: true })}><Icon name="lyrics" />輸入歌詞</button>
              {/if}
            </div>
          {/if}
          {#each lines as line, docIndex}
            {#if line.kind === 'blank'}
              <div class="blank-line"></div>
            {:else if line.kind === 'comment'}
              <div class="comment-line">{line.text}</div>
            {:else}
              {@const i = lyricIdx.indexOf(docIndex)}
              {@const t = timeOf(i)}
              {@const check = qaOf(i)}
              {#if gap === i}{@render nowMark()}{/if}
              <div
                bind:this={rows[i]}
                class="studio-line {check ? `qa-${check.status}` : ''}"
                class:mismatch={t?.mismatch}
                class:selected={i === selected}
                class:draft={draftLines.has(i)}
                class:playing={i === playing}
                class:changed={changed.has(i)}
                class:cut={t != null && outside(t)}
                role="button"
                tabindex="-1"
                onclick={() => select(i)}
                onkeydown={() => {}}
              >
                <button
                  type="button"
                  class="line-play"
                  disabled={!t}
                  title="從這句開始播（前 1.5 秒）"
                  aria-label="從第 {i + 1} 句開始播"
                  onclick={(e) => (e.stopPropagation(), playLine(i))}><Icon name="play" /></button
                >
                <span class="line-no">{i + 1}</span>
                <button
                  type="button"
                  class="singer"
                  data-singer={line.singer || undefined}
                  title="演唱者（點一下切換：男 → 女 → 合唱 → 不指定）"
                  onclick={(e) => {
                    e.stopPropagation()
                    cycleSinger(i)
                  }}>{line.singer || '—'}</button
                >
                <div class="studio-text" title="點兩下修改歌詞" role="presentation" ondblclick={(e) => (e.stopPropagation(), (editingText = i))}>
                  {#if editingText === i}
                    <!-- svelte-ignore a11y_autofocus -->
                    <input
                      class="inline-edit"
                      value={line.text}
                      spellcheck="false"
                      aria-label="歌詞"
                      autofocus
                      onclick={(e) => e.stopPropagation()}
                      onkeydown={(e) => {
                        e.stopPropagation()
                        if (e.key === 'Enter') setText(i, (e.currentTarget as HTMLInputElement).value)
                        if (e.key === 'Escape') editingText = null
                      }}
                      onblur={(e) => setText(i, (e.currentTarget as HTMLInputElement).value)}
                    />
                  {:else}
                    <span class="studio-words"
                      >{line.text}{#if line.translation}<small class="studio-trans">{line.translation}</small>{/if}<small class="studio-time-under"
                        >{t ? fmtClock(t.start) : ''}</small
                      ></span
                    >
                    <button
                      type="button"
                      class="edit-btn"
                      title="修改歌詞"
                      aria-label="修改歌詞"
                      onclick={(e) => {
                        e.stopPropagation()
                        editingText = i
                      }}><Icon name="edit" /></button
                    >
                  {/if}
                </div>
                {#if check}
                  <button
                    type="button"
                    class="qa-flag"
                    title="{check.status === 'wrong' ? '可能不準' : '待確認'}：{check.reasons.join('；')}&#10;點一下從這句開始播放"
                    aria-label="播放這句"
                    onclick={(e) => (e.stopPropagation(), playLine(i))}><Icon name="warn" /></button
                  >
                {:else}<span></span>{/if}
                <div class="line-tools">
                  <span
                    class="studio-time"
                    title={t && outside(t)
                      ? '在剪掉的範圍裡，不會出現在伴唱帶'
                      : t?.mismatch
                      ? '歌詞改過，這是改之前的時間'
                      : draftLines.has(i) && savedTiming[i]
                        ? `還沒儲存（原本 ${fmtClock(savedTiming[i].start)}）`
                        : '開始時間'}>{t ? fmtClock(t.start) : '—'}</span
                  >
                  <button
                    type="button"
                    class="btn small set-now"
                    disabled={!t}
                    title="這句開始唱的那一刻按下：把這句的開頭設在目前播放的位置（選取的句子也可以按 Enter）"
                    aria-label="這裡開唱"
                    onclick={(e) => (e.stopPropagation(), setNow(i))}><Icon name="flag" /><span class="btn-text">這裡開唱</span></button
                  >
                  <div class="btn-split">
                    <button
                      type="button"
                      class="btn small ai-btn"
                      disabled={!t || t.mismatch || !!pendingJob}
                      title={pendingJob ? 'AI 對時進行中' : 'AI 這句重新對時'}
                      aria-label="AI 這句重新對時"
                      onclick={(e) => (e.stopPropagation(), retime(i, 'line'))}><Icon name="sparkle" /><span class="btn-text">對時</span></button
                    >
                    <button
                      type="button"
                      class="btn small ai-btn ai-more"
                      disabled={!t || t.mismatch}
                      aria-haspopup="menu"
                      title="其他對時方式"
                      aria-label="其他對時方式"
                      onclick={(e) => (e.stopPropagation(), retimeMenu(e.currentTarget, i))}><Icon name="caret" /></button
                    >
                  </div>
                </div>
              </div>
            {/if}
          {/each}
          {#if gap >= 0 && gap === lyricIdx.length}{@render nowMark()}{/if}
        </div>
        <div class="now-back">
          {#if away}<button type="button" class="btn small" onclick={() => showPosition('smooth')}>回到目前位置</button>{/if}
        </div>
        <footer class="studio-foot" class:active={dirty || history.canUndo || history.canRedo}>
          <span class="muted ellipsis grow">{dirty ? `${draftCount} 句未儲存${statusText ? `：${statusText}` : ''}` : statusText}</span>
          {#if history.canUndo || history.canRedo}<UndoButtons {history} disabled={saving || previewing} onstep={undo} />{/if}
          {#if dirty}
            <button type="button" class="btn" disabled={saving} title="還原到上次儲存的狀態" onclick={discard}>放棄修改</button>
            <button type="button" class="btn primary" disabled={saving} title="儲存調整（Ctrl+S）" onclick={() => save()}>儲存</button>
          {/if}
          <button type="button" class="btn" class:primary={!dirty} disabled={(song.status.lyrics !== 'done' && !song.info.prebuilt) || saving} title="用調整後的歌詞與時間重新製作" onclick={runKaraoke}
            >{dirty ? '儲存並' : ''}{['pending', 'no_lyrics'].includes(song.status.karaoke) ? '製作伴唱帶' : '更新伴唱帶'}</button
          >
        </footer>
      </div>
    </div>
    {#if sheetOpen}
      <div class="phone-sheet-backdrop phone-only" role="presentation" onclick={(e) => e.target === e.currentTarget && (sheetOpen = false)}>
        <div class="phone-sheet" role="dialog" aria-label="播放選項">
          <div class="phone-sheet-head">
            <div class="grow">
              <div class="song-title">{song.title}{#if song.artist}<span class="artist">{song.artist}</span>{/if}</div>
              {#if song.info.note}<div class="song-meta">{song.info.note}</div>{/if}
            </div>
            <button type="button" class="icon-btn" aria-label="收起" onclick={() => (sheetOpen = false)}><Icon name="close" size={18} /></button>
          </div>
          <div class="phone-sheet-row">{@render actions()}</div>
          <div class="phone-sheet-row">{@render playback()}</div>
          <div class="phone-sheet-row">{@render trimTools()}</div>
          {@render notices()}
          <button
            type="button"
            class="btn primary"
            disabled={song.status.lyrics !== 'done' || saving}
            onclick={() => ((sheetOpen = false), runKaraoke())}
            >{dirty ? '儲存並' : ''}{['pending', 'no_lyrics'].includes(song.status.karaoke) ? '製作伴唱帶' : '更新伴唱帶'}</button
          >
        </div>
      </div>
    {/if}
  </div>
</div>
