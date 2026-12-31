package widgets

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/abhixops/homeland/internal/config"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestArcaneBackupState(t *testing.T) {
	now := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	job := backupJob{Enabled: true, LastRun: &backupRun{Status: "succeeded"}, LastSuccess: "2026-12-31T03:00:15Z", NextRun: "2027-01-01T03:00:00Z"}
	jobs := []backupJob{{ID: "system-backup", Children: []backupJob{job}}}
	if got := arcaneBackupState(jobs, now); got != 0 {
		t.Fatal(got)
	}
	jobs[0].Children[0].LastRun.Status = "failed"
	if got := arcaneBackupState(jobs, now); got != 2 {
		t.Fatal(got)
	}
	jobs[0].Children[0].LastRun = nil
	if got := arcaneBackupState(jobs, now); got != 1 {
		t.Fatal(got)
	}
	if got := arcaneBackupState(nil, now); got != 1 {
		t.Fatal(got)
	}
}

func TestKopiaBackupSummary(t *testing.T) {
	now := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	var sources []kopiaSource
	if err := json.Unmarshal([]byte(`[{"source":{"host":"host","userName":"user","path":"/data"},"status":"IDLE","schedule":{"intervalSeconds":43200},"lastSnapshot":{"startTime":"2026-12-31T12:00:00Z","endTime":"2026-12-31T12:04:00Z","stats":{"errorCount":0}},"nextSnapshotTime":"2027-01-01T00:00:00Z"}]`), &sources); err != nil {
		t.Fatal(err)
	}
	good := kopiaTask{Kind: "Snapshot", Description: "user@host:/data at 2026-12-31T12:00:00Z", Status: "SUCCESS", Start: "2026-12-31T12:00:00Z", End: "2026-12-31T12:04:01Z"}
	got := kopiaSummary(sources, []kopiaTask{good}, now)
	if got["state"] != 0 || got["last"] != parseStamp("2026-12-31T12:04:00Z").Unix() || got["next"] != parseStamp("2027-01-01T00:00:00Z").Unix() {
		t.Fatal(got)
	}
	bad := kopiaTask{Kind: "Snapshot", Description: good.Description, Status: "FAILED", Start: "2026-12-31T13:00:00Z", End: "2026-12-31T13:01:00Z"}
	if state := kopiaSummary(sources, []kopiaTask{bad, good}, now)["state"]; state != 2 {
		t.Fatal(state)
	}
	// Never count unrelated maintenance failures as snapshot failures.
	bad.Kind = "Maintenance"
	if state := kopiaSummary(sources, []kopiaTask{bad, good}, now)["state"]; state != 0 {
		t.Fatal(state)
	}
	if state := kopiaSummary(sources, nil, now.Add(6*time.Hour))["state"]; state != 1 {
		t.Fatal(state)
	}
	sources[0].LastSnapshot.Stats.Errors = 1
	if state := kopiaSummary(sources, nil, now)["state"]; state != 2 {
		t.Fatal(state)
	}
}

func TestHealthOverlayOptIn(t *testing.T) {
	one, two := 1.0, 2.0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"state":2,"last":1767182640}`) }))
	defer srv.Close()
	source := &config.Widget{URL: srv.URL, Fields: []config.WidgetField{{Label: "Last backup", Path: "last", Format: "datetime_short"}, {Label: "Backup", Path: "state", HealthOnly: true, AmberAt: &one, RedAt: &two}}}
	a := config.App{Name: "Backup", Widget: source, HealthFromWidgets: true}
	c := New()
	c.refresh(context.Background(), &config.Config{Groups: []config.Group{{Apps: []config.App{a}}}})
	if v := c.MetricAlert(a); v.Status != "down" {
		t.Fatal(v)
	}
	if v := c.Values(source); !v[1].HealthOnly || v[0].Text == "—" {
		t.Fatal(v)
	}
	a.HealthFromWidgets = false
	if v := c.MetricAlert(a); v.Status != "" {
		t.Fatal(v)
	}
}
