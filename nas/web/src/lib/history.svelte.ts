/** 復原 / 重做：每一步記的是「動作之前的樣子」（整份內容，不記差異）。 */
const LIMIT = 200

export class History<S> {
  #past = $state.raw<S[]>([])
  #future = $state.raw<S[]>([])
  canUndo = $derived(this.#past.length > 0)
  canRedo = $derived(this.#future.length > 0)

  /** 動作成功後（或動手改之前）記下動作之前的樣子。 */
  record(before: S) {
    this.#past = [...this.#past, before].slice(-LIMIT)
    this.#future = []
  }

  /** 退一步（或重做一步）：回傳要換回的樣子；now 由那一步算出現在的樣子，留給反方向用。 */
  step(way: 'undo' | 'redo', now: (target: S) => S): S | undefined {
    const from = way === 'undo' ? this.#past : this.#future
    const target = from.at(-1)
    if (target === undefined) return undefined
    const current = now(target)
    if (way === 'undo') {
      this.#past = from.slice(0, -1)
      this.#future = [...this.#future, current]
    } else {
      this.#future = from.slice(0, -1)
      this.#past = [...this.#past, current]
    }
    return target
  }

  clear() {
    this.#past = []
    this.#future = []
  }
}

/** Ctrl+Z / Ctrl+Shift+Z / Ctrl+Y（Mac 是 ⌘）；正在打字的欄位留給瀏覽器自己的復原。 */
export function historyKey(e: KeyboardEvent): 'undo' | 'redo' | null {
  if (!(e.ctrlKey || e.metaKey) || e.altKey) return null
  if ((e.target as HTMLElement | null)?.closest?.('input:not([type=range]):not([type=checkbox]), textarea')) return null
  const key = e.key.toLowerCase()
  if (key === 'z') return e.shiftKey ? 'redo' : 'undo'
  return key === 'y' && !e.shiftKey ? 'redo' : null
}
