// Package restore 從資料備份（data/）重建曲庫（docs/data.md「資料備份」），例如換了硬碟或曲庫壞掉時：
// 重新下載有連結的歌、放回歌詞與對時、套回歌曲資訊與資料夾。
//
// 對時只在「歌詞、語言、方法都和對時當下相同」時沿用（寫成 alignment.json 的 restored），
// 製作伴唱帶時直接用、不重新對時；去人聲和成品照常重做（啟動伺服器後在 UI 批次「製作伴唱帶」）。
//
// 影片來源：
//   - 已經在曲庫裡的歌：直接用
//   - 用網址下載的歌、手動放入但補了連結的歌：用連結下載（--replace 指定的替代網址優先）
//   - 手動放入、沒有連結的歌：列出原始檔名與大小；把同一個檔案放回 inbox/、伺服器匯入後再執行一次
//   - 換了來源（替代網址）時影片前奏可能不同，不沿用對時；歌詞與歌曲資訊照樣接上
package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zoosewu/kara-creator/nas/internal/backup"
	"github.com/zoosewu/kara-creator/nas/internal/download"
	"github.com/zoosewu/kara-creator/nas/internal/fingerprint"
	"github.com/zoosewu/kara-creator/nas/internal/library"
	"github.com/zoosewu/kara-creator/nas/internal/lyrics"
	"github.com/zoosewu/kara-creator/nas/internal/song"
	"github.com/zoosewu/kara-creator/nas/internal/store"
	"github.com/zoosewu/kara-creator/nas/internal/timing"
	wp "github.com/zoosewu/kara-creator/nas/internal/workerproto"
)

// Options 是還原的選項。
type Options struct {
	Data      string            // data/ 的路徑
	Overwrite bool              // 已經有的歌詞與對時也用備份覆蓋
	Replace   map[string]string // 歌曲 id → 替代影片的網址（原本的連結失效時）
	AlignVer  int               // 目前的 versions.align
	Log       func(string)
}

// Entry 是備份裡的一首歌。
type Entry struct {
	ID      string
	Folder  string
	Order   int
	Info    song.Info
	Display backup.Display
	Source  backup.SourceJSON
	Lyrics  string // data/ 底下的相對路徑
	Timing  string
}

// Report 是還原的結果。
type Report struct {
	Folders      int
	Songs        int
	Downloaded   []string
	Lyrics       int
	Timing       int
	Realign      []string  // 備份的對時不能沿用（方法改了、歌詞對不上、換了來源）
	Failed       []Problem // 下載失敗（連結可能失效）
	MissingLocal []Problem // 手動放入、沒有連結的歌
}

// Problem 是一首沒能還原的歌。
type Problem struct {
	Entry Entry
	URL   string
	Error string
}

// Describe 給人找替代影片用：歌名、演唱者、原始影片標題、長度。
func (p Problem) Describe() string {
	e := p.Entry
	name := e.Display.Title
	if e.Display.Artist != "" {
		name = e.Display.Artist + " - " + name
	}
	length := "長度不明"
	if d := int(e.Source.Duration); d > 0 {
		length = fmt.Sprintf("%d:%02d", d/60, d%60)
	}
	return fmt.Sprintf("[%s] %s｜原始標題：%s｜%s", e.ID, name, e.Source.Title, length)
}

// Run 還原。st 是已經開啟的曲庫；d 用來下載（nil 時不下載，只處理已經在曲庫裡的歌）。
func Run(ctx context.Context, st *store.Store, d *download.Downloader, opt Options) (Report, error) {
	logf := func(format string, a ...any) {
		if opt.Log != nil {
			opt.Log(fmt.Sprintf(format, a...))
		}
	}
	folders, entries, settings, err := Read(opt.Data)
	if err != nil {
		return Report{}, err
	}
	for id := range opt.Replace {
		if !hasEntry(entries, id) {
			return Report{}, fmt.Errorf("備份裡沒有這首歌：%s", id)
		}
	}
	var rep Report

	// 0. 全域設定、1. 資料夾（沿用備份裡的 id，結構與順序都一樣）
	err = st.EditLibrary(func(l *library.Library) error {
		if settings != nil {
			l.Settings.SubtitleScale = settings.SubtitleScale
			for k, v := range settings.Fonts {
				l.Settings.Fonts[k] = v
			}
		}
		for _, f := range folders {
			if _, ok := l.Folders[f.ID]; !ok {
				l.Folders[f.ID] = &library.Folder{ID: f.ID, Name: f.Name, Parent: val(f.Parent), Order: max(f.Order, 1)}
				rep.Folders++
			}
		}
		for _, f := range l.Folders { // 上層不見了的資料夾放到最上層
			if _, ok := l.Folders[f.Parent]; f.Parent != library.Root && !ok {
				f.Parent = library.Root
			}
		}
		return nil
	})
	if err != nil {
		return rep, err
	}
	logf("曲庫：%d 個資料夾、%d 首歌", len(folders), len(entries))

	// 2. 每首歌對應的影片：已經有的直接用，沒有的用連結下載（--replace > 原本的連結 > 補上的連結）
	for _, e := range entries {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		id, substituted := e.ID, false
		replace, replaced := opt.Replace[e.ID]
		if _, ok := st.Song(id); !ok || replaced {
			url := replace
			if url == "" {
				url = first(e.Source.URL, e.Info.Link)
			}
			if url == "" {
				rep.MissingLocal = append(rep.MissingLocal, Problem{Entry: e})
				continue
			}
			if d == nil {
				rep.Failed = append(rep.Failed, Problem{Entry: e, URL: url, Error: "沒有下載工具"})
				continue
			}
			res, err := d.Download(ctx, download.Request{URL: url, Log: opt.Log})
			if err != nil {
				logf("[x] 下載失敗：%s（%v）", url, err)
				rep.Failed = append(rep.Failed, Problem{Entry: e, URL: url, Error: err.Error()})
				continue
			}
			logf("[v] %s：%s", map[bool]string{true: "已下載過", false: "下載完成"}[res.Skipped], res.Title)
			rep.Downloaded = append(rep.Downloaded, res.ID)
			substituted = res.ID != e.ID
			id = res.ID
		}
		if err := apply(st, id, e, substituted, opt, &rep, logf); err != nil {
			return rep, err
		}
		rep.Songs++
	}
	return rep, nil
}

// apply 把備份裡的歌曲資訊、資料夾、歌詞與對時套到曲庫裡的歌（id）上。
func apply(st *store.Store, id string, e Entry, substituted bool, opt Options, rep *Report, logf func(string, ...any)) error {
	err := st.EditSong(id, func(s *song.Song) error {
		info := e.Info
		if info.Targets == nil {
			info.Targets = []string{song.TargetInstrumental}
		}
		if substituted {
			info.Link, info.Approved = "", nil // 新影片本身就有連結；換了影片要重新確認
		}
		s.Info = info
		return nil
	})
	if err != nil {
		return err
	}
	if err := st.EditLibrary(func(l *library.Library) error {
		l.EnsureSong(id, library.Root)
		folder := e.Folder
		if _, ok := l.Folders[folder]; !ok {
			folder = library.Root
		}
		l.Songs[id].Folder, l.Songs[id].Order = folder, max(e.Order, 1)
		return nil
	}); err != nil {
		return err
	}

	var raw []byte
	if e.Lyrics != "" {
		var err error
		if raw, err = os.ReadFile(filepath.Join(opt.Data, e.Lyrics)); err != nil {
			return err
		}
	}
	var t *backup.TimingJSON
	if e.Timing != "" {
		data, err := os.ReadFile(filepath.Join(opt.Data, e.Timing))
		if err != nil {
			return err
		}
		t = &backup.TimingJSON{}
		if err := json.Unmarshal(data, t); err != nil {
			return fmt.Errorf("%s：%w", e.Timing, err)
		}
	}
	res, err := ApplyContent(st, id, raw, t, substituted, opt.Overwrite, opt.AlignVer)
	if err != nil {
		return err
	}
	if res.Lyrics {
		rep.Lyrics++
	}
	if res.Timing {
		rep.Timing++
	}
	switch {
	case res.Realign && substituted:
		logf("  . %s：影片來源換過，製作時會重新對時（不沿用備份的時間）", e.Display.Title)
	case res.Realign:
		logf("  [!] %s：備份的對時方法較舊或歌詞對不上，製作時會重新對時", e.Display.Title)
	}
	if res.Realign {
		rep.Realign = append(rep.Realign, e.ID)
	}
	return nil
}

// Applied 是套用歌詞與對時的結果。
type Applied struct {
	Lyrics  bool // 寫了歌詞
	Timing  bool // 寫了對時
	Realign bool // 對時不能沿用（方法較舊、歌詞對不上、換了來源），製作時會重新對時
}

// ApplyContent 把歌詞（存檔格式的文字，nil = 沒有）與對時套到曲庫裡的歌（id）上：資料備份還原與單首歌匯入共用。
// 對時寫成「從資料備份還原」的 alignment.json：歌詞、語言、方法都相同時直接沿用，不必重新對時。
// overwrite 為 false 時，已經有的歌詞與對時不動；substituted（換了影片來源）時不沿用時間。
func ApplyContent(st *store.Store, id string, raw []byte, t *backup.TimingJSON, substituted, overwrite bool, alignVer int) (Applied, error) {
	var res Applied
	if raw == nil {
		return res, nil
	}
	doc := lyrics.Parse(string(raw))
	path := st.SongPath(id, song.FileLyrics)
	if _, err := os.Stat(path); overwrite || errors.Is(err, os.ErrNotExist) {
		if err := store.WriteFile(path, []byte(lyrics.Serialize(doc))); err != nil {
			return res, err
		}
		res.Lyrics = true
	}
	if t == nil {
		return res, nil
	}
	if substituted {
		res.Realign = true
		return res, nil
	}
	path = st.SongPath(id, song.FileAlignment)
	if _, err := os.Stat(path); !overwrite && err == nil {
		return res, nil
	}
	al, ok := timingFrom(*t, doc)
	res.Realign = !ok || al.Restored.Method != alignVer
	data, err := json.MarshalIndent(al, "", "  ")
	if err != nil {
		return res, err
	}
	if err := store.WriteFile(path, append(data, '\n')); err != nil {
		return res, err
	}
	res.Timing = true
	return res, nil
}

// timingFrom 把備份的對時寫成「從資料備份還原」的 alignment.json。
// ok 為 false 代表歌詞和對時當下不同（製作時會重新對時）。
func timingFrom(t backup.TimingJSON, doc lyrics.Document) (*timing.Alignment, bool) {
	texts := doc.Texts()
	var rubies [][]lyrics.Ruby
	for _, ln := range doc.LyricLines() {
		rubies = append(rubies, ln.Rubies)
	}
	fp := fingerprint.Lyrics(texts, rubies)
	ok := t.LyricsFingerprint == fp
	restored := &timing.Restored{Language: t.Language, Method: t.Method}
	if ok {
		restored.Lyrics = fp // 對不上時留空：planner 不會沿用
	}
	var adj []timing.Adjustment
	if len(t.Adjustments) > 0 {
		_ = json.Unmarshal(t.Adjustments, &adj) // 讀不懂就不留
	}
	lines := t.Lines
	if lines == nil {
		lines = []wp.Line{}
	}
	return &timing.Alignment{Lines: lines, Adjustments: adj, Restored: restored, Run: t.Run, Language: t.Language,
		Method: t.Method, Model: t.Model, Lyrics: restored.Lyrics}, ok
}

// Read 讀備份。
func Read(dir string) ([]backup.FolderJSON, []Entry, *library.Settings, error) {
	raw, err := os.ReadFile(filepath.Join(dir, backup.SongsFile))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("找不到備份：%w（先把資料 repo clone 到 %s）", err, dir)
	}
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, nil, nil, err
	}
	var settings *library.Settings
	if s, err := os.ReadFile(filepath.Join(dir, backup.SettingsFile)); err == nil {
		settings = &library.Settings{SubtitleScale: 1, Fonts: map[string]string{}}
		_ = json.Unmarshal(s, settings)
		if settings.SubtitleScale == 0 {
			settings.SubtitleScale = 1
		}
		if settings.Fonts == nil {
			settings.Fonts = map[string]string{}
		}
	}
	if head.Version != backup.Version {
		return nil, nil, nil, fmt.Errorf("不認得的備份格式版本：%d", head.Version)
	}
	var doc backup.SongsJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, nil, err
	}
	var entries []Entry
	for _, s := range doc.Songs {
		entries = append(entries, Entry{ID: s.ID, Folder: val(s.Folder), Order: s.Order, Info: s.Info, Display: s.Display,
			Source: s.Source, Lyrics: deref(s.Lyrics), Timing: deref(s.Timing)})
	}
	return doc.Folders, entries, settings, nil
}

func hasEntry(entries []Entry, id string) bool {
	for _, e := range entries {
		if e.ID == id {
			return true
		}
	}
	return false
}

func val(p *string) string {
	if p == nil {
		return library.Root
	}
	return *p
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
