// Package widgets collects configured JSON metrics without exposing endpoint
// URLs, authentication or upstream response bodies to the browser.
package widgets

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abhixops/homeland/internal/config"
)

type Value struct {
	Label, Text, Level string
	HealthOnly         bool
}

type Collector struct {
	mu       sync.RWMutex
	values   map[*config.Widget][]Value
	sessions map[*config.Widget]*session
}

func New() *Collector {
	return &Collector{values: make(map[*config.Widget][]Value), sessions: make(map[*config.Widget]*session)}
}

// ContainerTotal sums an explicitly configured set of Docker host counters.
// A missing or invalid source makes the entire total unavailable; never
// present a partial total as if it represented every host.
func (c *Collector) ContainerTotal(sources []*config.Widget) *Value {
	if len(sources) == 0 {
		return nil
	}
	unavailable := &Value{Label: "Containers", Text: "—", Level: "unavailable"}
	var total uint64
	for _, source := range sources {
		values := c.Values(source)
		if len(values) != 1 || values[0].Level == "unavailable" {
			return unavailable
		}
		n, err := strconv.ParseUint(values[0].Text, 10, 64)
		if err != nil || ^uint64(0)-total < n {
			return unavailable
		}
		total += n
	}
	return &Value{Label: "Containers", Text: strconv.FormatUint(total, 10), Level: "normal"}
}

// Values returns a copy or an explicit unavailable placeholder; stale config
// pointers never inherit data from a different endpoint or credentials.
func (c *Collector) Values(w *config.Widget) []Value {
	if c != nil {
		c.mu.RLock()
		v, ok := c.values[w]
		c.mu.RUnlock()
		if ok {
			return append([]Value(nil), v...)
		}
	}
	return unavailable(w)
}

func unavailable(w *config.Widget) []Value {
	if w == nil {
		return nil
	}
	v := make([]Value, 0, len(w.Fields))
	for _, f := range w.Fields {
		v = append(v, Value{Label: f.Label, Text: "—", Level: "unavailable", HealthOnly: f.HealthOnly})
	}
	return v
}

// Run refreshes at most every 30 seconds independently of browser requests.
// Four concurrent requests at most, five seconds per source.
func (c *Collector) Run(ctx context.Context, current func() *config.Config) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		c.refresh(ctx, current())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Collector) refresh(ctx context.Context, cfg *config.Config) {
	all := append([]*config.Widget(nil), cfg.Settings.HeaderWidgets...)
	all = append(all, cfg.Settings.ContainerCountWidgets...)
	for _, g := range cfg.Groups {
		for _, a := range g.Apps {
			all = append(all, a.MetricWidgets()...)
		}
	}
	next := make(map[*config.Widget][]Value)
	nextSessions := make(map[*config.Widget]*session)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, w := range all {
		if ctx.Err() != nil {
			break
		}
		if _, seen := nextSessions[w]; seen {
			continue
		}
		sess := c.sessions[w]
		if sess == nil {
			sess = newSession()
		}
		nextSessions[w] = sess
		sem <- struct{}{}
		wg.Add(1)
		go func(w *config.Widget, sess *session) {
			defer wg.Done()
			defer func() { <-sem }()
			v := sess.fetch(ctx, w)
			mu.Lock()
			next[w] = v
			mu.Unlock()
		}(w, sess)
	}
	wg.Wait()
	c.mu.Lock()
	c.values = next
	c.sessions = nextSessions
	c.mu.Unlock()
}

// Each configured source owns its HTTP client and cookie jar. Failed
// qBittorrent logins back off, instead of attempting a login every poll.
type session struct {
	client              *http.Client
	loginRetry          time.Time
	delugeAuthenticated bool
	homebridgeToken     string
	homebridgeExpires   time.Time
}

func newSession() *session {
	jar, _ := cookiejar.New(nil)
	return &session{client: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

const maxBody = 2 << 20

// A local collector may write a numeric JSON summary to a dedicated read-only
// directory. Do not follow symlinks or accept arbitrary paths from a widget.
func fileValues(w *config.Widget) []Value {
	if w.Validate() != nil {
		return unavailable(w)
	}
	dir := os.Getenv("HOMELAND_METRICS_DIR")
	if dir == "" {
		dir = "configs/metrics"
	}
	path := filepath.Join(dir, w.File)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBody || time.Since(info.ModTime()) > 2*time.Minute {
		return unavailable(w)
	}
	f, err := os.Open(path)
	if err != nil {
		return unavailable(w)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBody+1))
	if err != nil || len(b) > maxBody {
		return unavailable(w)
	}
	return parseValues(w, b)
}

func (s *session) fetch(ctx context.Context, w *config.Widget) []Value {
	if w == nil {
		return nil
	}
	if w.File != "" {
		return fileValues(w)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request := func(method, endpoint string, body io.Reader) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
		if err != nil {
			return nil, err
		}
		for h, e := range w.HeadersEnv {
			v, ok := os.LookupEnv(e)
			if !ok || v == "" {
				return nil, fmt.Errorf("widget credential missing")
			}
			req.Header.Set(h, v)
		}
		if w.JellyfinTokenEnv != "" {
			token, ok := os.LookupEnv(w.JellyfinTokenEnv)
			if !ok || token == "" || strings.ContainsAny(token, "\"\\\r\n") {
				return nil, fmt.Errorf("widget Jellyfin token missing or invalid")
			}
			req.Header.Set("Authorization", `MediaBrowser Token="`+token+`"`)
		}
		if w.Kopia != nil {
			user, ok := os.LookupEnv(w.Kopia.UsernameEnv)
			password, ok2 := os.LookupEnv(w.Kopia.PasswordEnv)
			if !ok || !ok2 || user == "" || password == "" {
				return nil, fmt.Errorf("Kopia credential missing")
			}
			req.SetBasicAuth(user, password)
		}
		if w.Homebridge != nil && method == http.MethodGet && s.homebridgeToken != "" {
			req.Header.Set("Authorization", "Bearer "+s.homebridgeToken)
		}
		req.Header.Set("Accept", "application/json")
		if body != nil {
			if w.HomeAssistantUpdates || w.DelugePasswordEnv != "" || w.Homebridge != nil {
				req.Header.Set("Content-Type", "application/json")
			} else {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
		}
		if w.QBittorrent != nil {
			u, _ := url.Parse(w.URL)
			req.Header.Set("Origin", u.Scheme+"://"+u.Host)
			req.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
		}
		return s.client.Do(req)
	}
	if w.ArcaneBackupHealth {
		return arcaneBackupValues(w, request)
	}
	if w.Kopia != nil {
		return kopiaBackupValues(w, request, time.Now())
	}
	if w.ProwlarrHealth {
		return prowlarrValues(w, request)
	}
	if w.Homebridge != nil {
		return s.homebridgeValues(w, request)
	}
	if w.DelugePasswordEnv != "" {
		return s.delugeValues(w, request)
	}
	// Home Assistant's read-only template endpoint uses POST, but the
	// request body is fixed to an aggregate count. No general POST actions.
	method := http.MethodGet
	var body io.Reader
	if w.HomeAssistantUpdates {
		if w.Validate() != nil {
			return unavailable(w)
		}
		method = http.MethodPost
		body = strings.NewReader(`{"template":"{{ {'pending': states.update | selectattr('state','eq','on') | list | count} | to_json }}"}`)
	}
	res, err := request(method, w.URL, body)
	if err != nil {
		return unavailable(w)
	}
	if w.QBittorrent != nil && (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden) {
		res.Body.Close()
		if time.Now().Before(s.loginRetry) {
			return unavailable(w)
		}
		s.loginRetry = time.Now().Add(5 * time.Minute)
		u, err := url.Parse(w.URL)
		if err != nil {
			return unavailable(w)
		}
		u.Path = strings.TrimSuffix(u.Path, "/api/v2/transfer/info") + "/api/v2/auth/login"
		u.RawPath = ""
		u.RawQuery = ""
		user, ok := os.LookupEnv(w.QBittorrent.UsernameEnv)
		pass, ok2 := os.LookupEnv(w.QBittorrent.PasswordEnv)
		if !ok || !ok2 || user == "" || pass == "" {
			return unavailable(w)
		}
		form := url.Values{"username": {user}, "password": {pass}}.Encode()
		login, err := request(http.MethodPost, u.String(), strings.NewReader(form))
		if err != nil {
			return unavailable(w)
		}
		body, err := io.ReadAll(io.LimitReader(login.Body, 128))
		login.Body.Close()
		// qBittorrent WebUI API versions return either 200 "Ok." or 204 No Content.
		// In both cases the following authenticated GET must still succeed.
		if err != nil || (login.StatusCode != http.StatusNoContent && (login.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "Ok.")) {
			return unavailable(w)
		}
		res, err = request(http.MethodGet, w.URL, nil)
		if err != nil {
			return unavailable(w)
		}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return unavailable(w)
	}
	s.loginRetry = time.Time{}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(b) > maxBody {
		return unavailable(w)
	}
	return parseValues(w, b)
}

// responseJSON reads only a bounded body, discards it after decoding and
// never returns upstream data or authentication material in an error.
func responseJSON(r *http.Response, target any) error {
	defer r.Body.Close()
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		return fmt.Errorf("metric request failed")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody || json.Unmarshal(body, target) != nil {
		return fmt.Errorf("invalid metric response")
	}
	return nil
}

type widgetRequest func(string, string, io.Reader) (*http.Response, error)

// prowlarrValues counts enabled indexers and distinct failure-status records.
// Intentionally disabled indexers are excluded from both counts.
func prowlarrValues(w *config.Widget, request widgetRequest) []Value {
	if w.Validate() != nil {
		return unavailable(w)
	}
	var indexers []struct {
		ID     int   `json:"id"`
		Enable *bool `json:"enable"`
	}
	r, err := request(http.MethodGet, w.URL, nil)
	if err != nil || responseJSON(r, &indexers) != nil || indexers == nil {
		return unavailable(w)
	}
	u, _ := url.Parse(w.URL)
	u.Path = "/api/v1/indexerstatus"
	var statuses []struct {
		ID int `json:"indexerId"`
	}
	r, err = request(http.MethodGet, u.String(), nil)
	if err != nil || responseJSON(r, &statuses) != nil || statuses == nil {
		return unavailable(w)
	}
	failed := map[int]bool{}
	for _, status := range statuses {
		if status.ID <= 0 {
			return unavailable(w)
		}
		failed[status.ID] = true
	}
	working, fail := 0, 0
	seen := map[int]bool{}
	for _, idx := range indexers {
		if idx.ID <= 0 || idx.Enable == nil || seen[idx.ID] {
			return unavailable(w)
		}
		seen[idx.ID] = true
		if !*idx.Enable {
			continue
		}
		if failed[idx.ID] {
			fail++
		} else {
			working++
		}
	}
	b, _ := json.Marshal(map[string]int{"working": working, "failed": fail})
	return parseValues(w, b)
}

// homebridgeValues uses the existing account to obtain a short-lived token.
// Only the fixed plugin-list GET is used after login; no update is performed.
func (s *session) homebridgeValues(w *config.Widget, request widgetRequest) []Value {
	if w.Validate() != nil {
		return unavailable(w)
	}
	if s.homebridgeToken == "" || !time.Now().Before(s.homebridgeExpires) {
		s.homebridgeToken = ""
		if time.Now().Before(s.loginRetry) {
			return unavailable(w)
		}
		user, ok := os.LookupEnv(w.Homebridge.UsernameEnv)
		password, ok2 := os.LookupEnv(w.Homebridge.PasswordEnv)
		if !ok || !ok2 || user == "" || password == "" {
			return unavailable(w)
		}
		s.loginRetry = time.Now().Add(5 * time.Minute)
		u, _ := url.Parse(w.URL)
		u.Path = "/api/auth/login"
		body, _ := json.Marshal(map[string]string{"username": user, "password": password})
		r, err := request(http.MethodPost, u.String(), strings.NewReader(string(body)))
		var auth struct {
			Token   string `json:"access_token"`
			Type    string `json:"token_type"`
			Expires int    `json:"expires_in"`
		}
		if err != nil || responseJSON(r, &auth) != nil || auth.Token == "" || strings.ContainsAny(auth.Token, "\r\n") || !strings.EqualFold(auth.Type, "Bearer") || auth.Expires <= 0 {
			return unavailable(w)
		}
		// Refresh a little ahead of expiry, limiting reuse to at most 8 hours.
		expiry := time.Duration(min(auth.Expires, 28800)) * time.Second
		s.homebridgeToken = auth.Token
		s.homebridgeExpires = time.Now().Add(expiry * 9 / 10)
		s.loginRetry = time.Time{}
	}
	r, err := request(http.MethodGet, w.URL, nil)
	if err != nil {
		return unavailable(w)
	}
	if r.StatusCode == http.StatusUnauthorized || r.StatusCode == http.StatusForbidden {
		s.homebridgeToken = ""
	}
	var plugins []struct {
		Update *bool `json:"updateAvailable"`
	}
	if responseJSON(r, &plugins) != nil || plugins == nil {
		return unavailable(w)
	}
	updates := 0
	for _, p := range plugins {
		if p.Update == nil {
			return unavailable(w)
		}
		if *p.Update {
			updates++
		}
	}
	b, _ := json.Marshal(map[string]int{"updates": updates})
	return parseValues(w, b)
}

// delugeValues authenticates the per-widget cookie jar and reads only
// aggregate payload transfer rates. No configurable RPC methods or torrent data.
func (s *session) delugeValues(w *config.Widget, request func(string, string, io.Reader) (*http.Response, error)) []Value {
	if w.Validate() != nil {
		return unavailable(w)
	}
	rpc := func(method string, params []any, id int) (json.RawMessage, error) {
		body, err := json.Marshal(map[string]any{"method": method, "params": params, "id": id})
		if err != nil {
			return nil, err
		}
		r, err := request(http.MethodPost, w.URL, strings.NewReader(string(body)))
		if err != nil {
			return nil, err
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("Deluge request failed")
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(b) > maxBody {
			return nil, fmt.Errorf("Deluge response failed")
		}
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(b, &reply) != nil || reply.ID != id || len(reply.Result) == 0 || (len(reply.Error) != 0 && string(reply.Error) != "null") {
			return nil, fmt.Errorf("Deluge RPC error")
		}
		return reply.Result, nil
	}
	if !s.delugeAuthenticated {
		if time.Now().Before(s.loginRetry) {
			return unavailable(w)
		}
		password, ok := os.LookupEnv(w.DelugePasswordEnv)
		if !ok || password == "" {
			return unavailable(w)
		}
		s.loginRetry = time.Now().Add(5 * time.Minute)
		result, err := rpc("auth.login", []any{password}, 1)
		if err != nil || string(result) != "true" {
			return unavailable(w)
		}
		s.delugeAuthenticated = true
		s.loginRetry = time.Time{}
	}
	result, err := rpc("core.get_session_status", []any{[]string{"payload_download_rate", "payload_upload_rate"}}, 2)
	if err != nil {
		s.delugeAuthenticated = false
		return unavailable(w)
	}
	return parseValues(w, result)
}

func parseValues(w *config.Widget, b []byte) []Value {
	var data any
	if json.Unmarshal(b, &data) != nil {
		return unavailable(w)
	}
	out := unavailable(w)
	for i, f := range w.Fields {
		val, ok := lookup(data, f.Path)
		if !ok {
			continue
		}
		var text string
		var n float64
		if f.Format == "ratio" {
			total, found := lookup(data, f.TotalPath)
			if !found {
				continue
			}
			text, n, ok = formatRatio(val, total)
		} else {
			text, n, ok = format(val, f)
		}
		if !ok {
			continue
		}
		level := "normal"
		if f.RedAt != nil && n >= *f.RedAt {
			level = "critical"
		} else if f.AmberAt != nil && n >= *f.AmberAt {
			level = "warning"
		}
		out[i] = Value{Label: f.Label, Text: text, Level: level, HealthOnly: f.HealthOnly}
	}
	return out
}

func lookup(data any, path string) (any, bool) {
	if path == "" {
		return data, data != nil
	}
	for _, key := range strings.Split(path, ".") {
		obj, ok := data.(map[string]any)
		if !ok {
			return nil, false
		}
		data, ok = obj[key]
		if !ok || data == nil {
			return nil, false
		}
	}
	return data, true
}

// formatRatio displays counts as zero-padded pairs, with no fractional,
// negative or inconsistent totals accepted from the source.
func formatRatio(value, total any) (string, float64, bool) {
	v, vok := value.(float64)
	t, tok := total.(float64)
	if !vok || !tok || v < 0 || t < 0 || v > t || math.Trunc(v) != v || math.Trunc(t) != t || math.IsInf(v, 0) || math.IsInf(t, 0) || math.IsNaN(v) || math.IsNaN(t) {
		return "", 0, false
	}
	return fmt.Sprintf("%02.0f/%02.0f", v, t), v, true
}

func format(data any, f config.WidgetField) (string, float64, bool) {
	var n float64
	switch f.Format {
	case "count":
		arr, ok := data.([]any)
		if !ok {
			return "", 0, false
		}
		for _, v := range arr {
			if _, ok := lookup(v, f.WherePresent); f.WherePresent == "" || ok {
				n++
			}
		}
	case "datetime_short":
		ts, ok := data.(float64)
		if !ok || ts <= 0 || ts > 253402300799 || math.Trunc(ts) != ts {
			return "", 0, false
		}
		t := time.Unix(int64(ts), 0).Local()
		now := time.Now().Local()
		if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
			return t.Format("15:04"), ts, true
		}
		return t.Format("02 Jan 15:04"), ts, true
	case "boolean":
		b, ok := data.(bool)
		if !ok {
			return "", 0, false
		}
		if b {
			return "Yes", 1, true
		}
		return "No", 0, true
	default:
		var ok bool
		n, ok = data.(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return "", 0, false
		}
	}
	if f.Format == "bytes_per_second" {
		if n < 0 {
			return "", 0, false
		}
		for i, unit := range []string{"B/s", "KiB/s", "MiB/s", "GiB/s"} {
			size := n / math.Pow(1024, float64(i))
			if size < 1024 || i == 3 {
				return fmt.Sprintf("%.1f %s", size, unit), n, true
			}
		}
	}
	return strconv.FormatFloat(n, 'f', -1, 64), n, true
}
