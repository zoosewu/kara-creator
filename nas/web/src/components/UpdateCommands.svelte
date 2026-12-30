<script lang="ts">
  // Docker 不自動更新：列出兩台要執行的指令（點一下複製）（Release 頁面連結在旁邊的「版本說明」）。
  import { UPDATE_COMMANDS } from '../lib/about'
  import { store } from '../lib/state.svelte'
  import { copyText } from '../lib/util'

  async function copy(el: HTMLElement, cmd: string) {
    if (await copyText(cmd)) return store.notify('已複製指令')
    getSelection()?.selectAllChildren(el)
    store.notify('無法自動複製，已選取指令，請按 Ctrl+C', true)
  }
</script>

<div class="update-commands">
  <p>在伺服器上執行以下指令更新</p>
  {#each UPDATE_COMMANDS as [label, cmd]}
    <div class="update-cmd">
      <span class="muted">{label}</span>
      <button type="button" class="mono" title="複製" onclick={(e) => copy(e.currentTarget, cmd)}>{cmd}</button>
    </div>
  {/each}
</div>
