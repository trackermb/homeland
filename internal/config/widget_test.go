package config

import (
	"path/filepath"
	"testing"
)

func TestExampleDashboardConfig(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "configs", "dashboard.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Settings.HideCalendar || !cfg.Settings.CPUTemperature || len(cfg.Groups) != 3 || cfg.Groups[1].Name != "Downloads" || cfg.Groups[1].Apps[0].Widget == nil {
		t.Fatal("example missing options")
	}
}
func TestWidgetValidation(t *testing.T) {
	tests := []Widget{
		{URL: "file:///etc/passwd", Fields: []WidgetField{{Label: "Bad"}}},
		{URL: "https://user:pass@example.test", Fields: []WidgetField{{Label: "Bad"}}},
		{URL: "https://example.test", HeadersEnv: map[string]string{"X-Key": "literal secret"}, Fields: []WidgetField{{Label: "Bad"}}},
		{URL: "https://example.test", Fields: []WidgetField{{Label: "Bad", Format: "unknown"}}},
		{URL: "https://example.test", Fields: []WidgetField{{Label: "Bad", WherePresent: "x"}}},
		{URL: "https://example.test", QBittorrent: &QBittorrentAuth{UsernameEnv: "USER_VAR", PasswordEnv: "PASS_VAR"}, Fields: []WidgetField{{Label: "Bad"}}},
	}
	for i, w := range tests {
		if w.Validate() == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestHomeAssistantUpdateValidation(t *testing.T) {
	fields := []WidgetField{{Label: "Updates", Path: "pending"}}
	good := Widget{URL: "http://ha.example.test:8123/api/template", HomeAssistantUpdates: true, HeadersEnv: map[string]string{"Authorization": "HA_AUTH"}, Fields: fields}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"http://ha.example.test/api/services/update/install", "http://ha.example.test/api/template?x=y", "http://ha.example.test/api/%74emplate"} {
		w := good
		w.URL = endpoint
		if w.Validate() == nil {
			t.Fatal("invalid endpoint accepted", endpoint)
		}
	}
	w := good
	w.HeadersEnv = nil
	if w.Validate() == nil {
		t.Fatal("missing auth accepted")
	}
	w = good
	w.File = "ha.json"
	if w.Validate() == nil {
		t.Fatal("file and HA template accepted")
	}
}

func TestMultipleWidgetValidation(t *testing.T) {
	w := &Widget{URL: "https://example.test", Fields: []WidgetField{{Label: "Count"}}}
	a := App{Widgets: []*Widget{w, w}}
	if err := a.validateWidgets(); err != nil {
		t.Fatal(err)
	}
	a.Widget = w
	if a.validateWidgets() == nil {
		t.Fatal("mixed widget modes accepted")
	}
	a.Widget = nil
	a.Widgets = []*Widget{w, w, w, w}
	if a.validateWidgets() == nil {
		t.Fatal("four fields accepted")
	}
	a.Widgets = []*Widget{nil}
	if a.validateWidgets() == nil {
		t.Fatal("null source accepted")
	}
}
func TestDelugeWidgetValidation(t *testing.T) {
	good := Widget{URL: "http://deluge.example.test:8112/json", DelugePasswordEnv: "DELUGE_PASSWORD", Fields: []WidgetField{{Label: "Down"}}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.URL = "http://deluge.example.test:8112/other"
	if bad.Validate() == nil {
		t.Fatal("invalid RPC endpoint")
	}
	bad = good
	bad.HomeAssistantUpdates = true
	if bad.Validate() == nil {
		t.Fatal("mixed RPC types accepted")
	}
	bad = good
	bad.File = "local.json"
	if bad.Validate() == nil {
		t.Fatal("mixed file and RPC accepted")
	}
}
