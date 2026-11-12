package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zoosewu/kara-creator/nas/internal/library"
	"github.com/zoosewu/kara-creator/nas/internal/song"
	"github.com/zoosewu/kara-creator/nas/internal/store"
)

func TestPruneListen(t *testing.T) {
	// 只留還有歌在用的（來源、人聲）；來源換了、重新去人聲留下的舊檔刪掉
	st, err := store.Open(filepath.Join(t.TempDir(), "library"), true)
	if err != nil {
		t.Fatal(err)
	}
	sg := song.New("abc", song.Source{Kind: song.KindLocal, Title: "虛構歌手 - 自己編的歌",
		File: song.FileRef{Name: "source.mp4", SHA256: "src"}})
	sg.Stages.Separate = &song.SeparateStage{Vocals: song.FileRef{Name: "vocals.flac", SHA256: "voc"}}
	if err := st.AddSong(sg, library.Root); err != nil {
		t.Fatal(err)
	}
	a := &App{Store: st}
	dir := st.Path(store.CacheDir, "listen")
	_ = os.MkdirAll(dir, 0o755)
	for _, name := range []string{"src.m4a", "voc.m4a", "old.m4a"} {
		_ = os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644)
	}
	a.pruneListen()
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(left) != 2 || filepath.Base(left[0]) != "src.m4a" || filepath.Base(left[1]) != "voc.m4a" {
		t.Fatalf("%v", left)
	}
}
