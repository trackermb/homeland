package widgets

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abhixops/homeland/internal/config"
)

func TestJSONFieldsAndAuth(t *testing.T) {
	t.Setenv("TEST_WIDGET_TOKEN", "test-secret")
	one := 1.0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "test-secret" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, `{"sessions":[{"NowPlayingItem":{"Name":"never rendered"}},{"NowPlayingItem":null},{}],"speed":1048576,"secret":"not a metric"}`)
	}))
	defer server.Close()
	w := &config.Widget{URL: server.URL, HeadersEnv: map[string]string{"X-Api-Key": "TEST_WIDGET_TOKEN"}, Fields: []config.WidgetField{
		{Label: "Streams", Path: "sessions", Format: "count", WherePresent: "NowPlayingItem", AmberAt: &one},
		{Label: "Down", Path: "speed", Format: "bytes_per_second"},
		{Label: "Missing", Path: "missing"},
	}}
	v := newSession().fetch(context.Background(), w)
	if v[0].Text != "1" || v[0].Level != "warning" || v[1].Text != "1.0 MiB/s" || v[2].Level != "unavailable" {
		t.Fatalf("values: %+v", v)
	}
}

func TestRedirectAndMissingCredentials(t *testing.T) {
	var hit atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit.Add(1) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer server.Close()
	t.Setenv("WIDGET_AUTH", "secret")
	w := &config.Widget{URL: server.URL, HeadersEnv: map[string]string{"Authorization": "WIDGET_AUTH"}, Fields: []config.WidgetField{{Label: "Count", Format: "count"}}}
	if got := newSession().fetch(context.Background(), w); got[0].Level != "unavailable" || hit.Load() != 0 {
		t.Fatalf("redirect followed: %+v", got)
	}
	w.HeadersEnv["Authorization"] = "WIDGET_NOT_SET"
	if got := newSession().fetch(context.Background(), w); got[0].Level != "unavailable" {
		t.Fatal(got)
	}
}

func TestQBittorrentCookieReuse(t *testing.T) {
	t.Setenv("QBT_TEST_USER", "user")
	t.Setenv("QBT_TEST_PASS", "pass")
	var login atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			login.Add(1)
			if r.Method != "POST" || r.FormValue("username") != "user" || r.FormValue("password") != "pass" {
				w.WriteHeader(403)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "test-session", Path: "/"})
			fmt.Fprint(w, "Ok.")
		case "/api/v2/transfer/info":
			if c, err := r.Cookie("SID"); err != nil || c.Value != "test-session" {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, `{"dl_info_speed":512}`)
		}
	}))
	defer server.Close()
	w := &config.Widget{URL: server.URL + "/api/v2/transfer/info", QBittorrent: &config.QBittorrentAuth{UsernameEnv: "QBT_TEST_USER", PasswordEnv: "QBT_TEST_PASS"}, Fields: []config.WidgetField{{Label: "DL", Path: "dl_info_speed", Format: "bytes_per_second"}}}
	s := newSession()
	for i := 0; i < 2; i++ {
		if got := s.fetch(context.Background(), w); got[0].Text != "512.0 B/s" {
			t.Fatal(got)
		}
	}
	if login.Load() != 1 {
		t.Fatalf("login count %d", login.Load())
	}
}

func TestRefreshRemovesOldSourceAndCopiesValues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"count":3}`) }))
	defer srv.Close()
	source := &config.Widget{URL: srv.URL, Fields: []config.WidgetField{{Label: "Items", Path: "count"}}}
	cfg := &config.Config{Settings: config.Settings{HeaderWidgets: []*config.Widget{source}}}
	c := New()
	c.refresh(context.Background(), cfg)
	v := c.Values(source)
	v[0].Text = "modified"
	if c.Values(source)[0].Text != "3" {
		t.Fatal("cache was modified")
	}
	c.refresh(context.Background(), &config.Config{})
	if c.Values(source)[0].Level != "unavailable" {
		t.Fatal("old source survives reload")
	}
}

func TestQBittorrentNoContentLogin(t *testing.T) {
	t.Setenv("QBT_TEST_USER", "user")
	t.Setenv("QBT_TEST_PASS", "pass")
	var login atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			login.Add(1)
			if r.Method != "POST" || r.FormValue("password") != "pass" {
				w.WriteHeader(403)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "QBT_SESSION", Value: "valid", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
		case "/api/v2/transfer/info":
			if ck, err := r.Cookie("QBT_SESSION"); err != nil || ck.Value != "valid" {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, `{"dl_info_speed": 1048576}`)
		}
	}))
	defer srv.Close()
	w := &config.Widget{URL: srv.URL + "/api/v2/transfer/info", QBittorrent: &config.QBittorrentAuth{UsernameEnv: "QBT_TEST_USER", PasswordEnv: "QBT_TEST_PASS"}, Fields: []config.WidgetField{{Label: "Down", Path: "dl_info_speed", Format: "bytes_per_second"}}}
	s := newSession()
	for i := 0; i < 2; i++ {
		if v := s.fetch(context.Background(), w); v[0].Text != "1.0 MiB/s" {
			t.Fatal(v)
		}
	}
	if login.Load() != 1 {
		t.Fatal(login.Load())
	}
}

func TestLocalMetricsFile(t *testing.T) {
	d := t.TempDir()
	t.Setenv("HOMELAND_METRICS_DIR", d)
	p := filepath.Join(d, "vm-summary.json")
	if err := os.WriteFile(p, []byte(`{"running":1,"offline":0,"hidden":"not rendered"}`), 0600); err != nil {
		t.Fatal(err)
	}
	w := &config.Widget{File: "vm-summary.json", Fields: []config.WidgetField{{Label: "VMs running", Path: "running"}}}
	if v := newSession().fetch(context.Background(), w); v[0].Text != "1" {
		t.Fatal(v)
	}
	if err := os.Chtimes(p, time.Now().Add(-3*time.Minute), time.Now().Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if v := newSession().fetch(context.Background(), w); v[0].Level != "unavailable" {
		t.Fatal("stale data accepted")
	}
	if err := os.Symlink(p, filepath.Join(d, "link.json")); err != nil {
		t.Fatal(err)
	}
	w.File = "link.json"
	if v := newSession().fetch(context.Background(), w); v[0].Level != "unavailable" {
		t.Fatal("symlink accepted")
	}
	w.File = "../vm-summary.json"
	if v := newSession().fetch(context.Background(), w); v[0].Level != "unavailable" {
		t.Fatal("traversal accepted")
	}
}

func TestModernJellyfinAuth(t *testing.T) {
	t.Setenv("JELLYFIN_WIDGET_TEST", "test-key")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != `MediaBrowser Token="test-key"` {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, `[{"NowPlayingItem":{"Name":"not exposed"}},{}]`)
	}))
	defer srv.Close()
	w := &config.Widget{URL: srv.URL, JellyfinTokenEnv: "JELLYFIN_WIDGET_TEST", Fields: []config.WidgetField{{Label: "Streams", Format: "count", WherePresent: "NowPlayingItem"}}}
	if v := newSession().fetch(context.Background(), w); v[0].Text != "1" {
		t.Fatal(v)
	}
}

func TestRatioMetric(t *testing.T) {
	w := &config.Widget{File: "vm-summary.json", Fields: []config.WidgetField{{Label: "Active VMs", Path: "running", Format: "ratio", TotalPath: "total"}}}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ data, want string }{{`{"running":1,"total":1}`, "01/01"}, {`{"running":2,"total":12}`, "02/12"}, {`{"running":0,"total":0}`, "00/00"}, {`{"running":12,"total":105}`, "12/105"}, {`{"running":2,"total":1}`, "—"}, {`{"running":1.5,"total":2}`, "—"}, {`{"running":1}`, "—"}} {
		if v := parseValues(w, []byte(tc.data)); v[0].Text != tc.want {
			t.Fatalf("%s: got %q want %q", tc.data, v[0].Text, tc.want)
		}
	}
	w.Fields[0].TotalPath = ""
	if w.Validate() == nil {
		t.Fatal("ratio accepted without denominator")
	}
}

func TestHomeAssistantUpdates(t *testing.T) {
	t.Setenv("HA_TEST_AUTH", "Bearer test")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/template" || r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("wrong request method, path or headers")
			w.WriteHeader(400)
			return
		}
		var req map[string]string
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req) != 1 || req["template"] != "{{ {'pending': states.update | selectattr('state','eq','on') | list | count} | to_json }}" {
			t.Errorf("wrong template")
			w.WriteHeader(400)
			return
		}
		fmt.Fprint(w, `{"pending":3}`)
	}))
	defer srv.Close()
	one := 1.0
	w := &config.Widget{URL: srv.URL + "/api/template", HomeAssistantUpdates: true, HeadersEnv: map[string]string{"Authorization": "HA_TEST_AUTH"}, Fields: []config.WidgetField{{Label: "Updates", Path: "pending", AmberAt: &one}}}
	if v := newSession().fetch(context.Background(), w); v[0].Text != "3" || v[0].Level != "warning" {
		t.Fatal(v)
	}
	w.URL = srv.URL + "/api/services/update/install"
	if v := newSession().fetch(context.Background(), w); v[0].Level != "unavailable" {
		t.Fatal(v)
	}
}

func TestCombinedContainerTotal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/local":
			fmt.Fprint(w, `{"total":37}`)
		case "/vm":
			fmt.Fprint(w, `{"total":5}`)
		case "/fraction":
			fmt.Fprint(w, `{"total":2.5}`)
		default:
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	source := func(path string) *config.Widget {
		return &config.Widget{URL: srv.URL + path, Fields: []config.WidgetField{{Label: "Containers", Path: "total"}}}
	}
	c := New()
	if c.ContainerTotal(nil) != nil {
		t.Fatal("default not preserved")
	}
	local, vm, failed, fraction := source("/local"), source("/vm"), source("/failed"), source("/fraction")
	cfg := &config.Config{Settings: config.Settings{ContainerCountWidgets: []*config.Widget{local, vm, failed, fraction}}}
	c.refresh(context.Background(), cfg)
	if v := c.ContainerTotal([]*config.Widget{local, vm}); v.Text != "42" || v.Level != "normal" {
		t.Fatal(v)
	}
	for _, bad := range []*config.Widget{failed, fraction, nil} {
		if v := c.ContainerTotal([]*config.Widget{local, bad}); v.Level != "unavailable" {
			t.Fatal("partial count", v)
		}
	}
	if v := c.ContainerTotal([]*config.Widget{local, source("/vm")}); v.Level != "unavailable" {
		t.Fatal("stale source", v)
	}
}

func TestDelugeSessionTransferRates(t *testing.T) {
	t.Setenv("DELUGE_TEST_PASSWORD", "test-pass")
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/json" || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(400)
			return
		}
		var req struct {
			Method string
			Params []json.RawMessage
			ID     int
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(400)
			return
		}
		switch req.Method {
		case "auth.login":
			logins.Add(1)
			if req.ID != 1 || len(req.Params) != 1 || string(req.Params[0]) != `"test-pass"` {
				w.WriteHeader(403)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "_session_id", Value: "session"})
			fmt.Fprint(w, `{"id":1,"result":true,"error":null}`)
		case "core.get_session_status":
			if req.ID != 2 || len(req.Params) != 1 || string(req.Params[0]) != `["payload_download_rate","payload_upload_rate"]` {
				w.WriteHeader(400)
				return
			}
			cookie, err := r.Cookie("_session_id")
			if err != nil || cookie.Value != "session" {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"id":2,"result":{"payload_download_rate":2048,"payload_upload_rate":0},"error":null}`)
		default:
			t.Errorf("unexpected method")
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	w := &config.Widget{URL: srv.URL + "/json", DelugePasswordEnv: "DELUGE_TEST_PASSWORD", Fields: []config.WidgetField{{Label: "Down", Path: "payload_download_rate", Format: "bytes_per_second"}, {Label: "Up", Path: "payload_upload_rate", Format: "bytes_per_second"}}}
	s := newSession()
	for i := 0; i < 2; i++ {
		if v := s.fetch(context.Background(), w); v[0].Text != "2.0 KiB/s" || v[1].Text != "0.0 B/s" {
			t.Fatal(v)
		}
	}
	if logins.Load() != 1 {
		t.Fatal("unexpected login count", logins.Load())
	}
}
func TestMultipleAppWidgetCollection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"totalItems":7}`) }))
	defer srv.Close()
	source := func(label string) *config.Widget {
		return &config.Widget{URL: srv.URL, Fields: []config.WidgetField{{Label: label, Path: "totalItems"}}}
	}
	books, audio := source("Books"), source("Audiobooks")
	cfg := &config.Config{Groups: []config.Group{{Apps: []config.App{{Name: "Library", Widgets: []*config.Widget{books, audio}}}}}}
	c := New()
	c.refresh(context.Background(), cfg)
	for _, w := range []*config.Widget{books, audio} {
		if v := c.Values(w); v[0].Text != "7" {
			t.Fatal(v)
		}
	}
}

func TestProwlarrHealthCounts(t *testing.T) {
	t.Setenv("PROWLARR_TEST_KEY", "test-key")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-Api-Key") != "test-key" {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/api/v1/indexer":
			fmt.Fprint(w, `[{"id":1,"enable":true},{"id":2,"enable":true},{"id":3,"enable":false}]`)
		case "/api/v1/indexerstatus":
			fmt.Fprint(w, `[{"indexerId":2},{"indexerId":2},{"indexerId":3}]`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	one := 1.0
	w := &config.Widget{URL: srv.URL + "/api/v1/indexer", ProwlarrHealth: true, HeadersEnv: map[string]string{"X-Api-Key": "PROWLARR_TEST_KEY"}, Fields: []config.WidgetField{{Label: "Working", Path: "working"}, {Label: "Failed", Path: "failed", RedAt: &one}}}
	v := newSession().fetch(context.Background(), w)
	if v[0].Text != "1" || v[1].Text != "1" || v[1].Level != "critical" {
		t.Fatal(v)
	}
}
func TestHomebridgeUpdatesTokenReuse(t *testing.T) {
	t.Setenv("HB_TEST_USER", "test-user")
	t.Setenv("HB_TEST_PASS", "test-pass")
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			logins.Add(1)
			var req map[string]string
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&req) != nil || req["username"] != "test-user" || req["password"] != "test-pass" {
				w.WriteHeader(403)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"access_token":"test-auth","token_type":"Bearer","expires_in":28800}`)
		case "/api/plugins":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-auth" {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, `[{"updateAvailable":true},{"updateAvailable":false},{"updateAvailable":true}]`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	one := 1.0
	w := &config.Widget{URL: srv.URL + "/api/plugins", Homebridge: &config.HomebridgeAuth{UsernameEnv: "HB_TEST_USER", PasswordEnv: "HB_TEST_PASS"}, Fields: []config.WidgetField{{Label: "Updates", Path: "updates", AmberAt: &one}}}
	s := newSession()
	for i := 0; i < 2; i++ {
		if v := s.fetch(context.Background(), w); v[0].Text != "2" || v[0].Level != "warning" {
			t.Fatal(v)
		}
	}
	if logins.Load() != 1 {
		t.Fatal("token not reused")
	}
}
