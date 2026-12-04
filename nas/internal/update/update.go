// Package update 檢查有沒有新版本（zoo-release docs/UPDATE.md）：讀 GitHub 最新 Release 的 latest.json，
// 和目前版本比較。Docker 專案不自動更新，只提示；網頁顯示更新指令。
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version 是這個執行檔的版本（不含 v）。建置時用 -ldflags "-X …/update.Version=0.1.0" 寫入；
// 不是從 Release tag 建置的（開發版、main 分支）不是 主.次.修補 格式，不會提示新版本。
var Version = "dev"

// LatestURL 是 GitHub「最新 Release 的檔案」固定網址（不經過 GitHub API、沒有次數限制；不含草稿與預先發行版）。
const LatestURL = "https://github.com/zoosewu/kara-creator/releases/latest/download/latest.json"

const (
	interval   = 24 * time.Hour   // 自動檢查的間隔；距上次成功檢查不到這麼久就沿用結果
	startDelay = time.Minute      // 啟動後多久才第一次檢查
	retryAfter = time.Hour        // 自動檢查失敗後多久再試（不顯示錯誤）
	tick       = 10 * time.Minute // 多久看一次要不要檢查
)

// State 是存在 cache/update.json 的狀態（UPDATE.md 第 6 節）。
type State struct {
	LastCheck *time.Time `json:"last_check,omitempty"`
	Latest    string     `json:"latest,omitempty"`
	Skipped   string     `json:"skipped,omitempty"` // 略過的 主.次（例如 "0.7"）
	AutoCheck *bool      `json:"auto_check,omitempty"`
}

// UpdateStatus 是「關於」頁與新版本橫幅要的資訊。
type UpdateStatus struct {
	Current   string     `json:"current" doc:"目前版本（不含 v）；不是 Release 建置的是 dev 或 main-xxxxxxx"`
	Latest    string     `json:"latest,omitempty" doc:"上次看到的最新版本"`
	LastCheck *time.Time `json:"last_check,omitempty" doc:"上次成功檢查的時間"`
	AutoCheck bool       `json:"auto_check" doc:"自動檢查更新（預設開）"`
	Skipped   string     `json:"skipped,omitempty" doc:"略過的 主.次"`
	Available bool       `json:"available" doc:"有新版本（含只有修補版較新）：「關於」頁顯示"`
	Banner    bool       `json:"banner" doc:"主版或次版較新、沒有略過：主畫面顯示橫幅"`
	Checking  bool       `json:"checking" doc:"正在檢查"`
	Failed    bool       `json:"failed" doc:"上次手動檢查失敗（自動檢查失敗不顯示）"`
}

// Checker 檢查新版本。
type Checker struct {
	URL       string
	Current   string
	StatePath string
	Client    *http.Client
	Now       func() time.Time
	OnChange  func(UpdateStatus) // 狀態改變時呼叫（送 SSE 事件）

	mu       sync.Mutex
	st       State
	checking bool
	failed   bool
	tried    time.Time // 上次自動檢查（不論成敗）
}

// New 讀出之前存的狀態。
func New(statePath string) *Checker {
	c := &Checker{URL: LatestURL, Current: Version, StatePath: statePath,
		Client: &http.Client{Timeout: 20 * time.Second}, Now: time.Now}
	if raw, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(raw, &c.st)
	}
	return c
}

// Status 回傳目前的狀態。
func (c *Checker) Status() UpdateStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusLocked()
}

func (c *Checker) statusLocked() UpdateStatus {
	v := UpdateStatus{Current: c.Current, Latest: c.st.Latest, LastCheck: c.st.LastCheck, AutoCheck: c.auto(),
		Skipped: c.st.Skipped, Checking: c.checking, Failed: c.failed}
	cur, ok1 := Parse(c.Current)
	latest, ok2 := Parse(c.st.Latest)
	if ok1 && ok2 && latest.Newer(cur) {
		v.Available = true
		v.Banner = (latest.Major != cur.Major || latest.Minor != cur.Minor) && latest.MajorMinor() != c.st.Skipped
	}
	return v
}

func (c *Checker) auto() bool { return c.st.AutoCheck == nil || *c.st.AutoCheck }

// UpdatePrefs 是「關於」頁與橫幅能改的設定；nil 表示不改。
type UpdatePrefs struct {
	AutoCheck *bool   `json:"auto_check,omitempty" doc:"自動檢查更新"`
	Skipped   *string `json:"skipped,omitempty" doc:"略過的 主.次（橫幅的「略過此版本」）；空字串＝取消略過"`
}

// SetPrefs 改設定並存檔。
func (c *Checker) SetPrefs(p UpdatePrefs) (UpdateStatus, error) {
	c.mu.Lock()
	if p.AutoCheck != nil {
		v := *p.AutoCheck
		c.st.AutoCheck = &v
	}
	if p.Skipped != nil {
		c.st.Skipped = *p.Skipped
	}
	err := c.saveLocked()
	v := c.statusLocked()
	c.mu.Unlock()
	c.changed(v)
	return v, err
}

// Check 馬上檢查一次（「檢查更新」按鈕，不受 24 小時限制）。失敗時 UpdateStatus.Failed 為 true。
func (c *Checker) Check(ctx context.Context) UpdateStatus {
	c.check(ctx, true)
	return c.Status()
}

func (c *Checker) check(ctx context.Context, manual bool) {
	c.mu.Lock()
	if c.checking {
		c.mu.Unlock()
		return
	}
	c.checking = true
	if manual {
		c.failed = false
	}
	v := c.statusLocked()
	c.mu.Unlock()
	if manual {
		c.changed(v)
	}

	latest, err := c.fetch(ctx)

	c.mu.Lock()
	c.checking = false
	if err == nil {
		now := c.Now().UTC()
		c.st.LastCheck, c.st.Latest, c.failed = &now, latest, false
		_ = c.saveLocked()
	} else if manual {
		c.failed = true
	}
	v = c.statusLocked()
	c.mu.Unlock()
	c.changed(v)
}

func (c *Checker) fetch(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return "", err
	}
	res, err := c.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", res.StatusCode)
	}
	var doc struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&doc); err != nil {
		return "", err
	}
	v := strings.TrimPrefix(doc.Version, "v")
	if _, ok := Parse(v); !ok {
		return "", errors.New("latest.json 的版本格式不對：" + doc.Version)
	}
	return v, nil
}

// Run 是自動檢查：啟動 1 分鐘後、之後每 24 小時（距上次成功檢查不到 24 小時就沿用）。關閉自動檢查時什麼都不做；
// 不是 Release 建置的（開發版、main 分支）比不出新舊，也不自動檢查。
func (c *Checker) Run(ctx context.Context) {
	if _, ok := Parse(c.Current); !ok {
		return
	}
	wait := startDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = tick
		if c.due() {
			c.check(ctx, false)
		}
	}
}

func (c *Checker) due() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	if !c.auto() || now.Sub(c.tried) < retryAfter {
		return false
	}
	if c.st.LastCheck != nil && now.Sub(*c.st.LastCheck) < interval {
		return false
	}
	c.tried = now
	return true
}

func (c *Checker) saveLocked() error {
	raw, err := json.MarshalIndent(c.st, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.StatePath), 0o755); err != nil {
		return err
	}
	tmp := c.StatePath + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.StatePath)
}

func (c *Checker) changed(v UpdateStatus) {
	if c.OnChange != nil {
		c.OnChange(v)
	}
}

// Semver 是 主.次.修補（不含預先發行版）。
type Semver struct{ Major, Minor, Patch int }

// Parse 解析 "0.7.0"（可帶 v）。預先發行版（0.7.0-rc.1）與格式不對的都回傳 false（視為沒有新版）。
func Parse(s string) (Semver, bool) {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return Semver{}, false
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || strings.Trim(p, "0123456789") != "" || (len(p) > 1 && p[0] == '0') {
			return Semver{}, false
		}
		n[i] = v
	}
	return Semver{n[0], n[1], n[2]}, true
}

// Newer 回傳 v 是不是比 o 新。
func (v Semver) Newer(o Semver) bool {
	if v.Major != o.Major {
		return v.Major > o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor > o.Minor
	}
	return v.Patch > o.Patch
}

// MajorMinor 回傳 "主.次"（「略過此版本」記的值）。
func (v Semver) MajorMinor() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }
