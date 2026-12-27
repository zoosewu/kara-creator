<script lang="ts">
  import type { History } from '../lib/history.svelte'
  import Icon from './Icon.svelte'

  let { history, disabled = false, onstep }: { history: History<any>; disabled?: boolean; onstep: (way: 'undo' | 'redo') => void } = $props()
</script>

<span class="undo-buttons">
  <button type="button" class="icon-btn" disabled={disabled || !history.canUndo} title="復原（Ctrl+Z）" aria-label="復原" onclick={() => onstep('undo')}><Icon name="undo" size={18} /></button>
  <button type="button" class="icon-btn" disabled={disabled || !history.canRedo} title="重做（Ctrl+Shift+Z）" aria-label="重做" onclick={() => onstep('redo')}><Icon name="redo" size={18} /></button>
</span>
