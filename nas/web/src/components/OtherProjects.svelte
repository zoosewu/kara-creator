<script lang="ts">
  // 作者的其他專案（apex-code 的專案 API）。讀取失敗時整個區塊不顯示；介紹放不下就換行，不截斷。
  import { onMount } from 'svelte'
  import { ALL_PROJECTS, PROJECTS_API, SELF_ID } from '../lib/about'

  type Text = Record<string, string> | undefined
  type Project = {
    id: string
    name: string
    tagline?: Text
    platforms?: string[]
    links?: { repo?: string; homepage?: string }
    screenshots?: { src?: Text }[]
  }
  const PLATFORMS: Record<string, string> = {
    windows: 'Windows',
    macos: 'macOS',
    linux: 'Linux',
    browser: '瀏覽器',
    vscode: 'VS Code',
    docker: 'Docker',
  }
  const t = (v: Text) => v?.['zh-TW'] ?? v?.en ?? ''

  let projects = $state<Project[]>([])

  onMount(async () => {
    try {
      const res = await fetch(PROJECTS_API)
      if (!res.ok) return
      const data = await res.json()
      if (Array.isArray(data?.projects)) projects = data.projects.filter((p: Project) => p?.id && p.id !== SELF_ID && p.name)
    } catch {
      /* 離線、格式錯誤：不顯示 */
    }
  })
</script>

{#if projects.length}
  <section class="other-projects">
    <div class="other-head">
      <h4>作者的其他專案</h4>
      <a href={ALL_PROJECTS} target="_blank" rel="noopener">查看全部 →</a>
    </div>
    <div class="project-grid">
      {#each projects as p (p.id)}
        {@const cover = t(p.screenshots?.[0]?.src)}
        {@const platforms = (p.platforms ?? []).map((x) => PLATFORMS[x]).filter(Boolean)}
        <a class="project-card" href={p.links?.homepage || p.links?.repo} target="_blank" rel="noopener">
          {#if cover}<img src={cover} alt="" loading="lazy" />{:else}<span class="project-cover"></span>{/if}
          <span class="project-text">
            <strong>{p.name}</strong>
            {#if t(p.tagline)}<span>{t(p.tagline)}</span>{/if}
            {#if platforms.length}<span class="muted">{platforms.join(' · ')}</span>{/if}
          </span>
        </a>
      {/each}
    </div>
  </section>
{/if}
