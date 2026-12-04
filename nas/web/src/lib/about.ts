// 「關於」頁與新版本橫幅（zoo-release docs/UI.md）：本專案的固定資訊與更新指令。
import type { UpdateStatus } from './api'

export const APP_NAME = 'Kara Creator'
export const TAGLINE = '把 YouTube 影片做成逐字變色的 KTV 伴唱帶'
export const LICENSE = 'AGPL-3.0'
export const REPO = 'https://github.com/zoosewu/kara-creator'
export const RELEASES = `${REPO}/releases`
export const ISSUES = `${REPO}/issues`
export const PROJECTS_API = 'https://zoosewu.github.io/apex-code/api/v1/projects.json'
export const ALL_PROJECTS = 'https://zoosewu.github.io/apex-code/'
export const SELF_ID = 'kara-creator'

/** Docker 不自動更新：兩台都要更新（AI 伺服器和 NAS 的版本不同時 NAS 不派任務）。 */
export const UPDATE_COMMANDS: [string, string][] = [
  ['NAS', 'docker compose -f compose.nas.yml pull && docker compose -f compose.nas.yml up -d'],
  ['AI 伺服器', 'docker compose -f compose.ai.yml pull && docker compose -f compose.ai.yml up -d'],
]

/** 不是 Release 建置的（dev、main-xxxxxxx）原樣顯示，其他加 v。 */
export const showVersion = (v?: string | null) => (v && /^\d+\.\d+\.\d+$/.test(v) ? `v${v}` : v || '')

/** 橫幅的「略過此版本」記的 主.次。 */
export const majorMinor = (u: UpdateStatus) => (u.latest ?? '').split('.').slice(0, 2).join('.')
