// 單首歌的匯出檔（.kara.json）：資訊、網址、歌詞、時間軸。匯出在歌曲的「⋯」，匯入可以把檔案拖進曲庫或在設定裡選檔案。
import { api, ApiError, enc, type ImportResult, type SongView } from './api'
import { prefs } from './prefs.svelte'
import { store } from './state.svelte'
import { exportName } from './util'

export const SONG_FILE_EXT = '.kara.json'

/** 下載一首歌的匯出檔「演唱者 - 歌名.kara.json」。 */
export async function exportSong(song: SongView) {
  const file = await store.run(() => api<unknown>(`/songs/${enc(song.id)}/song-file`))
  if (!file) return
  const blob = new Blob([JSON.stringify(file, null, 2) + '\n'], { type: 'application/json' })
  const a = document.createElement('a')
  a.href = URL.createObjectURL(blob)
  a.download = exportName(song.title, song.artist).replace(/\.mp4$/, SONG_FILE_EXT)
  document.body.append(a) // 不放進頁面、或馬上收回網址的話，有的瀏覽器會用「download」當檔名
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(a.href), 1000)
}

/** 匯入一或多個匯出檔：曲庫裡已經有、而且有歌詞或時間的，先問要不要覆蓋；沒有的排下載（放進新歌預設資料夾）。 */
export async function importSongs(files: File[]) {
  const done: string[] = []
  const queued: string[] = []
  const failed: string[] = []
  for (const f of files) {
    let file: unknown
    try {
      file = JSON.parse(await f.text())
    } catch {
      failed.push(`${f.name}（不是歌曲檔）`)
      continue
    }
    const send = (overwrite: boolean) =>
      api<ImportResult>('/songs/import', { method: 'POST', body: { file, folder: prefs.newSongFolder, overwrite } })
    try {
      let r: ImportResult
      try {
        r = await send(false)
      } catch (e) {
        if (!(e instanceof ApiError) || e.status !== 409) throw e
        if (!confirm(`${e.message}。\n用檔案裡的歌詞與時間覆蓋？`)) continue
        r = await send(true)
      }
      ;(r.job ? queued : done).push(r.title)
    } catch (e) {
      failed.push(`${f.name}：${(e as Error).message}`)
    }
  }
  const parts = [
    done.length ? `已套用 ${done.join('、')}` : '',
    queued.length ? `${queued.join('、')} 下載後套用` : '',
    failed.length ? `沒能匯入 ${failed.join('；')}` : '',
  ].filter(Boolean)
  if (parts.length) store.notify(`匯入：${parts.join('；')}`, failed.length > 0)
}

/** 拖進來的是檔案（不是拖曳曲庫裡的歌）。 */
export const draggingFiles = (e: DragEvent) => Boolean(e.dataTransfer?.types.includes('Files'))
