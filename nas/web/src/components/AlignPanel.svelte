<script lang="ts">
  // 手動逐字對齊一句（AI 對不上的時候）：播放時每個字開唱按一下（敲拍子），再到波形上拖線微調。
  // 只改這裡的複本；按「完成」才交給播放畫面放進草稿。
  import { onMount, untrack } from 'svelte'
  import Icon from './Icon.svelte'

  type Word = { text: string; start: number; end: number }
  let props: {
    index: number
    words: Word[]
    /** 人聲的網址（依序試到能解碼的為止） */
    audio: string[]
    now: number
    paused: boolean
    time: () => number
    seek: (t: number) => void
    play: () => void
    pause: () => void
    ondone: (words: Word[]) => void
    oncancel: () => void
  } = $props()

  // 開著的時候外面重讀時間也不影響正在敲的內容
  const original = untrack(() => props.words.map((w) => ({ ...w })))
  const n = original.length
  let words = $state(original.map((w) => ({ ...w })))
  let next = $state(0) // 下一次按下是第幾個字開唱；n = 整句唱完；n + 1 = 敲完了
  let stopAt = $state(0) // 「播放這句」播到這裡停（0 = 一直播）

  const PPS = 100 // 波形每秒幾 px
  const RATE = 100 // 波形資料每秒幾格
  let peaks = $state.raw<Float32Array | null>(null)
  let waveState = $state<'loading' | 'ready' | 'failed'>('loading')
  let canvas = $state<HTMLCanvasElement>()
  let width = $state(0)
  let view = $state(Math.max(0, original[0].start - 1)) // 波形左緣是第幾秒

  export const changed = () => words.some((w, i) => w.start !== original[i].start || w.end !== original[i].end)

  onMount(() => {
    props.pause()
    props.seek(Math.max(0, original[0].start - 2))
    loadPeaks()
  })

  async function loadPeaks() {
    const ctx = new AudioContext()
    for (const url of props.audio) {
      try {
        const res = await fetch(url)
        if (!res.ok) continue
        const buf = await ctx.decodeAudioData(await res.arrayBuffer())
        const data = buf.getChannelData(0)
        const step = buf.sampleRate / RATE
        const out = new Float32Array(Math.ceil(data.length / step))
        let max = 0
        for (let i = 0; i < data.length; i++) {
          const k = Math.floor(i / step)
          const v = Math.abs(data[i])
          if (v > out[k]) out[k] = v
          if (v > max) max = v
        }
        if (max) for (let k = 0; k < out.length; k++) out[k] /= max
        peaks = out
        waveState = 'ready'
        break
      } catch {
        /* 這個格式解不開：試下一個 */
      }
    }
    if (!peaks) waveState = 'failed'
    ctx.close()
  }

  const r3 = (x: number) => Math.round(x * 1000) / 1000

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
    if (props.paused) return props.play() // 暫停時按是開始播，不記時間
    stopAt = 0
    if (next > n) return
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
    }
    next = k + 1
  }

  /** 從第 k 個字重敲：退回它前面一點開始播。 */
  function from(k: number) {
    next = k
    stopAt = 0
    props.seek(Math.max(0, words[Math.max(0, k - 1)].start - 1.5))
    props.play()
  }

  function audition() {
    stopAt = words[n - 1].end + 0.3
    props.seek(Math.max(0, words[0].start - 0.5))
    props.play()
  }

  $effect(() => {
    void props.now // 跟著播放重算；位置要讀現在的（剛跳播時 now 還是舊的）
    if (stopAt && !props.paused && props.time() >= stopAt) {
      stopAt = 0
      props.pause()
    }
  })

  // 播放位置跑出看得到的範圍時，波形翻頁
  $effect(() => {
    const t = props.now
    const span = width / PPS
    untrack(() => {
      if (span && !drag && (t < view || t > view + span * 0.9)) view = Math.max(0, t - span * 0.15)
    })
  })

  // ---- 波形上拖曳 ----
  // 邊界 b：第 b-1 個字的結尾、第 b 個字的開頭。兩者相接時一起動；中間有空檔時是兩條線
  type Drag = { x: number; view: number; moved: boolean; edges: { b: number; side: 'start' | 'end' | 'both' }[] }
  let drag: Drag | null = null

  const linked = (b: number) => b > 0 && b < n && words[b].start - words[b - 1].end < 0.001
  const xOf = (t: number) => (t - view) * PPS

  function edgesAt(x: number, slack: number) {
    const out: (Drag['edges'][number] & { d: number })[] = []
    for (let b = 0; b <= n; b++) {
      const add = (side: 'start' | 'end' | 'both', t: number) => {
        const d = Math.abs(xOf(t) - x)
        if (d <= slack) out.push({ b, side, d })
      }
      if (linked(b)) add('both', words[b].start)
      else {
        if (b > 0) add('end', words[b - 1].end)
        if (b < n) add('start', words[b].start)
      }
    }
    const best = Math.min(...out.map((e) => e.d))
    return out.filter((e) => e.d - best < 1)
  }

  function down(e: PointerEvent) {
    canvas!.setPointerCapture(e.pointerId)
    drag = { x: e.offsetX, view, moved: false, edges: edgesAt(e.offsetX, e.pointerType === 'touch' ? 14 : 7) }
  }

  function move(e: PointerEvent) {
    if (!drag) {
      canvas!.style.cursor = edgesAt(e.offsetX, 7).length ? 'ew-resize' : 'pointer'
      return
    }
    const dx = e.offsetX - drag.x
    if (!drag.moved && Math.abs(dx) < 3) return
    drag.moved = true
    if (!drag.edges.length) {
      view = Math.max(0, drag.view - dx / PPS) // 拖空白處：捲動
      return
    }
    // 好幾條線疊在一起（零長度的字）：往右拖拿最後面那條，往左拖拿最前面那條
    if (drag.edges.length > 1) drag.edges = [drag.edges.at(dx > 0 ? -1 : 0)!]
    const { b, side } = drag.edges[0]
    const lower = b === 0 ? 0 : side === 'start' ? words[b - 1].end : words[b - 1].start
    const upper = b === n ? Infinity : side === 'end' ? words[b].start : words[b].end
    const t = r3(Math.min(upper, Math.max(lower, view + e.offsetX / PPS)))
    if (side !== 'start') words[b - 1].end = t
    if (side !== 'end') words[b].start = t
  }

  function up(e: PointerEvent) {
    if (drag && !drag.moved) props.seek(Math.max(0, view + e.offsetX / PPS))
    drag = null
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

    words.forEach((w, i) => {
      g.fillStyle = color(i === next ? '--accent' : '--muted')
      g.globalAlpha = i === next ? 0.3 : i % 2 ? 0.1 : 0.2
      g.fillRect(xOf(w.start), 0, (w.end - w.start) * PPS, h)
    })
    g.globalAlpha = 1
    if (peaks) {
      g.fillStyle = color('--muted')
      for (let x = 0; x < width; x++) {
        const v = peaks[Math.floor((view + x / PPS) * RATE)] ?? 0
        const bar = v * (h - 24)
        g.fillRect(x, 20 + (h - 24 - bar) / 2, 1, Math.max(1, bar))
      }
    }
    g.fillStyle = color('--accent')
    for (const w of words) for (const t of [w.start, w.end]) g.fillRect(xOf(t) - 1, 0, 2, h)
    g.fillStyle = color('--text')
    g.font = `13px ${color('--lyric-font')}`
    for (const w of words) if (w.end - w.start > 0.08) g.fillText(w.text, xOf(w.start) + 4, 14, (w.end - w.start) * PPS - 6)
    g.fillStyle = color('--err')
    g.fillRect(xOf(props.now), 0, 2, h)
  })

  const fill = (w: Word) => (w.end <= w.start ? (props.now >= w.end ? 100 : 0) : Math.min(1, Math.max(0, (props.now - w.start) / (w.end - w.start))) * 100)
</script>

<div class="align-panel">
  <h3>第 {props.index + 1} 句・手動對齊</h3>
  <div class="align-words">
    {#each words as w, k}
      <button type="button" class:next={k === next} title="從這個字重敲" style="--p:{fill(w)}%" onclick={() => from(k)}>{w.text.trim() || '␣'}</button>
    {/each}
  </div>
  <div class="align-wave" bind:clientWidth={width}>
    <canvas bind:this={canvas} aria-label="波形；拖曳直線調整字的時間" onpointerdown={down} onpointermove={move} onpointerup={up} onpointercancel={() => (drag = null)}></canvas>
    {#if waveState !== 'ready'}<span class="align-wave-state">{waveState === 'loading' ? '讀取波形…' : '讀不到波形，還是可以敲拍子'}</span>{/if}
  </div>
  <button type="button" class="btn primary align-tap" disabled={!props.paused && next > n} onclick={tap}>
    {#if props.paused}<Icon name="play" />播放
    {:else if next < n}「{words[next].text.trim()}」開唱
    {:else if next === n}整句唱完
    {:else}敲完了{/if}
    <kbd class="desk-only">空白鍵</kbd>
  </button>
  <p class="align-hint">每個字開唱時按一下，最後唱完再按一下。點某個字從那裡重敲；拖波形上的直線微調。</p>
  <div class="align-foot">
    <button type="button" class="btn" onclick={audition}><Icon name="play" />播放這句</button>
    <span class="grow"></span>
    <button type="button" class="btn" onclick={props.oncancel}>取消</button>
    <button type="button" class="btn primary" onclick={() => props.ondone($state.snapshot(words))}>完成</button>
  </div>
</div>
