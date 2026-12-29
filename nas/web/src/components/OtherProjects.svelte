<script lang="ts">
  // 作者的其他專案（apex-code 的專案 API）。先顯示上次的資料，超過一天才在背景更新；
  // 讀不到就維持原樣，沒有資料時整個區塊不顯示。介紹放不下就換行，不截斷。
  import { onMount } from 'svelte'
  import { ALL_PROJECTS, PROJECTS_API, SELF_ID } from '../lib/about'
  import { load, save } from '../lib/util'

  type Text = Record<string, string> | undefined
  type Project = {
    id: string
    name: string
    tagline?: Text
    platforms?: string[]
    links?: { repo?: string; homepage?: string }
    thumbnail?: { src?: Text } | null
  }
  /** 存 API 回傳的原始內容，顯示時才排除自己與選語言。 */
  type Cache = { at: number; data: { projects: Project[] } }

  const CACHE_KEY = 'otherProjects'
  const DAY = 24 * 60 * 60 * 1000
  const PLATFORMS: Record<string, string> = {
    windows: 'Windows',
    macos: 'macOS',
    linux: 'Linux',
    browser: '瀏覽器',
    vscode: 'VS Code',
    docker: 'Docker',
  }
  const t = (v: Text) => v?.['zh-TW'] ?? v?.en ?? ''
  const isValid = (data?: Cache['data']) => Array.isArray(data?.projects)

  const stored = load<Cache | null>(CACHE_KEY, null)
  const cached = isValid(stored?.data) ? stored : null

  let data = $state.raw(cached?.data)
  let projects = $derived((data?.projects ?? []).filter((p) => p?.id && p.id !== SELF_ID && p.name))

  onMount(async () => {
    if (cached && Date.now() - cached.at < DAY) return
    try {
      const res = await fetch(PROJECTS_API)
      if (!res.ok) return
      const fresh = await res.json()
      if (!isValid(fresh)) return
      data = fresh
      save(CACHE_KEY, { at: Date.now(), data: fresh })
    } catch {
      /* 離線、格式錯誤：維持原樣 */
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
        {@const cover = t(p.thumbnail?.src)}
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
