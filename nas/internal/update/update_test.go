package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	for s, ok := range map[string]bool{"0.7.0": true, "v1.2.3": true, "0.7.0-rc.1": false, "0.7": false,
		"dev": false, "main-abc1234": false, "01.2.3": false, "+1.2.3": false, "": false} {
		if _, got := Parse(s); got != ok {
			t.Errorf("Parse(%q) = %v，要 %v", s, got, ok)
		}
	}
}

func server(t *testing.T, body *string, status *int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(*status)
		_, _ = w.Write([]byte(*body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCheck(t *testing.T) {
	body, status := `{"version":"0.7.0","platforms":{},"extra":1}`, 200
	srv := server(t, &body, &status)
	path := filepath.Join(t.TempDir(), "update.json")
	c := New(path)
	c.URL, c.Current = srv.URL, "0.6.4"
	var events []UpdateStatus
	c.OnChange = func(v UpdateStatus) { events = append(events, v) }

	v := c.Check(context.Background())
	if !v.Available || !v.Banner || v.Latest != "0.7.0" || v.LastCheck == nil || v.Failed || !v.AutoCheck {
		t.Fatalf("次版較新：要有橫幅 %+v", v)
	}
	if len(events) != 2 || !events[0].Checking || events[1].Checking {
		t.Fatalf("手動檢查要先送「檢查中」再送結果：%+v", events)
	}

	// 略過 0.7：0.7.x 不再出現橫幅，「關於」頁照樣顯示有新版
	skip := "0.7"
	if v, _ = c.SetPrefs(UpdatePrefs{Skipped: &skip}); v.Banner || !v.Available {
		t.Fatalf("略過後：%+v", v)
	}
	// 重新開啟也記得（狀態存在檔案）
	c2 := New(path)
	c2.URL, c2.Current = srv.URL, "0.6.4"
	if v := c2.Status(); v.Latest != "0.7.0" || v.Skipped != "0.7" || v.Banner {
		t.Fatalf("重新讀取：%+v", v)
	}
	body = `{"version":"0.8.0"}`
	if v := c2.Check(context.Background()); !v.Banner {
		t.Fatalf("0.8.0 要照常提示：%+v", v)
	}

	// 只有修補版較新：不出現橫幅
	c2.Current = "0.8.0"
	body = `{"version":"0.8.1"}`
	if v := c2.Check(context.Background()); v.Banner || !v.Available {
		t.Fatalf("修補版：%+v", v)
	}
	// 預先發行版、格式錯誤、HTTP 錯誤：手動檢查顯示失敗，保留上次的結果
	for _, b := range []string{`{"version":"0.9.0-rc.1"}`, `not json`} {
		body = b
		if v := c2.Check(context.Background()); !v.Failed || v.Latest != "0.8.1" {
			t.Fatalf("%s：%+v", b, v)
		}
	}
	status = 404
	if v := c2.Check(context.Background()); !v.Failed {
		t.Fatalf("404：%+v", v)
	}
	// 開發版不提示
	c2.Current = "dev"
	if v := c2.Status(); v.Available || v.Banner {
		t.Fatalf("開發版：%+v", v)
	}
}

func TestDue(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	c := New(filepath.Join(t.TempDir(), "update.json"))
	c.Now = func() time.Time { return now }
	if !c.due() {
		t.Fatal("沒檢查過：要檢查")
	}
	if c.due() {
		t.Fatal("剛試過（失敗）：一小時內不再試")
	}
	now = now.Add(2 * time.Hour)
	last := now.Add(-23 * time.Hour)
	c.st.LastCheck = &last
	if c.due() {
		t.Fatal("距上次成功不到 24 小時：沿用")
	}
	now = now.Add(2 * time.Hour)
	if !c.due() {
		t.Fatal("超過 24 小時：要檢查")
	}
	off := false
	now = now.Add(48 * time.Hour)
	_, _ = c.SetPrefs(UpdatePrefs{AutoCheck: &off})
	if c.due() {
		t.Fatal("關閉自動檢查：不檢查")
	}
}
