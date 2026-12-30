package astver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakeSource struct {
	version string
	vars    map[string]string
	err     error
}

func (f fakeSource) Version(context.Context) (string, error) { return f.version, f.err }
func (f fakeSource) GlobalVar(_ context.Context, name string) (string, error) {
	return f.vars[name], nil
}

const releases = `[
 {"tag_name":"certified-22.8-cert6","prerelease":false},
 {"tag_name":"24.0.0","prerelease":false},
 {"tag_name":"23.6.0","prerelease":false},
 {"tag_name":"22.13.0-rc1","prerelease":true},
 {"tag_name":"22.12.0","prerelease":false},
 {"tag_name":"22.9.0","prerelease":false},
 {"tag_name":"20.22.0","prerelease":false}
]`

func newChecker(t *testing.T, body string, status int) *Checker {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	return NewChecker(ts.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestStatusComparesWithinTheSameLine(t *testing.T) {
	c := newChecker(t, releases, http.StatusOK)
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		running, latest string
		update, newer   bool
	}{
		{"22.12.0", "22.12.0", false, true},
		{"22.11.0", "22.12.0", true, true},
		// Ubuntu のパッケージが名乗る版も読める
		{"20.6.0~dfsg+~cs6.13.40431414-2build5", "20.22.0", true, true},
		{"24.0.0", "24.0.0", false, false},
		// 一覧にない系統は比べられない
		{"21.12.3", "", false, true},
	}
	for _, tc := range cases {
		st := c.Status(context.Background(), fakeSource{version: tc.running, vars: map[string]string{
			"MYVOIP_ASTERISK_SOURCE": "https://example.test/asterisk.tar.gz", "MYVOIP_ASTERISK_SHA256": "abc",
		}})
		if st.Latest != tc.latest || st.UpdateAvailable != tc.update || st.NewerLine != tc.newer || st.Newest != "24.0.0" {
			t.Errorf("%s: %+v", tc.running, st)
		}
		if st.SourceURL != "https://example.test/asterisk.tar.gz" || st.SourceSHA256 != "abc" || st.CheckedAt.IsZero() {
			t.Errorf("%s: source/checked: %+v", tc.running, st)
		}
	}
}

func TestStatusWithoutReleasesOrAsterisk(t *testing.T) {
	c := newChecker(t, "rate limited", http.StatusForbidden)
	if err := c.Refresh(context.Background()); err == nil {
		t.Fatal("refresh succeeded on 403")
	}
	st := c.Status(context.Background(), fakeSource{version: "22.12.0"})
	if st.Running != "22.12.0" || st.Latest != "" || st.UpdateAvailable || !st.CheckedAt.IsZero() || !st.CheckEnabled {
		t.Fatalf("no releases: %+v", st)
	}
	st = c.Status(context.Background(), fakeSource{err: errors.New("down")})
	if st.Running != "" || st.UpdateAvailable {
		t.Fatalf("asterisk down: %+v", st)
	}
	if st := NewChecker("", nil).Status(context.Background(), fakeSource{version: "22.12.0"}); st.CheckEnabled {
		t.Fatalf("disabled: %+v", st)
	}
}

func TestFailedRefreshKeepsThePreviousResult(t *testing.T) {
	status := http.StatusOK
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, releases)
	}))
	defer ts.Close()
	c := NewChecker(ts.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	status = http.StatusBadGateway
	if err := c.Refresh(context.Background()); err == nil {
		t.Fatal("refresh succeeded on 502")
	}
	if st := c.Status(context.Background(), fakeSource{version: "22.9.0"}); !st.UpdateAvailable || st.Latest != "22.12.0" {
		t.Fatalf("previous result lost: %+v", st)
	}
}
