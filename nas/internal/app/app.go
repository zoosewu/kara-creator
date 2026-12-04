// Package app 組裝 NAS 伺服器的所有元件（曲庫、排程器、處理流程、工作佇列、下載、手動放入、匯出、備份、字型、讀音），
// 並提供 API 用的操作。API 那層只做 HTTP 的轉換。
package app

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	kara "github.com/zoosewu/kara-creator"
	"github.com/zoosewu/kara-creator/nas/internal/backup"
	"github.com/zoosewu/kara-creator/nas/internal/config"
	"github.com/zoosewu/kara-creator/nas/internal/download"
	"github.com/zoosewu/kara-creator/nas/internal/events"
	"github.com/zoosewu/kara-creator/nas/internal/export"
	"github.com/zoosewu/kara-creator/nas/internal/fonts"
	"github.com/zoosewu/kara-creator/nas/internal/inbox"
	"github.com/zoosewu/kara-creator/nas/internal/jobs"
	"github.com/zoosewu/kara-creator/nas/internal/library"
	"github.com/zoosewu/kara-creator/nas/internal/media"
	"github.com/zoosewu/kara-creator/nas/internal/migrate"
	"github.com/zoosewu/kara-creator/nas/internal/pipeline"
	"github.com/zoosewu/kara-creator/nas/internal/planner"
	"github.com/zoosewu/kara-creator/nas/internal/readings"
	"github.com/zoosewu/kara-creator/nas/internal/scheduler"
	"github.com/zoosewu/kara-creator/nas/internal/song"
	"github.com/zoosewu/kara-creator/nas/internal/store"
	"github.com/zoosewu/kara-creator/nas/internal/update"
	wp "github.com/zoosewu/kara-creator/nas/internal/workerproto"
)

// App 是開啟中的 NAS 伺服器。
type App struct {
	Cfg      config.Config
	Versions kara.Versions
	Store    *store.Store
	Media    media.Tools
	Sched    *scheduler.Scheduler
	Pipe     *pipeline.Pipeline
	Jobs     *jobs.Manager
	Inbox    *inbox.Inbox
	Exporter *export.Exporter
	Backup   *backup.Backup
	Update   *update.Checker
	Fonts    *fonts.Catalog
	Readings *readings.Cache
	Down     *download.Downloader
	Events   *events.Hub

	// ChangeDelay 是曲庫有變動後安靜多久才收尾（預設 30 秒；測試可以縮短）。
	ChangeDelay time.Duration
	Now         func() time.Time

	mu     sync.Mutex
	views  map[string]*SongView // 每首歌的狀態快取；nil = 要重算
	dirty  map[string]bool
	flush  *time.Timer // 合併短時間內的多次變動，再送 song 事件
	wrapup *time.Timer
	// 資料備份的同步狀態（BackupStatus）：有變動還沒同步、正在同步幾次
	backupPending bool
	backupRunning int
	backupMu      sync.Mutex
	inflight      map[string]chan struct{} // 正在算的讀音（快取鍵 → 算完時關閉）
	names         map[string]string        // 每首歌在匯出資料夾裡的相對路徑（refreshNames 更新）
	ytdlp         string                   // yt-dlp 版本
	started       time.Time
}

// New 開啟曲庫、組裝所有元件（還沒開始執行，見 Run）。
func New(cfg config.Config) (*App, error) {
	if cfg.Export == "" {
		cfg.Export = filepath.Join(cfg.Library, "export")
	}
	if cfg.Data == "" {
		cfg.Data = filepath.Join(cfg.Library, "data")
	}
	st, err := store.Open(cfg.Library, cfg.Init)
	if err != nil {
		return nil, err
	}
	a := &App{Cfg: cfg, Versions: kara.Current, Store: st, Media: media.DefaultTools(cfg.Tools), Events: events.New(),
		ChangeDelay: 30 * time.Second, Now: time.Now, views: map[string]*SongView{}, dirty: map[string]bool{},
		inflight: map[string]chan struct{}{}, started: time.Now()}
	if d := os.Getenv("KARA_CHANGE_DELAY"); d != "" {
		if v, err := time.ParseDuration(d); err == nil {
			a.ChangeDelay = v
		}
	}

	fontDirs := []string{st.Path(store.FontsDir)}
	if cfg.Fonts != "" {
		fontDirs = append(fontDirs, cfg.Fonts)
	}
	if a.Fonts, err = fonts.Scan(fontDirs, a.loadFontCache()); err != nil {
		return nil, err
	}
	a.saveFontCache()
	// 讀音規則改版的遷移要用改版前的讀音：OpenCache 會丟掉舊版的資料，所以先讀出來
	readingsPath := st.Path(store.CacheDir, "readings.jsonl")
	var oldReadings map[string][]readings.Span
	pinReadings := a.Versions.Reading > migrate.FromReading && !st.Library().Migrated(migrate.ReadingsV3)
	if pinReadings {
		if oldReadings, err = readings.LoadSpans(readingsPath, migrate.FromReading); err != nil {
			return nil, err
		}
	}
	if a.Readings, err = readings.OpenCache(readingsPath, a.Versions.Reading); err != nil {
		return nil, err
	}

	a.Sched = scheduler.New(scheduler.Options{Versions: a.Versions, Token: cfg.WorkerToken, WorkDir: st.Path(store.WorkDir),
		Fonts: a.Fonts.Path})
	for _, name := range a.loadDisabled() {
		a.Sched.SetDisabled(name, true)
	}
	a.Sched.OnEvent = func(e scheduler.Event) {
		a.Events.Publish("worker", map[string]string{"name": e.Name})
		a.Jobs.Kick() // 排程器放開鎖之後才呼叫 OnEvent：Kick 回頭查 Workers() 不會互相等待
	}

	a.Pipe = pipeline.New(pipeline.Deps{Store: st, Media: a.Media, AI: a.Sched, Fonts: a.fontFor, Versions: a.Versions})
	a.Exporter = &export.Exporter{Root: cfg.Export}
	a.Backup = &backup.Backup{Store: st, Dir: cfg.Data, StatusPath: st.Path(store.CacheDir, "backup-status.json")}
	a.Update = update.New(st.Path(store.CacheDir, "update.json"))
	if u := os.Getenv("KARA_UPDATE_URL"); u != "" { // 測試用：換成假的 latest.json
		a.Update.URL = u
	}
	a.Update.OnChange = func(v update.UpdateStatus) { a.Events.Publish("update", v) }
	a.Down = &download.Downloader{Store: st, Media: a.Media, YTDLP: tool(cfg.Tools, "yt-dlp", "yt-dlp_linux", "yt-dlp_macos"),
		Deno: optionalTool(cfg.Tools, "deno"), Node: optionalTool(cfg.Tools, "node"), FFmpeg: filepath.Dir(a.Media.FFmpeg)}
	a.Inbox = &inbox.Inbox{Store: st, Media: a.Media, Log: func(s string) { log.Print(s) }}
	a.Jobs = jobs.New(jobs.Config{Runner: &runner{a}, Path: st.Path(store.CacheDir, "jobs.json"),
		ProcessLimit: a.processLimit, OnIdle: a.onIdle, OnEvent: a.onJobEvent})

	if pinReadings {
		if err := a.migrateReadings(oldReadings); err != nil {
			return nil, err
		}
	}

	st.OnChange = func(c store.Change) {
		if c.Kind == "song" {
			a.invalidate(c.ID)
		} else {
			a.Events.Publish("library", nil)
		}
	}
	return a, nil
}

// tool 找外部工具：--tools 資料夾優先，其次 PATH。
func tool(dir string, names ...string) string {
	for _, n := range names {
		if dir != "" {
			if p, err := exec.LookPath(filepath.Join(dir, n)); err == nil {
				return p
			}
		}
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return names[0]
}

func optionalTool(dir, name string) string {
	if p := tool(dir, name); filepath.IsAbs(p) {
		return p
	}
	return ""
}

// Handler 回傳 worker 協定的 handler（/worker/v1）。
func (a *App) WorkerHandler() http.Handler { return a.Sched.Handler() }

// Run 開始執行：排程器、工作佇列、手動放入、檔案監看、yt-dlp 更新。ctx 結束時停止。
func (a *App) Run(ctx context.Context) {
	a.backfillLineLyrics()
	a.pruneListen()
	if a.Backup.Status().Unpushed { // 之前累積了沒 push 上去的備份（例如 push 一直失敗）：啟動時補一次，失敗也馬上看得到
		a.runWrapup("補上還沒 push 的備份")
	}
	go a.Sched.Run(ctx)
	a.Jobs.Start()
	go func() {
		if err := a.Inbox.Watch(ctx, func(ids []string) {
			for _, id := range ids {
				a.invalidate(id)
			}
			a.Events.Publish("library", nil)
		}); err != nil {
			log.Printf("監看 inbox 失敗：%v", err)
		}
	}()
	go a.watchSongs(ctx)
	go a.updater(ctx)
	go a.Update.Run(ctx)
}

// backfillLineLyrics 替還沒有逐句歌詞紀錄（line_lyrics）的對時補上：目前的歌詞和對時當下相同時，
// 每句的指紋就是目前歌詞的。之後改歌詞才能只重對改到的句子。在檔案監看開始之前做。
func (a *App) backfillLineLyrics() {
	n := 0
	for _, id := range a.Store.SongIDs() {
		in, r, err := a.Evaluate(id)
		al := in.Alignment
		if err != nil || al == nil || len(al.LineLyrics) > 0 || al.Lyrics != r.LyricsFP || len(al.Lines) != len(r.LineLyrics) {
			continue
		}
		al.LineLyrics = r.LineLyrics
		if err := writeJSON(a.Store.SongPath(id, song.FileAlignment), al); err != nil {
			log.Printf("補上逐句的歌詞紀錄失敗（%s）：%v", id, err)
			continue
		}
		n++
	}
	if n > 0 {
		log.Printf("補上逐句的歌詞紀錄：%d 首（之後改歌詞只重對改到的句子）", n)
	}
}

// Shutdown 關閉：處理中的工作停下（下次啟動繼續），存檔。
func (a *App) Shutdown() {
	a.Jobs.Shutdown(time.Second)
	a.mu.Lock()
	if a.wrapup != nil {
		a.wrapup.Stop()
	}
	a.mu.Unlock()
}

// processLimit：處理中的批次工作上限 = 2 + 每台可以做重工作的 AI 伺服器 2 件（夠讓每台都有下一件在準備）。
func (a *App) processLimit() int {
	n := 0
	for _, w := range a.Sched.Workers() {
		if w.Online && w.VersionOK && !w.Disabled && contains(w.Channels, wp.ChannelHeavy) {
			n++
		}
	}
	return 2 + 2*n
}

func (a *App) fontFor(language string) (wp.Font, bool) {
	f, ok := a.Fonts.ForLanguage(language, a.Store.Library().Settings.Fonts)
	return f.Proto(), ok
}

// ---- 收尾 ----------------------------------------------------------------------

func (a *App) onIdle(round []jobs.Summary) { a.runWrapup("佇列清空") }

// touched 記下曲庫有變動（改歌名、資料夾、歌詞、時間…）：安靜一段時間後收尾一次（連續操作只跑一次）。
func (a *App) touched() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.wrapup != nil {
		a.wrapup.Stop()
	}
	if !a.backupPending {
		a.backupPending = true
		go a.publishBackup()
	}
	a.wrapup = time.AfterFunc(a.ChangeDelay, func() {
		if a.Jobs.Idle() { // 還有工作在跑：等佇列清空時一起收尾
			a.runWrapup("曲庫有變動")
		}
	})
}

func (a *App) runWrapup(reason string) {
	a.mu.Lock()
	a.backupPending = false
	a.backupRunning++
	a.mu.Unlock()
	a.publishBackup()
	a.Jobs.RunSystem("資料備份（"+reason+"）", func(ctx context.Context, logf func(string)) error {
		defer func() {
			a.mu.Lock()
			a.backupRunning--
			a.mu.Unlock()
			a.publishBackup()
		}()
		a.backupMu.Lock() // 同時有兩次收尾時一個一個來（git 不能同時操作同一個 repo）
		defer a.backupMu.Unlock()
		return a.Backup.Run(ctx, logf)
	})
}

// exportSongs 是匯出用的歌曲清單：檔名依所有歌排（同名編號才穩定），但只有「已確認」而且有伴唱帶的歌會放檔案。
func (a *App) exportSongs() []export.Song {
	original := a.Store.Settings().ExportOriginal
	var out []export.Song
	for _, id := range a.Store.SongIDs() {
		v, err := a.Song(id)
		if err != nil {
			continue
		}
		s := export.Song{ID: id, Title: v.Title, Artist: v.Artist}
		switch {
		case v.Approval.Status != planner.Approved:
		case v.Status.Karaoke != planner.Done:
			s.Hold = true // 確認後還在重燒：等燒好再換
		default:
			s.Video = a.exportVideo(id)
			if original {
				s.Original = a.originalAudio(id)
			}
		}
		out = append(out, s)
	}
	return out
}

// exportVideo 是伴唱帶成品的路徑（沒有時為空）。只有伴唱帶是最新的（燒好了）才匯出。
func (a *App) exportVideo(id string) string {
	sg, ok := a.Store.Song(id)
	if !ok {
		return ""
	}
	if rec := sg.Stages.Render[song.TargetInstrumental]; rec != nil && rec.Video.Name != "" {
		return a.Store.SongPath(id, rec.Video.Name)
	}
	return ""
}

// originalAudio 是原曲音訊（m4a）的路徑：cache/original/<來源 sha256>[_<增益>dB][_t<開始>-<結束>].m4a
// （匯出時才產生；來源、增益或剪的範圍換了就換一個檔）。
func (a *App) originalAudio(id string) string {
	sg, ok := a.Store.Song(id)
	if !ok || sg.Source.File.SHA256 == "" {
		return ""
	}
	name := sg.Source.File.SHA256
	e := originalEdit(sg)
	if e.GainDB != 0 {
		name += "_" + strconv.FormatFloat(e.GainDB, 'f', 1, 64) + "dB"
	}
	if e.Start > 0 || e.End > 0 {
		name += "_t" + strconv.FormatFloat(e.Start, 'f', 2, 64) + "-" + strconv.FormatFloat(e.End, 'f', 2, 64)
	}
	return a.Store.Path(store.CacheDir, "original", name+".m4a")
}

// originalEdit 是匯出原曲音訊時的處理：和伴唱帶燒錄時相同的增益（伴奏的音量一致）與範圍（長度一致）。
// 伴唱帶是調音量之前燒的就不調整；還沒燒過（卡拉 OK 版的舊歌）就照原樣。
func originalEdit(sg *song.Song) media.AudioEdit {
	var e media.AudioEdit
	if rec := sg.Stages.Render[song.TargetInstrumental]; rec != nil {
		if rec.Gain != nil {
			e.GainDB = *rec.Gain
		}
		if rec.Trim != nil {
			e.Start, e.End = rec.Trim.Start, rec.Trim.End
		}
	}
	return e
}

// Export 把已確認的伴唱帶（設定打開時加上原曲音訊）同步到匯出資料夾（使用者按「匯出」時才執行）。
func (a *App) Export(ctx context.Context) (export.Result, error) {
	songs := a.exportSongs()
	var failed []string
	for i, s := range songs {
		if s.Original == "" {
			continue
		}
		if _, err := os.Stat(s.Original); err == nil {
			continue
		}
		sg, _ := a.Store.Song(s.ID)
		err := os.MkdirAll(filepath.Dir(s.Original), 0o755)
		if err == nil {
			err = a.Media.ExportAudio(ctx, a.Store.SongPath(s.ID, sg.Source.File.Name), s.Original, originalEdit(sg))
		}
		if err != nil {
			if ctx.Err() != nil {
				return export.Result{}, ctx.Err()
			}
			log.Printf("原曲音訊做不出來（%s）：%v", s.ID, err)
			failed = append(failed, s.Title)
			songs[i].Original = ""
		}
	}
	res, err := a.Exporter.Sync(a.Store.Library(), songs)
	res.Failed = append(res.Failed, failed...)
	for _, s := range songs {
		if s.Hold { // 已確認之後才變成需要重燒（改名、字型、字幕大小…）：現在排燒錄
			a.renderApproved(s.ID)
			res.Waiting = append(res.Waiting, s.Title)
		}
	}
	a.invalidateAll() // 每首歌的「已匯出」狀態
	return res, err
}

// ---- yt-dlp 更新----------------------------------------------------------

func (a *App) updater(ctx context.Context) {
	for {
		if v, err := a.Down.Version(ctx); err == nil {
			a.setYTDLP(v)
		}
		// 只更新放在 --tools 的執行檔（從系統套件裝的交給系統更新）
		if a.Cfg.Tools != "" && filepath.Dir(a.Down.YTDLP) == filepath.Clean(a.Cfg.Tools) {
			before, after, err := a.Down.Update(ctx)
			switch {
			case err != nil:
				log.Printf("更新 yt-dlp 失敗：%v", err)
			case before != after:
				log.Printf("yt-dlp 已更新：%s → %s", before, after)
				a.setYTDLP(after)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

func (a *App) setYTDLP(v string) {
	a.mu.Lock()
	a.ytdlp = v
	a.mu.Unlock()
}

// ---- 小檔案：字型雜湊快取、停用的 worker ----------------------------------------

func (a *App) loadFontCache() map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(a.Store.Path(store.CacheDir, "fonts.json"))
	if err == nil {
		_ = json.Unmarshal(data, &out)
	}
	return out
}

func (a *App) saveFontCache() {
	// fonts.Scan 會把新算的雜湊加進同一個 map；這裡重新掃描結果寫回（字型很少，檔案很小）
	cache := map[string]string{}
	for _, f := range a.Fonts.List() {
		if p, ok := a.Fonts.Path(f.SHA256); ok {
			if st, err := os.Stat(p); err == nil {
				cache[fontKey(p, st)] = f.SHA256
			}
		}
	}
	if data, err := json.Marshal(cache); err == nil {
		_ = store.WriteFile(a.Store.Path(store.CacheDir, "fonts.json"), data)
	}
}

func fontKey(path string, st os.FileInfo) string {
	return path + "|" + itoa(st.Size()) + "|" + itoa(st.ModTime().UnixNano())
}

func (a *App) loadDisabled() []string {
	var names []string
	data, err := os.ReadFile(a.Store.Path(store.CacheDir, "workers.json"))
	if err == nil {
		_ = json.Unmarshal(data, &names)
	}
	return names
}

// SetWorkerDisabled 停用或啟用一台 AI 伺服器（依名稱，記在 cache/workers.json）。
func (a *App) SetWorkerDisabled(name string, disabled bool) error {
	a.Sched.SetDisabled(name, disabled)
	data, err := json.Marshal(a.Sched.Disabled())
	if err != nil {
		return err
	}
	return store.WriteFile(a.Store.Path(store.CacheDir, "workers.json"), data)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// onJobEvent 轉送工作的事件；工作結束時這首歌的狀態也要更新。
func (a *App) onJobEvent(kind string, data any) {
	a.Events.Publish(kind, data)
	if s, ok := data.(jobs.Summary); ok && kind == "job" && s.Song != "" {
		switch s.Status {
		case jobs.Done, jobs.Failed, jobs.Cancelled, jobs.Queued:
			a.invalidate(s.Song)
		case jobs.Running:
			if s.Stage == "" {
				a.invalidate(s.Song) // 剛開始：曲庫畫面要顯示處理中
			}
		}
	}
}

// migrateReadings 讀音規則 v3 的一次性遷移（見 migrate.PinReadings）：舊歌的讀音照舊、狀態不變，做完記在 library.json。
// 紀錄寫到 NAS 的 log，也放進處理佇列的「資料備份」讓使用者看得到。
func (a *App) migrateReadings(old map[string][]readings.Span) error {
	markDone := func() error {
		return a.Store.EditLibrary(func(l *library.Library) error {
			l.Migrations = append(l.Migrations, migrate.ReadingsV3)
			return nil
		})
	}
	if len(a.Store.SongIDs()) == 0 { // 新的曲庫：沒有舊歌，只記下做過了
		return markDone()
	}
	var lines []string
	logf := func(s string) {
		log.Print(s)
		lines = append(lines, s)
	}
	logf("讀音規則更新（私 → わたし、明日 → あした、何時 → いつ、何 依後面的字唸なに / なん）：舊歌照舊，釘住原本的讀音")
	migrate.PinReadings(migrate.Env{Store: a.Store, Font: a.fontFor, Versions: a.Versions, Old: old,
		Backup: a.Store.Path(store.CacheDir, "migrate-"+migrate.ReadingsV3), Log: logf})
	if err := markDone(); err != nil {
		return err
	}
	a.Jobs.RunSystem("讀音規則更新", func(ctx context.Context, log func(string)) error {
		for _, s := range lines {
			log(s)
		}
		return nil
	})
	return nil
}
