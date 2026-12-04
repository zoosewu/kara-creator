# NAS 伺服器（Go）

## 目標

- **閒置時幾乎不用資源**：常駐記憶體目標 < 40 MB；閒置時**不碰硬碟**（不輪詢掃描，NAS 硬碟才能休眠）
- 單一執行檔：前端打包後 `go:embed` 進去；只依賴外部的 `ffmpeg` / `ffprobe`、`yt-dlp`、`deno`、`git`
- 第三方 Go 套件盡量少：建議只用 huma v2（REST + OpenAPI）、fsnotify（檔案監看）；路由用標準函式庫（Go 1.22 起的 `net/http` pattern）
- 不需要資料庫：資料就是 data.md 定義的 JSON 檔，啟動時讀進記憶體

## 啟動參數

```
kara-nas --library /Volumes/Media/kara [--data <路徑>] [--export <路徑>] [--listen :8765] [--worker-token …]
         [--tools <放 yt-dlp、deno 的資料夾>] [--fonts <內建字型資料夾>] [--init]
kara-nas openapi            # 輸出 OpenAPI 規格（docs/openapi.json，CI 檢查是否過期）
kara-nas restore [--overwrite] [--replace 歌曲id=網址]   # 從資料備份重建曲庫（伺服器要先關閉；data.md「資料備份」）
```

每個參數都有對應的環境變數（`KARA_LIBRARY`、`KARA_DATA`、`KARA_EXPORT`、`KARA_LISTEN`、`KARA_WORKER_TOKEN`、`KARA_TOOLS`、`KARA_FONTS`），container 用。
預設監聽所有網路介面（NAS 的用途就是給區域網路用，不需要登入）。

關閉（SIGINT / SIGTERM）：停止接新請求 → 取消下載（yt-dlp 子程序終止）與 NAS 本機的 ffmpeg → 把排隊中的工作寫到磁碟 → 1 秒內結束。
進行中的 AI 任務不等，worker 下一次心跳會收到 404 自己丟掉。

## 模組（nas/internal/）

各模組的職責見 architecture.md「repo 目錄結構」。測試方式：

| 模組 | 測試 |
| --- | --- |
| `lyrics`（解析、寫回、括號讀音、語言判斷、原始歌詞的新舊句子對應） | 規格測試（`lyrics_parse`、`paren`、`language`、`lyrics_plain`）；新舊句子用和 Python `difflib.SequenceMatcher(autojunk=False).get_opcodes()` 相同的演算法對應（`difflib` 套件） |
| `titles` | 規格測試 |
| `library`（排序的編號規則、刪資料夾時內容移到上一層） | 規格測試（`catalog`） |
| `export`（檔名規則、同名編號、非法字元換成全形底線） | 規格測試（`export_names`）＋實際放置檔案 |
| `timing`（連鎖往前 / 往後推、壓縮；AI 對時的套用：上一句尾音截到 anchor） | 規格測試（`shift_timing`） |
| `readings` | 規格測試（`readings`） |
| `fingerprint` | 規格測試（`fingerprint`） |
| `planner`（狀態、標題畫面、要不要燒翻譯、語言、指紋） | 情境測試 |
| `download` | 用假的 yt-dlp 測試 |
| `inbox` | id 演算法、等檔案寫完 |
| `scheduler`、`jobs`、`pipeline` | 用假的 worker 測試；`api.TestEndToEnd` 跑完整條流程 |

## 下載

- 用 yt-dlp 官方的單一執行檔（macOS：`yt-dlp_macos`；Linux：`yt-dlp_linux` / `yt-dlp_linux_aarch64`），放 `--tools`。
  它內含 Python，**NAS 上不必安裝 Python**。需要 deno（解 YouTube 的 JS）與 ffmpeg（合併影音）
- 流程：
  0. 新增時附上的歌詞先存進 `songs/<id>/lyrics.txt`：YouTube 的網址按下去的當下就存（網址裡就有 id），其他網站在取得資訊之後、下載影片之前存。
     下載失敗也不會遺失，之後同一個網址下載成功就直接有歌詞（曲庫裡已經有這首歌時不蓋掉現有的歌詞）
  1. `yt-dlp -J --no-playlist <網址>` 取得資訊 → 算出歌曲 id → 已經有這首就略過
  2. 下載到 `songs/<id>/.downloading/`：格式（`VideoFormat` 優先 H.264 + AAC，合併成 mp4）；
     用 `--newline --progress-template` 解析進度；取消時終止子程序（`.part` 留著下次續傳）；
     YouTube 回 403 時重新取得一次資訊與網址再試（常常是暫時的）
  3. 完成後搬成 `source.<ext>`，寫 song.json（含 sha256、ffprobe 的寬高）
- 同時最多下載 2 首
- `song.json` 的 `meta_version` 記歌曲資訊欄位的版本，欄位有增加時可以替舊紀錄補抓
- yt-dlp 自動更新：啟動時與每天檢查一次。更新前把目前的執行檔留成 `yt-dlp.prev`；UI 的「系統」顯示版本，
  可以一鍵退回上一版（新版下載失敗時用）

## 手動放入（inbox）

- 監看 `<library>/inbox/`（fsnotify；macOS 是 kqueue），**不輪詢**
- 大小 5 秒沒變才匯入；略過 `.part`、`.ytdl`、`.temp`、`.fNNN.ext`；id = `local-` + sha1(`檔名:大小`)[:8]，重複放入會略過並記錄
- 直接放在 inbox 的檔案、或放在 inbox 子資料夾裡的第一個影音檔都可以；匯入時**搬到** `songs/<id>/source.<ext>`（原檔名記在 `original_name`），子資料夾變空就刪掉
- 歌名與歌手從檔名辨識（「歌手 - 歌名.mp4」最準）

## 排程器

### 工作（job）與任務（task）

- **工作**：使用者層級的要求。一首歌一件工作：「這 12 首製作伴唱帶」會建立 12 件工作
- 一件工作 = 一首歌 + 步驟（`download`、`separate`、`karaoke`、`check`、`retime`）+ 選項（`force`、`realign`、`line`、`mode`、`anchor`、`next`、`targets`）
- 工作執行時一步一步問 planner「下一個動作是什麼」：
  - NAS 本機動作（下載、抽音軌、封裝、轉 speech.wav、套用結果）在 NAS 的 goroutine 做；匯出由使用者按「匯出」時才做
  - AI 動作建立**任務**放進任務佇列，等 worker 領走；完成後套用結果，再問下一步
- **同一首歌同時只有一件工作在跑**（後來的排隊等前一件結束），所以不會有兩台 worker 同時改同一首歌
- 不同首歌的工作同時進行：下載最多 2 首；NAS 本機的 ffmpeg 動作最多 2 個；AI 任務由有幾台 worker 決定

### 優先順序

| 等級 | 任務 | 通道 |
| --- | --- | --- |
| 即時 | `reading` | interactive |
| 互動 | 播放畫面的 AI 對時（`align_line` 先於 `align_from`）；編輯完按的製作伴唱帶（歌詞編輯器「儲存並製作伴唱帶」、播放畫面「更新伴唱帶」） | heavy |
| 批次 | 下載後一路製作、批次製作 / 重新處理 | heavy |

- 同一等級先到先做；互動等級裡 AI 對時最急：只重對一句（`align_line`）> 重對之後全部（`align_from`）> 其他互動任務
- **已經在跑的任務不會被中斷**：等級只決定 worker 下一次 lease 時拿到哪一件
- 派工（worker 來 lease 時）：在這個 worker 能做的任務中取最前面的順序；同一個順序裡**優先選輸入檔已在這台快取裡的**（快取不能讓比較不急的插隊），
  但等超過 2 分鐘的任務不再挑快取（避免一直被跳過）
- worker 版本不同、被停用、不支援這個任務種類（例如只開 interactive 的 worker）就不派

### 持久化

**還沒結束的工作**和最近的紀錄（最多 200 件、7 天）寫到 `<library>/cache/jobs.json`，
重新啟動後繼續排隊；執行到一半的本機動作重做（每一步都看紀錄檔判斷，重做是安全的）。

### 資料備份

- 佇列清空（所有工作都結束）時備份一次
- 曲庫有變動（改歌名、資料夾、歌詞、時間…）後安靜 30 秒備份一次（連續操作只跑一次）

寫 `data/`，有變動就 `git commit` + `git push`（push 失敗只記錄）。紀錄顯示在處理佇列的「資料備份」。

## REST API（`/api/v1`）

網頁前端和外部服務**共用同一套 API**。用 huma 定義，OpenAPI 從程式碼產生（`docs/openapi.json`），
每個欄位都寫說明。慣例：一首歌一個 id；GET 讀、POST 建立、PATCH 部分更新、PUT 取代、DELETE 刪除 / 取消；
花時間的處理都是工作（回 202 + `Location`）；錯誤一律 `{"detail": "說明"}`（RFC 9457 的 problem+json 也可以，但 detail 必須是給人看的繁中說明）。

| 端點 | 用途 |
| --- | --- |
| `GET /library` | 前端初次載入：資料夾、所有歌的摘要（含各階段狀態、疑慮數、目前的工作）、設定、worker 清單、工作清單 |
| `GET /songs` · `GET /songs/{id}` | 歌曲摘要 / 詳細（含 export 檔名、可播放的媒體清單） |
| `POST /songs` | 新增：`{url, folder, lyrics, make, prebuilt}` → 下載工作（`make=true` 一路做到伴唱帶） |
| `GET /songs/{id}/song-file` | 單首歌的匯出檔（.kara.json：資訊、網址、歌詞、時間軸），格式見 data.md |
| `POST /songs/import` | 匯入單首歌：`{file, folder, overwrite}`；已經有的套用（有歌詞或時間時沒給 overwrite 回 409），沒有的排下載 |
| `PATCH /songs/{id}` | 修改 info（歌名、演唱者、語言、備註、連結、翻譯、targets） |
| `PUT /songs/{id}/approval` | 已確認 / 取消確認 |
| `GET /songs/{id}/lyrics?view=doc\|file\|annotated\|plain` · `PUT /songs/{id}/lyrics` | 歌詞的四種檢視；需要自動讀音的句子還沒算好時，回應標示 `pending_readings` |
| `POST /lyrics/convert` | 文字 ↔ 結構互轉，含括號讀音轉換 |
| `GET /songs/{id}/timing` · `PATCH /songs/{id}/timing/lines/{n}` | 每句時間；移動單句（`{delta}` 或 `{start}`），回傳一起被推動的句子 |
| `POST /songs/{id}/timing/edits` | 依序套用一串調整（`{edits: [{line, delta 或 start} 或 {line, retime}], dry_run}`），全部成功才存檔；`dry_run` 只回傳結果，播放畫面用來預覽還沒儲存的調整 |
| `GET /jobs/{id}/result` | AI 對時（`retime`）做完的新時間；工作本身不存檔，放進 `timing/edits` 的 `retime` 才套用 |
| `PATCH /songs/{id}/lines/{n}` | 播放畫面直接改一句的文字或演唱者（改文字之後要重新對時） |
| `GET /songs/{id}/qa` | 對時檢查結果（只列有疑慮的句子） |
| `GET /media/{id}/{file}` | 媒體檔（支援 Range，給 `<video>` 播放與拖曳） |
| `GET /listen/{id}/{source\|vocals}` | 原始影片 / 人聲只有聲音的版本（m4a：AAC 直接複製，人聲轉 AAC 192k；第一次要求時產生，存在 `cache/listen/`）。歌曲的 `media[].audio` 就是這個網址 |
| `GET/POST /folders` · `PATCH/DELETE /folders/{id}` | 資料夾 |
| `POST /library/place` | 拖曳：把歌或資料夾放到某個資料夾、排在某個項目前面 |
| `POST /jobs` | 建立工作：`{songs: [id…], steps, force, realign, line, mode}`；批次時回傳建立了哪些、略過哪些（「略過 N 首」的規則在後端） |
| `GET /jobs` · `GET /jobs/{id}` · `GET /jobs/{id}/log?offset=` · `DELETE /jobs/{id}` | 工作清單、詳細、紀錄、取消 |
| `POST /jobs/{id}/retry` | 失敗或取消的工作用同樣的設定重試（新增歌曲時附上的歌詞、資料夾一起帶著） |
| `GET /workers` · `PATCH /workers/{name}` | AI 伺服器清單（名稱、GPU、版本是否相符、目前任務、最後連線時間）；停用 / 啟用 |
| `GET/PATCH /settings` | 全域設定：字幕大小、每種語言的字型 |
| `GET /fonts` · `GET /fonts/{sha256}` | 字型清單、字型檔（前端預覽用 `@font-face`） |
| `GET /system` | 版本（NAS、versions.json）、磁碟用量、yt-dlp 版本、資料備份狀態 |
| `POST /export` | 匯出：把「已確認」的伴唱帶同步到匯出資料夾（只在使用者按的時候） |
| `GET /backup`、`POST /backup/sync` | 資料備份的同步狀態（見 data.md「資料備份」）；馬上同步。狀態改變時送 `backup` 事件 |
| `GET /update`、`POST /update/check`、`PATCH /update` | 新版本檢查（`internal/update`，zoo-release docs/UPDATE.md）：讀 GitHub 最新 Release 的 `latest.json`，啟動 1 分鐘後、之後每 24 小時（距上次成功不到 24 小時就沿用；自動檢查失敗不顯示、一小時後再試）；手動檢查不受限制。版本在建置時寫進執行檔（`update.Version`），不是 主.次.修補（dev、main-xxxxxxx）的不自動檢查、不提示。狀態（上次檢查、最新版本、略過的 主.次、自動檢查）存在 `cache/update.json`；狀態改變時送 `update` 事件。`KARA_UPDATE_URL` 可以換成假的 latest.json 測試 |
| `GET /events` | Server-Sent Events，見下 |

「檔案位置」在畫面上顯示 NAS 上的路徑（可以複製），例如 SMB 分享路徑。

### 即時事件（不輪詢）

`GET /api/v1/events`（SSE），事件：

| 事件 | 資料 |
| --- | --- |
| `song` | 一首歌的摘要（狀態有變時） |
| `library` | 資料夾或排序有變（前端重抓 `/library`） |
| `job` | 工作摘要（狀態、階段、進度） |
| `job.log` | `{id, lines}` 新的紀錄行 |
| `worker` | worker 上線、離線、開始 / 結束任務 |
| `readings` | `{song}`：這首歌補上了假名，編輯器重新取得 |
| `settings` | 設定有變 |

連線時先送一個 `hello`（含目前的版本號）；斷線重連後前端重抓 `/library`。每 25 秒送註解行保持連線。

## 給 AI 的端點（`/worker/v1`）

見 [worker-protocol.md](worker-protocol.md)。不放進 OpenAPI 規格（或放在另一份規格），因為只有 worker 使用。

## 資源檢查清單

- [ ] 閒置時 RSS < 40 MB（`ps -o rss`）
- [ ] 閒置 10 分鐘沒有任何檔案讀寫（macOS `fs_usage -f filesys kara-nas`）
- [ ] 前端開著、沒有變動時沒有 API 請求（只有 SSE 心跳）
- [ ] 上千首歌的曲庫，`/library` 回應 < 100 ms
