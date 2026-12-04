<script lang="ts">
  // 新版本橫幅（zoo-release docs/UI.md 第 1 節）：主版或次版較新、沒有略過時浮在右下角，不推擠版面。
  import { api, type UpdateStatus } from '../lib/api'
  import { RELEASES, majorMinor, showVersion } from '../lib/about'
  import { store } from '../lib/state.svelte'
  import Icon from './Icon.svelte'
  import UpdateCommands from './UpdateCommands.svelte'

  let u = $derived(store.update)
  let showCommands = $state(false)

  async function skip() {
    if (!u) return
    const v = await store.run(() => api<UpdateStatus>('/update', { method: 'PATCH', body: { skipped: majorMinor(u) } }))
    if (v) store.update = v
  }
</script>

{#if u?.banner && !store.updateLater}
  <div class="update-banner" role="status">
    <div class="update-row">
      <span>有新版本 {showVersion(u.latest)}</span>
      <span class="grow"></span>
      <a class="btn small" href={RELEASES} target="_blank" rel="noopener">版本說明</a>
      <button type="button" class="btn small" onclick={skip}>略過此版本</button>
      <button type="button" class="btn small primary" aria-expanded={showCommands} onclick={() => (showCommands = !showCommands)}>更新</button>
      <button type="button" class="icon-btn" title="稍後" aria-label="稍後" onclick={() => (store.updateLater = true)}><Icon name="close" size={16} /></button>
    </div>
    {#if showCommands}<UpdateCommands />{/if}
  </div>
{/if}
