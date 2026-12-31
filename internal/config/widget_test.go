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
