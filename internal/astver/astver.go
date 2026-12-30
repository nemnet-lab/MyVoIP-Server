// Package astver は、中継用 Asterisk の使用中の版と入手元を調べ、公開されている最新版と比べる。
//
// 版はイメージのビルド時に asterisk/Dockerfile で固定する。ここでは更新の有無を知らせるだけで、更新はしない。
package astver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// DefaultReleasesURL は Asterisk の公式リポジトリのリリース一覧（GitHub API）。
const DefaultReleasesURL = "https://api.github.com/repos/asterisk/asterisk/releases?per_page=100"

const (
	checkInterval = 6 * time.Hour
	retryInterval = 30 * time.Minute
)

// Version は 22.12.0 のような版。
type Version [3]int

func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]) }

// Less は v が o より古いとき true。
func (v Version) Less(o Version) bool {
	for i := range v {
		if v[i] != o[i] {
			return v[i] < o[i]
		}
	}
	return false
}

var (
	leading = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)
	// 正式版のタグだけ（22.12.0-rc1 や certified-22.8-cert6 は数えない）
	exact = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)
)

func parse(re *regexp.Regexp, s string) (Version, bool) {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return Version{}, false
	}
	var v Version
	for i := range v {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return Version{}, false
		}
		v[i] = n
	}
	return v, true
}

// Parse は Asterisk が名乗る版の先頭を読む（"20.6.0~dfsg+~cs6..." のような付け足しは無視する）。
func Parse(s string) (Version, bool) { return parse(leading, s) }

// Source は使用中の Asterisk に問い合わせる口（ARI）。
type Source interface {
	Version(ctx context.Context) (string, error)
	GlobalVar(ctx context.Context, name string) (string, error)
}

// Status は管理画面に出す内容。
type Status struct {
	// Running は使用中の Asterisk が名乗る版（届かなければ空）
	Running string
	// SourceURL と SourceSHA256 は、イメージのビルド時に記録した入手元（記録のないイメージでは空）
	SourceURL    string
	SourceSHA256 string
	// CheckEnabled は最新版の確認をする設定か
	CheckEnabled bool
	// CheckedAt は最新版を最後に確認できた時刻（まだ確認できていなければゼロ）
	CheckedAt time.Time
	// Latest は使用中と同じ系統（22.x など）の最新版、Newest は系統を問わない最新版
	Latest string
	Newest string
	// UpdateAvailable は同じ系統に新しい版があるとき true
	UpdateAvailable bool
	// NewerLine は、より新しい系統が出ているとき true
	NewerLine bool
}

// Checker は公開されている版を定期的に調べて覚えておく。
type Checker struct {
	url  string
	http *http.Client
	log  *slog.Logger

	mu        sync.Mutex
	releases  []Version
	checkedAt time.Time
}

// NewChecker は url のリリース一覧を見る Checker を作る。url が空なら確認しない。
func NewChecker(url string, log *slog.Logger) *Checker {
	return &Checker{url: url, http: &http.Client{Timeout: 15 * time.Second}, log: log}
}

// Run は ctx が終わるまで、定期的に最新版を調べる。
func (c *Checker) Run(ctx context.Context) {
	if c.url == "" {
		return
	}
	for {
		wait := checkInterval
		if err := c.Refresh(ctx); err != nil {
			c.log.Warn("asterisk release check failed", "error", err)
			wait = retryInterval
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Refresh はリリース一覧を取り直す。失敗したときは前回の結果を残す。
func (c *Checker) Refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "myvoip-server")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("releases: %d", resp.StatusCode)
	}
	var list []struct {
		TagName    string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&list); err != nil {
		return fmt.Errorf("releases: %w", err)
	}
	var found []Version
	for _, r := range list {
		if r.Draft || r.Prerelease {
			continue
		}
		if v, ok := parse(exact, r.TagName); ok {
			found = append(found, v)
		}
	}
	if len(found) == 0 {
		return fmt.Errorf("releases: no stable release in the list")
	}
	c.mu.Lock()
	c.releases, c.checkedAt = found, time.Now()
	c.mu.Unlock()
	return nil
}

// Status は使用中の版と入手元を src に尋ね、覚えている最新版と比べる。
func (c *Checker) Status(ctx context.Context, src Source) Status {
	st := Status{CheckEnabled: c.url != ""}
	if v, err := src.Version(ctx); err == nil {
		st.Running = v
		// 記録のないイメージでは変数がなく、空になる
		st.SourceURL, _ = src.GlobalVar(ctx, "MYVOIP_ASTERISK_SOURCE")
		st.SourceSHA256, _ = src.GlobalVar(ctx, "MYVOIP_ASTERISK_SHA256")
	}
	c.mu.Lock()
	releases, checkedAt := c.releases, c.checkedAt
	c.mu.Unlock()
	if len(releases) == 0 {
		return st
	}
	st.CheckedAt = checkedAt
	newest := releases[0]
	for _, v := range releases {
		if newest.Less(v) {
			newest = v
		}
	}
	st.Newest = newest.String()
	running, ok := Parse(st.Running)
	if !ok {
		return st
	}
	st.NewerLine = running[0] < newest[0]
	latest, have := Version{}, false
	for _, v := range releases {
		if v[0] == running[0] && (!have || latest.Less(v)) {
			latest, have = v, true
		}
	}
	if have {
		st.Latest = latest.String()
		st.UpdateAvailable = running.Less(latest)
	}
	return st
}
