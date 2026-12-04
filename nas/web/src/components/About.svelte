<script lang="ts">
  // 「關於」（zoo-release docs/UI.md 第 2 節）：放在設定的最後。
  import { api, type UpdateStatus } from '../lib/api'
  import { APP_NAME, ISSUES, LICENSE, RELEASES, REPO, TAGLINE, showVersion } from '../lib/about'
  import { store } from '../lib/state.svelte'
  import { fmtRelative } from '../lib/util'
  import OtherProjects from './OtherProjects.svelte'
  import UpdateCommands from './UpdateCommands.svelte'

  let u = $derived(store.update)
  let showCommands = $state(false)

  async function check() {
    const v = await store.run(() => api<UpdateStatus>('/update/check', { method: 'POST' }))
    if (v) store.update = v
  }
  async function setAuto(on: boolean) {
    const v = await store.run(() => api<UpdateStatus>('/update', { method: 'PATCH', body: { auto_check: on } }))
    if (v) store.update = v
  }
</script>

<section class="about">
  <div class="about-head">
    <strong>{APP_NAME}</strong>
    {#if u}<span class="muted mono">{showVersion(u.current)}</span>{/if}
    <span class="grow"></span>
    <button type="button" class="btn small" disabled={u?.checking} onclick={check}>檢查更新</button>
  </div>
  <p class="about-tagline">{TAGLINE}</p>
  {#if u}
    <div class="about-status">
      {#if u.checking}
        檢查中…
      {:else if u.failed}
        無法檢查更新 <button type="button" class="view-link" onclick={check}>重試</button>
      {:else if u.available}
        有新版本 {showVersion(u.latest)}
        <a href={RELEASES} target="_blank" rel="noopener">版本說明</a>
        <button type="button" class="btn small primary" onclick={() => (showCommands = !showCommands)}>更新</button>
      {:else if u.last_check && /^\d+\.\d+\.\d+$/.test(u.current)}
        已是最新版<span class="muted">（上次檢查：{fmtRelative(u.last_check)}）</span>
      {/if}
    </div>
    {#if showCommands && u.available}<UpdateCommands />{/if}
    <label class="check-field"
      ><input type="checkbox" checked={u.auto_check} onchange={(e) => setAuto(e.currentTarget.checked)} /> 自動檢查更新</label
    >
  {/if}
  <nav class="about-links">
    <a href={RELEASES} target="_blank" rel="noopener">版本說明</a> ·
    <a href={REPO} target="_blank" rel="noopener">原始碼</a> ·
    <a href={ISSUES} target="_blank" rel="noopener">回報問題</a> ·
    <a href="{REPO}/blob/main/LICENSE" target="_blank" rel="noopener">授權 {LICENSE}</a>
  </nav>
  <OtherProjects />
</section>
