package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nemnet-lab/MyVoIP-Server/internal/store"
)

// 開発環境の目印は本番以外だけに出し、どちらのアイコンも配信できる
func TestEnvironmentMark(t *testing.T) {
	for _, tc := range []struct{ name, icon string }{{"", "/static/icon.svg"}, {"開発環境", "/static/icon-dev.svg"}} {
		srv, err := New(store.NewMemory(), nil, Config{Environment: tc.name}, nil, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		get := func(path string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			return w
		}
		body := get("/login").Body.String()
		marked := strings.Contains(body, `class="env-bar"`) && strings.Contains(body, "<title>【開発環境】")
		if marked != (tc.name != "") || strings.Contains(body, "【") != marked || !strings.Contains(body, tc.icon) {
			t.Fatalf("%q:\n%s", tc.name, body)
		}
		if w := get(tc.icon); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/svg+xml") {
			t.Fatalf("%s: %d %s", tc.icon, w.Code, w.Header().Get("Content-Type"))
		}
	}
}
