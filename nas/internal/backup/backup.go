// Package backup 是可重做的資料備份（docs/data.md「資料備份」）：
// 把歌單、影片連結、歌詞與對時寫到 data/（另一個私人 git repo），commit 並 push。
//
//	data/songs.json        曲庫資料夾、每首歌的資訊、影片連結與來源資訊
//	data/lyrics/<id>.txt   歌詞（含演唱者標籤與手動讀音）
//	data/timing/<id>.json  對時結果（含手動調整與 AI 重對），還原時直接沿用、不必重新對時
//	data/settings.json     全域設定
//
// 影片、伴奏、伴唱帶都不備份（有版權、也太大），還原時重新下載與製作。
package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zoosewu/kara-creator/nas/internal/library"
	"github.com/zoosewu/kara-creator/nas/internal/planner"
	"github.com/zoosewu/kara-creator/nas/internal/proc"
	"github.com/zoosewu/kara-creator/nas/internal/song"
	"github.com/zoosewu/kara-creator/nas/internal/store"
	wp "github.com/zoosewu/kara-creator/nas/internal/workerproto"
)

// 檔案與資料夾。
const (
	SongsFile    = "songs.json"
	SettingsFile = "settings.json"
	LyricsDir    = "lyrics"
	TimingDir    = "timing"
	Version      = 2
)

// SongsJSON 是 songs.json。
type SongsJSON struct {
	Version int          `json:"version"`
	Folders []FolderJSON `json:"folders"`
	Songs   []SongJSON   `json:"songs"`
}

// FolderJSON 是一個資料夾。
type FolderJSON struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Parent *string `json:"parent"`
	Order  int     `json:"order"`
}

// SongJSON 是一首歌的備份。
type SongJSON struct {
	ID      string     `json:"id"`
	Folder  *string    `json:"folder"`
	Order   int        `json:"order"`
	Info    song.Info  `json:"info"`
	Display Display    `json:"display"` // 實際使用的歌名與演唱者（連結失效時找替代影片用）
	Source  SourceJSON `json:"source"`
	Lyrics  *string    `json:"lyrics"` // lyrics/<id>.txt；沒有歌詞時為 null
	Timing  *string    `json:"timing"` // timing/<id>.json；還沒對時為 null
}

// Display 是實際使用的歌名與演唱者。
type Display struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
}

// SourceJSON 是來源資訊（去掉本機才有意義的欄位；手動放入的記原始檔名與大小，放回同一個檔案就是同一個 id）。
type SourceJSON struct {
	Kind         string   `json:"kind"`
	URL          string   `json:"url,omitempty"`
	Extractor    string   `json:"extractor,omitempty"`
	VideoID      string   `json:"video_id,omitempty"`
	Title        string   `json:"title"`
	Uploader     string   `json:"uploader,omitempty"`
	Channel      string   `json:"channel,omitempty"`
	Track        string   `json:"track,omitempty"`
	Artists      []string `json:"artists,omitempty"`
	Duration     float64  `json:"duration"`
	Mode         string   `json:"mode"`
	OriginalName string   `json:"original_name,omitempty"`
	Size         int64    `json:"size,omitempty"`
}

// TimingJSON 是 timing/<id>.json。
type TimingJSON struct {
	LyricsFingerprint string          `json:"lyrics_fingerprint"` // 對時當下的歌詞；還原時歌詞一樣才沿用
	Language          string          `json:"language"`
	Model             string          `json:"model"`
	Method            int             `json:"method"` // versions.align
	Run               string          `json:"run"`    // 整首對時的編號（還原後「已確認」才能延續）
	Lines             []wp.Line       `json:"lines"`
	Adjustments       json.RawMessage `json:"adjustments"`
}

// Backup 寫資料備份。
type Backup struct {
	Store      *store.Store
	Dir        string // data/
	StatusPath string // 同步狀態存在這裡（NAS 重開後也看得到上次的時間）；空字串 = 不存

	mu     sync.Mutex
	status *Status
}

// 同步方式（Status.Mode）。
const (
	ModeLocal  = "local"  // data/ 不是 git repo：只寫在 NAS 上
	ModeGit    = "git"    // git repo，沒有遠端：只 commit
	ModeRemote = "remote" // 有遠端：commit 並 push
)

// Status 是資料備份的同步狀態。
type Status struct {
	Mode       string `json:"mode" enum:"local,git,remote" doc:"local = data/ 不是 git repo；git = 沒有遠端，只 commit；remote = commit 並 push"`
	LastRun    string `json:"last_run,omitempty" doc:"最後一次寫出備份的時間"`
	LastCommit string `json:"last_commit,omitempty" doc:"最後一次 commit 的時間"`
	LastPush   string `json:"last_push,omitempty" doc:"最後一次成功 push 的時間"`
	Unpushed   bool   `json:"unpushed,omitempty" doc:"有 commit 還沒 push 上去（push 失敗過、或 NAS 啟動時發現有之前累積的）"`
	Error      string `json:"error,omitempty" doc:"最後一次失敗的原因（commit 或 push）；成功後清掉"`
}

// Status 回傳目前的同步狀態。
func (b *Backup) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return *b.loadLocked()
}

func (b *Backup) loadLocked() *Status {
	if b.status == nil {
		b.status = &Status{}
		if b.StatusPath != "" {
			if data, err := os.ReadFile(b.StatusPath); err == nil {
				_ = json.Unmarshal(data, b.status)
			}
		}
		ctx := context.Background()
		b.status.Mode = b.mode(ctx)
		b.status.Unpushed = b.status.Mode == ModeRemote && b.unpushed(ctx)
	}
	return b.status
}

func (b *Backup) update(f func(s *Status)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.loadLocked()
	f(s)
	if b.StatusPath != "" {
		_ = store.WriteFile(b.StatusPath, dumps(*s))
	}
}

func (b *Backup) mode(ctx context.Context) string {
	if _, err := os.Stat(filepath.Join(b.Dir, ".git")); err != nil {
		return ModeLocal
	}
	if remotes, _ := b.git(ctx, time.Minute, "remote"); strings.TrimSpace(remotes) != "" {
		return ModeRemote
	}
	return ModeGit
}

// Stats 是一次備份的統計。
type Stats struct {
	Songs, Lyrics, Timing, Changed int
}

// Snapshot 把目前的歌單、歌詞與對時寫到 data/（內容沒變的檔案不重寫）。
func (b *Backup) Snapshot() (Stats, error) {
	var st Stats
	for _, d := range []string{LyricsDir, TimingDir} {
		if err := os.MkdirAll(filepath.Join(b.Dir, d), 0o755); err != nil {
			return st, err
		}
	}
	lib := b.Store.Library()
	doc := SongsJSON{Version: Version, Folders: []FolderJSON{}, Songs: []SongJSON{}}
	wanted := map[string]bool{}
	for _, id := range b.Store.SongIDs() {
		sg, ok := b.Store.Song(id)
		if !ok {
			continue
		}
		entry, raw, t, err := collect(b.Store, id, sg)
		if err != nil {
			return st, err
		}
		if place := lib.Songs[id]; place != nil {
			entry.Folder, entry.Order = ptr(place.Folder), place.Order
		}
		if raw != nil {
			rel := LyricsDir + "/" + id + ".txt"
			st.Changed += write(filepath.Join(b.Dir, rel), raw)
			entry.Lyrics, wanted[rel] = &rel, true
			st.Lyrics++
		}
		if t != nil {
			rel := TimingDir + "/" + id + ".json"
			st.Changed += write(filepath.Join(b.Dir, rel), dumps(*t))
			entry.Timing, wanted[rel] = &rel, true
			st.Timing++
		}
		doc.Songs = append(doc.Songs, entry)
	}
	for _, f := range lib.Folders {
		doc.Folders = append(doc.Folders, FolderJSON{ID: f.ID, Name: f.Name, Parent: ptr(f.Parent), Order: f.Order})
	}
	sort.Slice(doc.Folders, func(a, c int) bool { return doc.Folders[a].ID < doc.Folders[c].ID })
	st.Songs = len(doc.Songs)
	st.Changed += write(filepath.Join(b.Dir, SongsFile), dumps(doc))
	st.Changed += write(filepath.Join(b.Dir, SettingsFile), dumps(lib.Settings))

	// 歌被刪掉、歌詞或對時不見了：備份裡也拿掉（只動 lyrics/ 與 timing/ 裡我們管理的檔案）
	for _, d := range []string{LyricsDir, TimingDir} {
		entries, err := os.ReadDir(filepath.Join(b.Dir, d))
		if err != nil {
			return st, err
		}
		for _, e := range entries {
			if rel := d + "/" + e.Name(); !e.IsDir() && !wanted[rel] {
				if os.Remove(filepath.Join(b.Dir, rel)) == nil {
					st.Changed++
				}
			}
		}
	}
	return st, nil
}

// collect 讀一首歌要備份的內容：歌曲資訊與來源（不含資料夾與檔案路徑）、歌詞原文（沒有時為 nil）、對時（還沒對時為 nil）。
func collect(st *store.Store, id string, sg *song.Song) (SongJSON, []byte, *TimingJSON, error) {
	entry := SongJSON{ID: id, Info: sg.Info, Source: sourceOf(sg.Source)}
	if entry.Info.Approved != nil {
		entry.Info.Approved = &song.Approval{Fingerprint: entry.Info.Approved.Fingerprint, At: entry.Info.Approved.At}
	}
	lyr, err := planner.ReadLyrics(st, id)
	if err != nil {
		return entry, nil, nil, err
	}
	var meta map[string]string
	var raw []byte
	if lyr != nil {
		meta = lyr.Meta
		if raw, err = os.ReadFile(st.SongPath(id, song.FileLyrics)); err != nil {
			return entry, nil, nil, err
		}
		raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	}
	entry.Display.Title, entry.Display.Artist, _ = planner.Display(sg, meta)
	al, err := planner.ReadAlignment(st, id)
	if err != nil || al == nil || len(al.Lines) == 0 {
		return entry, raw, nil, err
	}
	adj, _ := json.Marshal(al.Adjustments)
	if al.Adjustments == nil {
		adj = []byte("[]")
	}
	return entry, raw, &TimingJSON{LyricsFingerprint: al.Lyrics, Language: al.Language, Model: al.Model, Method: al.Method,
		Run: al.Run, Lines: al.Lines, Adjustments: adj}, nil
}

// SongFormat 是單首歌匯出檔（.kara.json）的格式名稱與版本。
const (
	SongFormat  = "kara-song"
	SongVersion = 1
)

// SongFile 是單首歌的匯出檔：歌曲資訊、來源（網址）、歌詞、時間軸；不含影片，也不含「已確認」（到新的地方看過再確認）。
type SongFile struct {
	Format  string      `json:"format" enum:"kara-song"`
	Version int         `json:"version"`
	ID      string      `json:"id" doc:"歌曲 id（同一支影片在哪裡都一樣）"`
	Info    song.Info   `json:"info"`
	Display Display     `json:"display"`
	Source  SourceJSON  `json:"source"`
	Lyrics  *string     `json:"lyrics" doc:"歌詞（存檔格式）；沒有時為 null"`
	Timing  *TimingJSON `json:"timing" doc:"時間軸；還沒對時為 null"`
}

// ExportSong 產生單首歌的匯出檔。
func ExportSong(st *store.Store, id string) (SongFile, error) {
	sg, ok := st.Song(id)
	if !ok {
		return SongFile{}, store.ErrNoSong
	}
	entry, raw, t, err := collect(st, id, sg)
	if err != nil {
		return SongFile{}, err
	}
	f := SongFile{Format: SongFormat, Version: SongVersion, ID: id, Info: entry.Info, Display: entry.Display,
		Source: entry.Source, Timing: t}
	f.Info.Approved, f.Info.History = nil, nil
	if raw != nil {
		text := string(raw)
		f.Lyrics = &text
	}
	return f, nil
}

func sourceOf(s song.Source) SourceJSON {
	out := SourceJSON{Kind: s.Kind, URL: s.URL, Extractor: s.Extractor, VideoID: s.VideoID, Title: s.Title,
		Uploader: s.Uploader, Channel: s.Channel, Track: s.Track, Artists: s.Artists, Duration: s.Duration, Mode: s.Mode}
	if s.Kind == song.KindLocal {
		out.OriginalName, out.Size = s.OriginalName, s.File.Size
	}
	return out
}

func ptr(s string) *string {
	if s == library.Root {
		return nil
	}
	return &s
}

func dumps(v any) []byte {
	data, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		panic(err)
	}
	return append(data, '\n')
}

// write 內容不同才寫入，回傳 1 / 0（有沒有變動）。
func write(path string, data []byte) int {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return 0
	}
	if err := store.WriteFile(path, data); err != nil {
		return 0
	}
	return 1
}

// Publish 在 data/ 是 git repo 時 commit 並 push；失敗只記錄（同步狀態的 Error），不影響其他處理。回傳是否有新的 commit。
// 上次 push 失敗留下的 commit，這次沒有新變動也會再 push 一次。
func (b *Backup) Publish(ctx context.Context, message string, log func(string)) (bool, error) {
	mode := b.mode(ctx)
	b.update(func(s *Status) { s.Mode = mode })
	if mode == ModeLocal {
		log("  . data/ 不是 git repo，略過 commit")
		return false, nil
	}
	if _, err := b.git(ctx, time.Minute, "add", "-A"); err != nil {
		return false, err
	}
	status, err := b.git(ctx, time.Minute, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	committed := false
	if strings.TrimSpace(status) != "" {
		if _, err := b.git(ctx, time.Minute, "commit", "-q", "-m", message); err != nil {
			log("  [!] 資料備份 commit 失敗：" + err.Error())
			b.update(func(s *Status) { s.Error = "commit 失敗：" + err.Error() })
			return false, nil
		}
		log("  . 資料備份已 commit：" + message)
		committed = true
		now := time.Now().Format(time.RFC3339)
		b.update(func(s *Status) {
			s.LastCommit = now
			s.Unpushed = mode == ModeRemote
			if mode == ModeGit {
				s.Error = ""
			}
		})
	}
	if mode == ModeRemote && (committed || b.unpushed(ctx)) {
		if _, err := b.git(ctx, 3*time.Minute, "push", "-q", "-u", "origin", "HEAD"); err != nil {
			log("  [!] 資料備份 push 失敗（下次會再試）：" + err.Error())
			b.update(func(s *Status) { s.Unpushed, s.Error = true, "push 失敗："+err.Error() })
		} else {
			log("  . 資料備份已 push")
			now := time.Now().Format(time.RFC3339)
			b.update(func(s *Status) { s.LastPush, s.Unpushed, s.Error = now, false, "" })
		}
	}
	return committed, nil
}

// unpushed 問 git 有沒有還沒 push 上去的 commit（不只看自己記的狀態：NAS 更新前累積的、或狀態檔不見了也算得到）。
// 還沒有追蹤的遠端分支（從來沒 push 成功過）時，有 commit 就算。
func (b *Backup) unpushed(ctx context.Context) bool {
	if _, err := b.git(ctx, time.Minute, "rev-parse", "-q", "--verify", "HEAD"); err != nil {
		return false // 還沒有任何 commit
	}
	out, err := b.git(ctx, time.Minute, "rev-list", "--count", "@{upstream}..HEAD")
	return err != nil || strings.TrimSpace(out) != "0"
}

func (b *Backup) git(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := proc.Command(ctx, "git", args...)
	cmd.Dir = b.Dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Run 是收尾時的完整備份：寫出、commit、push。
func (b *Backup) Run(ctx context.Context, log func(string)) error {
	st, err := b.Snapshot()
	if err != nil {
		return err
	}
	changed := "沒有變動"
	if st.Changed > 0 {
		changed = "有變動"
	}
	log(fmt.Sprintf("  . 資料備份：%d 首、歌詞 %d、對時 %d（%s）", st.Songs, st.Lyrics, st.Timing, changed))
	now := time.Now().Format(time.RFC3339)
	b.update(func(s *Status) { s.LastRun = now })
	_, err = b.Publish(ctx, "自動備份 "+time.Now().Format("2006-01-02 15:04"), log)
	return err
}
