package backup

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zoosewu/kara-creator/nas/internal/library"
	"github.com/zoosewu/kara-creator/nas/internal/song"
	"github.com/zoosewu/kara-creator/nas/internal/store"
	"github.com/zoosewu/kara-creator/nas/internal/timing"
	wp "github.com/zoosewu/kara-creator/nas/internal/workerproto"
)

func TestSnapshotAndPublish(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("沒有 git")
	}
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "library"), true)
	if err != nil {
		t.Fatal(err)
	}
	var folder string
	_ = st.EditLibrary(func(l *library.Library) error {
		f, err := l.AddFolder("", "日文", library.Root, 0)
		folder = f.ID
		return err
	})
	_ = st.AddSong(song.New("abc", song.Source{Kind: song.KindURL, URL: "https://youtu.be/abc", Title: "虛構歌手『自己編的歌』",
		File: song.FileRef{Name: "source.mp4", Size: 9, SHA256: "x"}}), folder)
	_ = st.AddSong(song.New("local-12345678", song.Source{Kind: song.KindLocal, Title: "檔名", OriginalName: "檔名.mp4",
		File: song.FileRef{Name: "source.mp4", Size: 1234}}), library.Root)
	_ = os.WriteFile(st.SongPath("abc", song.FileLyrics), []byte("\xef\xbb\xbf第一句\n"), 0o644)
	al := timing.Alignment{Key: "k", Lyrics: "lfp", Language: "ja", Method: 7, Model: "large-v3",
		Lines: []wp.Line{{Text: "第一句", Start: 1, End: 2, Words: []wp.Word{{Text: "第一句", Start: 1, End: 2}}}}}
	data, _ := json.Marshal(al)
	_ = os.WriteFile(st.SongPath("abc", song.FileAlignment), data, 0o644)

	b := &Backup{Store: st, Dir: filepath.Join(dir, "data")}
	stats, err := b.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Songs != 2 || stats.Lyrics != 1 || stats.Timing != 1 || stats.Changed != 4 {
		t.Fatalf("%+v", stats)
	}
	var doc SongsJSON
	raw, _ := os.ReadFile(filepath.Join(b.Dir, SongsFile))
	_ = json.Unmarshal(raw, &doc)
	if doc.Version != 2 || len(doc.Folders) != 1 || doc.Songs[0].Display.Title != "自己編的歌" || *doc.Songs[0].Folder != folder ||
		doc.Songs[1].Source.Size != 1234 || doc.Songs[1].Source.OriginalName != "檔名.mp4" || doc.Songs[1].Lyrics != nil {
		t.Fatalf("%s", raw)
	}
	if lyr, _ := os.ReadFile(filepath.Join(b.Dir, "lyrics", "abc.txt")); string(lyr) != "第一句\n" {
		t.Fatalf("歌詞備份不要帶 BOM：%q", lyr)
	}
	var tm TimingJSON
	raw, _ = os.ReadFile(filepath.Join(b.Dir, "timing", "abc.json"))
	_ = json.Unmarshal(raw, &tm)
	if tm.LyricsFingerprint != "lfp" || tm.Language != "ja" || tm.Method != 7 || len(tm.Lines) != 1 || string(tm.Adjustments) != "[]" {
		t.Fatalf("%s", raw)
	}
	if stats, _ := b.Snapshot(); stats.Changed != 0 {
		t.Fatalf("沒變動時不重寫：%+v", stats)
	}

	// 不是 git repo：略過 commit
	var logs []string
	logf := func(s string) { logs = append(logs, s) }
	if ok, err := b.Publish(context.Background(), "測試", logf); ok || err != nil || !strings.Contains(logs[0], "不是 git repo") {
		t.Fatal(logs, err)
	}
	// git repo：commit（沒有 remote 不 push）
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "test"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = b.Dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	if ok, err := b.Publish(context.Background(), "測試備份", logf); !ok || err != nil {
		t.Fatal(logs, err)
	}
	if ok, _ := b.Publish(context.Background(), "沒有變動", logf); ok {
		t.Fatal("沒有變動不該 commit")
	}
	// 歌詞刪掉：備份裡也拿掉
	_ = os.Remove(st.SongPath("abc", song.FileLyrics))
	if stats, _ := b.Snapshot(); stats.Lyrics != 0 {
		t.Fatal(stats)
	}
	if _, err := os.Stat(filepath.Join(b.Dir, "lyrics", "abc.txt")); !os.IsNotExist(err) {
		t.Fatal("備份裡的歌詞也要刪掉")
	}
}

func TestStatusAndPushRetry(t *testing.T) {
	// 有遠端：commit 後 push；push 失敗記下錯誤與還沒 push 的 commit，下次沒有新變動也會再 push；狀態存檔，重開後還在
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("沒有 git")
	}
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "library"), true)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.AddSong(song.New("abc", song.Source{Kind: song.KindURL, URL: "https://youtu.be/abc", Title: "虛構歌手 - 自己編的歌"}), library.Root)
	run := func(d string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	remote := filepath.Join(dir, "remote.git")
	data := filepath.Join(dir, "data")
	_ = os.MkdirAll(data, 0o755)
	run(dir, "init", "-q", "--bare", remote)
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "test"},
		{"remote", "add", "origin", filepath.Join(dir, "missing.git")}} {
		run(data, args...)
	}
	statusPath := filepath.Join(dir, "status.json")
	b := &Backup{Store: st, Dir: data, StatusPath: statusPath}
	if s := b.Status(); s.Mode != ModeRemote || s.LastRun != "" {
		t.Fatalf("%+v", s)
	}
	logf := func(string) {}
	if err := b.Run(context.Background(), logf); err != nil {
		t.Fatal(err)
	}
	if s := b.Status(); s.LastRun == "" || s.LastCommit == "" || s.LastPush != "" || !s.Unpushed || !strings.HasPrefix(s.Error, "push 失敗") {
		t.Fatalf("push 失敗：%+v", s)
	}
	// 狀態檔不見了（例如 NAS 更新前累積的）：問 git 也知道有還沒 push 的
	_ = os.Remove(statusPath)
	if s := (&Backup{Store: st, Dir: data, StatusPath: statusPath}).Status(); !s.Unpushed {
		t.Fatalf("要從 git 看出還沒 push：%+v", s)
	}
	run(data, "remote", "set-url", "origin", remote)
	if ok, _ := b.Publish(context.Background(), "沒有變動", logf); ok {
		t.Fatal("沒有變動不該 commit")
	}
	s := b.Status()
	if s.LastPush == "" || s.Unpushed || s.Error != "" {
		t.Fatalf("上次沒 push 上去的要再 push：%+v", s)
	}
	reopened := &Backup{Store: st, Dir: data, StatusPath: statusPath}
	if r := reopened.Status(); r.LastPush != s.LastPush || r.LastCommit != s.LastCommit {
		t.Fatalf("重開後要讀回上次的狀態：%+v", r)
	}
	if s := (&Backup{Store: st, Dir: data, StatusPath: filepath.Join(dir, "none.json")}).Status(); s.Unpushed {
		t.Fatalf("push 上去之後就沒有還沒 push 的：%+v", s)
	}
	if s := (&Backup{Store: st, Dir: filepath.Join(dir, "plain")}).Status(); s.Mode != ModeLocal {
		t.Fatalf("%+v", s)
	}
}

func TestExportSong(t *testing.T) {
	// 單首歌匯出：資訊、來源、歌詞、時間軸；不含「已確認」
	st, err := store.Open(filepath.Join(t.TempDir(), "library"), true)
	if err != nil {
		t.Fatal(err)
	}
	sg := song.New("abc", song.Source{Kind: song.KindURL, URL: "https://youtu.be/abc", Title: "虛構歌手 - 自己編的歌"})
	sg.Info.Note = "備註"
	sg.Info.Approved = &song.Approval{Fingerprint: "fp", At: "2026-01-01T00:00:00Z"}
	sg.Info.History = []song.Approval{*sg.Info.Approved}
	_ = st.AddSong(sg, library.Root)
	if f, err := ExportSong(st, "abc"); err != nil || f.Lyrics != nil || f.Timing != nil || f.Info.Note != "備註" ||
		f.Info.Approved != nil || f.Info.History != nil || f.Source.URL != "https://youtu.be/abc" || f.Format != SongFormat {
		t.Fatalf("%+v %v", f, err)
	}
	_ = os.WriteFile(st.SongPath("abc", song.FileLyrics), []byte("\xef\xbb\xbf第一句\n"), 0o644)
	data, _ := json.Marshal(timing.Alignment{Lyrics: "lfp", Method: 7, Lines: []wp.Line{{Text: "第一句", Start: 1, End: 2}}})
	_ = os.WriteFile(st.SongPath("abc", song.FileAlignment), data, 0o644)
	f, err := ExportSong(st, "abc")
	if err != nil || *f.Lyrics != "第一句\n" || f.Timing == nil || f.Timing.LyricsFingerprint != "lfp" || len(f.Timing.Lines) != 1 {
		t.Fatalf("%+v %v", f, err)
	}
	if _, err := ExportSong(st, "none"); err == nil {
		t.Fatal("沒有這首歌要報錯")
	}
}
