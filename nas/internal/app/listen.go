package app

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zoosewu/kara-creator/nas/internal/song"
	"github.com/zoosewu/kara-creator/nas/internal/store"
)

// 播放畫面另外播放的聲音（燒錄畫面配原聲 / 人聲）只要音軌：整支原影片或無損的人聲太大，
// 和畫面一起下載時頻寬不夠就會卡。第一次播放時才產生，存在 cache/listen/<內容 sha256>.m4a，
// 隨時可以刪掉重建（不進資料備份）；NAS 啟動時清掉沒有歌在用的。

// ListenKinds 是有只聲音版本的媒體。
var ListenKinds = map[string]bool{"source": true, "vocals": true}

var listenLocks sync.Map // 路徑 → *sync.Mutex：同一份同時被要求時只產生一次

// listenSource 回傳某首歌某種媒體的檔案與內容雜湊；沒有時 ok 為 false。
func (a *App) listenSource(id, kind string) (path, sha string, ok bool) {
	sg, found := a.Store.Song(id)
	if !found {
		return "", "", false
	}
	var ref song.FileRef
	switch kind {
	case "source":
		ref = sg.Source.File
	case "vocals":
		if sg.Stages.Separate == nil {
			return "", "", false
		}
		ref = sg.Stages.Separate.Vocals
	}
	if ref.Name == "" || ref.SHA256 == "" {
		return "", "", false
	}
	return a.Store.SongPath(id, ref.Name), ref.SHA256, true
}

func (a *App) listenPath(sha string) string {
	return a.Store.Path(store.CacheDir, "listen", sha+".m4a")
}

// ListenAudio 回傳只有聲音的檔案路徑，沒有就先產生。
func (a *App) ListenAudio(ctx context.Context, id, kind string) (string, error) {
	src, sha, ok := a.listenSource(id, kind)
	if !ok || !ListenKinds[kind] {
		return "", os.ErrNotExist
	}
	dst := a.listenPath(sha)
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}
	l, _ := listenLocks.LoadOrStore(dst, &sync.Mutex{})
	mu := l.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if _, err := os.Stat(dst); err == nil {
		return dst, nil // 排隊時別人已經做好
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if err := a.Media.ListenAudio(ctx, src, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// pruneListen 刪掉沒有歌在用的只聲音檔（來源換了、重新去人聲之後留下的舊檔）。
func (a *App) pruneListen() {
	used := map[string]bool{}
	for _, id := range a.Store.SongIDs() {
		for kind := range ListenKinds {
			if _, sha, ok := a.listenSource(id, kind); ok {
				used[sha] = true
			}
		}
	}
	entries, err := os.ReadDir(a.Store.Path(store.CacheDir, "listen"))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("讀取 cache/listen 失敗：%v", err)
		}
		return
	}
	for _, e := range entries {
		if sha := strings.TrimSuffix(e.Name(), ".m4a"); !used[sha] {
			_ = os.Remove(a.Store.Path(store.CacheDir, "listen", e.Name()))
		}
	}
}
