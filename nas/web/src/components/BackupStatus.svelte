<script lang="ts">
  // 標題列的資料備份同步狀態：平常只有一個圖示（滑上去看時間），失敗時變橘色並寫「同步失敗」；點開看細節、馬上同步。
  import { api, type BackupView } from '../lib/api'
  import { store } from '../lib/state.svelte'
  import { fmtDateTime } from '../lib/util'
  import Icon from './Icon.svelte'

  let open = $state(false)
  let box = $state<HTMLDivElement>()
  let b = $derived(store.backup)
  let failed = $derived(Boolean(b?.error))

  let summary = $derived.by(() => {
    if (!b) return ''
    if (b.running) return '資料備份同步中…'
    if (b.error) return '資料備份同步失敗'
    if (b.unpushed) return '有備份還沒推上去'
    if (b.pending) return '有變更，稍後同步'
    if (b.mode === 'local') return '資料備份只存在 NAS 上（data/ 不是 git repo）'
    const at = b.mode === 'remote' ? b.last_push : b.last_commit || b.last_run
    return at ? `已同步 ${fmtDateTime(at)}` : '還沒同步過'
  })

  async function syncNow() {
    const v = await store.run(() => api<BackupView>('/backup/sync', { method: 'POST' }))
    if (v) store.backup = v
  }
</script>

<svelte:window
  onmousedown={(e) => open && !box?.contains(e.target as Node) && (open = false)}
  onkeydown={(e) => open && e.key === 'Escape' && (open = false)}
/>

{#if b}
  <div class="backup-status" bind:this={box}>
    <button
      type="button"
      class="view-link"
      class:failed
      class:running={b.running}
      title={summary}
      aria-label={summary}
      aria-expanded={open}
      onclick={() => (open = !open)}><Icon name="cloud" size={16} />{#if failed}<span>同步失敗</span>{/if}</button
    >
    {#if open}
      <div class="backup-pop" role="dialog" aria-label="資料備份">
        <div class="backup-head">{summary}</div>
        <dl class="facts">
          <dt>最後備份</dt><dd>{fmtDateTime(b.last_run) || '—'}</dd>
          {#if b.mode !== 'local'}<dt>最後 commit</dt><dd>{fmtDateTime(b.last_commit) || '—'}</dd>{/if}
          {#if b.mode === 'remote'}<dt>最後 push</dt><dd>{fmtDateTime(b.last_push) || '—'}</dd>{/if}
        </dl>
        {#if b.error}<p class="backup-error" title={b.error}>{b.error.split('\n')[0]}</p>{/if}
        <button type="button" class="btn small" disabled={b.running} onclick={syncNow}>立即同步</button>
      </div>
    {/if}
  </div>
{/if}
