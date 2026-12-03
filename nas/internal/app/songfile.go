package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zoosewu/kara-creator/nas/internal/backup"
	"github.com/zoosewu/kara-creator/nas/internal/jobs"
	"github.com/zoosewu/kara-creator/nas/internal/library"
	"github.com/zoosewu/kara-creator/nas/internal/restore"
	"github.com/zoosewu/kara-creator/nas/internal/song"
	"github.com/zoosewu/kara-creator/nas/internal/store"
)

// 單首歌的匯出檔（.kara.json）：把一首歌的資訊、網址、歌詞、時間軸帶到另一台 NAS。
// 匯入時曲庫裡已經有同一支影片就直接套用；沒有就先下載、去人聲，再套用。
// 時間軸和從資料備份還原一樣：歌詞、語言、對時方法都相同就直接沿用，不必重新對時。「已確認」不帶過去。

// ExportSong 回傳一首歌的匯出檔（JSON：格式見 backup.SongFile）。
func (a *App) ExportSong(id string) (json.RawMessage, error) {
	f, err := backup.ExportSong(a.Store, id)
	if errors.Is(err, store.ErrNoSong) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(f)
}

// ImportRequest 是匯入一首歌。
type ImportRequest struct {
	File      json.RawMessage `json:"file" doc:"匯出檔（.kara.json）的內容（格式見 docs/data.md「單首歌的匯出檔」）"`
	Folder    string          `json:"folder,omitempty" doc:"曲庫裡還沒有這首歌時，放進哪個資料夾（空字串 = 最上層）"`
	Overwrite bool            `json:"overwrite,omitempty" doc:"曲庫裡已經有這首歌、而且有歌詞或時間時，用檔案的覆蓋（沒給時回 409）"`
}

// ImportResult 是匯入的結果：已經在曲庫裡的直接套用（id）；還沒有的排下載（job）。
type ImportResult struct {
	ID    string        `json:"id"`
	Title string        `json:"title"`
	Job   *jobs.Summary `json:"job,omitempty" doc:"要先下載時的下載工作；下載完自動去人聲並套用"`
}

// ImportSong 匯入一首歌。
func (a *App) ImportSong(req ImportRequest) (ImportResult, error) {
	var f backup.SongFile
	if err := json.Unmarshal(req.File, &f); err != nil {
		return ImportResult{}, invalid("歌曲檔讀不懂：%s", err.Error())
	}
	if f.Format != backup.SongFormat || f.Version != backup.SongVersion || f.ID == "" {
		return ImportResult{}, invalid("不是 Kara Creator 的歌曲檔（.kara.json），或是較新版本匯出的")
	}
	title := f.Display.Title
	if _, ok := a.Store.Song(f.ID); ok {
		if !req.Overwrite && a.hasContent(f.ID) {
			return ImportResult{}, conflict("曲庫裡已經有「%s」，而且有歌詞或時間", title)
		}
		if err := a.applyImport(f.ID, f, false); err != nil {
			return ImportResult{}, err
		}
		return ImportResult{ID: f.ID, Title: title}, nil
	}

	url := f.Source.URL
	if url == "" {
		url = f.Info.Link
	}
	if url == "" {
		return ImportResult{}, invalid("「%s」是手動放進 inbox 的歌，沒有網址可以下載：先把同一個影片檔放進 inbox，再匯入一次", title)
	}
	if req.Folder != "" {
		if _, ok := a.Store.Library().Folders[req.Folder]; !ok {
			return ImportResult{}, notFound("找不到資料夾")
		}
	}
	// 下載完才套用：檔案先放在 cache/imports/，下載工作記下路徑
	data, err := json.Marshal(f)
	if err != nil {
		return ImportResult{}, err
	}
	path := a.Store.Path(store.CacheDir, "imports", fmt.Sprintf("%d.json", time.Now().UnixNano()))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return ImportResult{}, err
	}
	if err := store.WriteFile(path, data); err != nil {
		return ImportResult{}, err
	}
	steps := []string{jobs.StepDownload, jobs.StepSeparate}
	if f.Lyrics != nil && !f.Info.Prebuilt {
		steps = append(steps, jobs.StepAlign) // 時間軸能沿用的話幾乎不用時間；不能沿用就重新對時
	}
	s, err := a.Jobs.Submit(jobs.Request{Steps: steps, URL: url, Title: title,
		Options: jobs.Options{Folder: req.Folder, Prebuilt: f.Info.Prebuilt, Import: path}})
	if err != nil {
		_ = os.Remove(path)
		return ImportResult{}, err
	}
	return ImportResult{ID: f.ID, Title: title, Job: &s}, nil
}

// finishImport 在匯入的歌下載完之後套用（下載工作呼叫）。下載到的影片 id 和檔案不同（換了影片）時不沿用時間。
func (a *App) finishImport(id, path string, logf func(string)) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("讀不到要匯入的歌曲檔：%w", err)
	}
	var f backup.SongFile
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	if err := a.applyImport(id, f, id != f.ID); err != nil {
		return err
	}
	_ = os.Remove(path)
	logf("  . 已套用匯入的歌曲資訊、歌詞與時間")
	return nil
}

// hasContent 表示曲庫裡的這首歌已經有歌詞或時間（匯入會覆蓋掉）。
func (a *App) hasContent(id string) bool {
	for _, name := range []string{song.FileLyrics, song.FileAlignment} {
		if _, err := os.Stat(a.Store.SongPath(id, name)); err == nil {
			return true
		}
	}
	return false
}

// applyImport 把匯出檔的歌曲資訊、歌詞、時間套到曲庫裡的歌上（這首歌原本的「已確認」紀錄與資料夾不動）。
func (a *App) applyImport(id string, f backup.SongFile, substituted bool) error {
	err := a.Store.EditSong(id, func(s *song.Song) error {
		info := f.Info
		info.Approved, info.History = s.Info.Approved, s.Info.History
		if info.Link == "" || substituted {
			info.Link = s.Info.Link
		}
		if len(info.Targets) == 0 {
			info.Targets = []string{song.TargetInstrumental}
		}
		s.Info = info
		return nil
	})
	if err != nil {
		return err
	}
	var raw []byte
	if f.Lyrics != nil {
		raw = []byte(*f.Lyrics)
	} else if err := os.Remove(a.Store.SongPath(id, song.FileLyrics)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err // 檔案裡沒有歌詞（例如卡拉 OK 版）：曲庫裡的也拿掉，和匯出的那一首一致
	}
	if f.Timing == nil {
		_ = os.Remove(a.Store.SongPath(id, song.FileAlignment))
	}
	if _, err := restore.ApplyContent(a.Store, id, raw, f.Timing, substituted, true, a.Versions.Align); err != nil {
		return err
	}
	_ = a.Store.EditLibrary(func(l *library.Library) error { l.EnsureSong(id, library.Root); return nil })
	a.invalidate(id)
	a.touched()
	return nil
}
