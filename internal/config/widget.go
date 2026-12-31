package config

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Widget is an opt-in, server-side JSON metrics source. Header values are
// referenced by environment variable name, never serialized in the app API.
type Widget struct {
	URL                  string            `yaml:"url"`
	File                 string            `yaml:"file"` // JSON file name in the dedicated metrics directory
	HeadersEnv           map[string]string `yaml:"headers_env"`
	JellyfinTokenEnv     string            `yaml:"jellyfin_token_env"`    // modern MediaBrowser Authorization scheme
	HomeAssistantUpdates bool              `yaml:"homeassistant_updates"` // fixed read-only update count template
	Fields               []WidgetField     `yaml:"fields"`
	// Optional qBittorrent WebUI login; the session stays server-side.
	QBittorrent        *QBittorrentAuth `yaml:"qbittorrent_auth"`
	DelugePasswordEnv  string           `yaml:"deluge_password_env"` // fixed Deluge session transfer-rate RPC
	ProwlarrHealth     bool             `yaml:"prowlarr_health"`     // enabled indexers and reported failure status
	Homebridge         *HomebridgeAuth  `yaml:"homebridge_auth"`     // cached token for read-only plugin update counts
	ArcaneBackupHealth bool             `yaml:"arcane_backup_health"`
	Kopia              *KopiaAuth       `yaml:"kopia_auth"`
}

type KopiaAuth struct {
	UsernameEnv string `yaml:"username_env"`
	PasswordEnv string `yaml:"password_env"`
}

type HomebridgeAuth struct {
	UsernameEnv string `yaml:"username_env"`
	PasswordEnv string `yaml:"password_env"`
}

type QBittorrentAuth struct {
	UsernameEnv string `yaml:"username_env"`
	PasswordEnv string `yaml:"password_env"`
}

type WidgetField struct {
	Label        string   `yaml:"label"`
	Path         string   `yaml:"path"`          // dot-separated object keys; empty is the JSON root
	Format       string   `yaml:"format"`        // number (default), count, bytes_per_second, boolean
	TotalPath    string   `yaml:"total_path"`    // denominator path for ratio format
	WherePresent string   `yaml:"where_present"` // count only: include items with this non-null field
	AmberAt      *float64 `yaml:"amber_at"`
	RedAt        *float64 `yaml:"red_at"`
	HealthOnly   bool     `yaml:"health_only,omitempty"`
}

var metricFilename = regexp.MustCompile(`^[A-Za-z0-9_-]+\.json$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var headerName = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|` + "`" + `~-]+$`)

func (w *Widget) Validate() error {
	if w.File != "" {
		if w.URL != "" || len(w.HeadersEnv) != 0 || w.JellyfinTokenEnv != "" || w.QBittorrent != nil || w.HomeAssistantUpdates || w.DelugePasswordEnv != "" || w.ProwlarrHealth || w.Homebridge != nil || w.ArcaneBackupHealth || w.Kopia != nil || !metricFilename.MatchString(w.File) {
			return fmt.Errorf("file widget requires a simple JSON filename and no URL or authentication")
		}
	} else {
		u, err := url.Parse(w.URL)
		if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("widget URL must be an absolute HTTP(S) URL without embedded credentials or fragment")
		}
		for h, e := range w.HeadersEnv {
			if !headerName.MatchString(h) || !envName.MatchString(e) || strings.EqualFold(h, "host") || strings.EqualFold(h, "content-length") {
				return fmt.Errorf("invalid widget header or environment reference")
			}
		}
		if w.ArcaneBackupHealth || w.Kopia != nil {
			if w.ProwlarrHealth || w.Homebridge != nil || w.HomeAssistantUpdates || w.JellyfinTokenEnv != "" || w.DelugePasswordEnv != "" || w.QBittorrent != nil || u.RawPath != "" || u.RawQuery != "" {
				return fmt.Errorf("backup metrics require a dedicated read-only endpoint")
			}
			if w.ArcaneBackupHealth {
				auth := false
				for h := range w.HeadersEnv {
					if strings.EqualFold(h, "x-api-key") {
						auth = true
					}
				}
				if w.Kopia != nil || !auth || !regexp.MustCompile(`^/api/agents/[A-Za-z0-9_-]+/jobs$`).MatchString(u.Path) {
					return fmt.Errorf("arcane_backup_health requires an agent jobs endpoint and X-Api-Key")
				}
			}
			if w.Kopia != nil {
				if !envName.MatchString(w.Kopia.UsernameEnv) || !envName.MatchString(w.Kopia.PasswordEnv) || u.Path != "/api/v1/sources" {
					return fmt.Errorf("kopia_auth requires /api/v1/sources and credential environment references")
				}
				for h := range w.HeadersEnv {
					if strings.EqualFold(h, "authorization") {
						return fmt.Errorf("kopia_auth cannot combine with Authorization header")
					}
				}
			}
		}
		if w.ProwlarrHealth {
			auth := false
			for h := range w.HeadersEnv {
				if strings.EqualFold(h, "x-api-key") {
					auth = true
				}
			}
			if !auth || u.Path != "/api/v1/indexer" || u.RawPath != "" || u.RawQuery != "" || w.Homebridge != nil || w.HomeAssistantUpdates || w.DelugePasswordEnv != "" || w.QBittorrent != nil || w.JellyfinTokenEnv != "" {
				return fmt.Errorf("prowlarr_health requires /api/v1/indexer, X-Api-Key and no special authentication modes")
			}
		}
		if w.Homebridge != nil {
			if !envName.MatchString(w.Homebridge.UsernameEnv) || !envName.MatchString(w.Homebridge.PasswordEnv) || u.Path != "/api/plugins" || u.RawPath != "" || u.RawQuery != "" || w.ProwlarrHealth || w.HomeAssistantUpdates || w.DelugePasswordEnv != "" || w.QBittorrent != nil || w.JellyfinTokenEnv != "" {
				return fmt.Errorf("homebridge_auth requires /api/plugins with username/password environment references and no other special authentication modes")
			}
			for h := range w.HeadersEnv {
				if strings.EqualFold(h, "authorization") {
					return fmt.Errorf("homebridge_auth cannot be combined with an Authorization header")
				}
			}
		}
		if w.DelugePasswordEnv != "" {
			if !envName.MatchString(w.DelugePasswordEnv) || u.Path != "/json" || u.RawQuery != "" || u.RawPath != "" || w.HomeAssistantUpdates || w.JellyfinTokenEnv != "" || w.QBittorrent != nil {
				return fmt.Errorf("deluge_password_env requires /json and cannot be combined with another special authentication mode")
			}
		}
		if w.HomeAssistantUpdates {
			auth := false
			for h := range w.HeadersEnv {
				if strings.EqualFold(h, "authorization") {
					auth = true
				}
			}
			if !auth || u.Path != "/api/template" || u.RawQuery != "" || u.RawPath != "" || w.JellyfinTokenEnv != "" || w.QBittorrent != nil {
				return fmt.Errorf("homeassistant_updates requires /api/template and an Authorization environment reference")
			}
		}
		if w.JellyfinTokenEnv != "" {
			if !envName.MatchString(w.JellyfinTokenEnv) || w.QBittorrent != nil {
				return fmt.Errorf("jellyfin_token_env must name a token environment variable and cannot be combined with qbittorrent_auth")
			}
			for h := range w.HeadersEnv {
				if strings.EqualFold(h, "authorization") {
					return fmt.Errorf("jellyfin_token_env cannot be combined with an Authorization header")
				}
			}
		}
		if w.QBittorrent != nil {
			if !envName.MatchString(w.QBittorrent.UsernameEnv) || !envName.MatchString(w.QBittorrent.PasswordEnv) || !strings.HasSuffix(u.Path, "/api/v2/transfer/info") {
				return fmt.Errorf("qbittorrent_auth requires username/password environment names and an /api/v2/transfer/info URL")
			}
		}
	}
	if len(w.Fields) == 0 || len(w.Fields) > 3 {
		return fmt.Errorf("widget requires 1–3 fields")
	}
	for _, f := range w.Fields {
		if strings.TrimSpace(f.Label) == "" || len(f.Label) > 30 {
			return fmt.Errorf("widget field label must be 1–30 characters")
		}
		switch f.Format {
		case "", "number", "count", "bytes_per_second", "boolean", "ratio", "datetime_short":
		default:
			return fmt.Errorf("unknown widget field format")
		}
		if (f.Format == "ratio") != (strings.TrimSpace(f.TotalPath) != "") {
			return fmt.Errorf("total_path is required only for ratio format")
		}
		if f.WherePresent != "" && f.Format != "count" {
			return fmt.Errorf("where_present requires count format")
		}
		if f.AmberAt != nil && f.RedAt != nil && *f.AmberAt > *f.RedAt {
			return fmt.Errorf("amber_at must not exceed red_at")
		}
	}
	return nil
}
