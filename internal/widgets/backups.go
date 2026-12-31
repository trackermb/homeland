package widgets

import (
	"encoding/json"
	"github.com/abhixops/homeland/internal/config"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Alert is a non-availability overlay for the health dot. A widget failure
// does not alter the actual HTTP service-up summary.
type Alert struct{ Status, Reason string }

func (c *Collector) MetricAlert(a config.App) Alert {
	if !a.HealthFromWidgets {
		return Alert{}
	}
	result := Alert{}
	for _, w := range a.MetricWidgets() {
		for _, v := range c.Values(w) {
			switch v.Level {
			case "critical":
				return Alert{Status: "down", Reason: v.Label + ": critical"}
			case "warning":
				if result.Status == "" {
					result = Alert{Status: "unknown", Reason: v.Label + ": attention required"}
				}
			case "unavailable":
				if result.Status == "" {
					result = Alert{Status: "unknown", Reason: v.Label + ": unavailable"}
				}
			}
		}
	}
	return result
}

type backupRun struct {
	Status string `json:"status"`
}
type backupJob struct {
	ID          string      `json:"id"`
	Enabled     bool        `json:"enabled"`
	LastRun     *backupRun  `json:"lastRun"`
	LastSuccess string      `json:"lastSuccess"`
	NextRun     string      `json:"nextRun"`
	Children    []backupJob `json:"children"`
}

func parseStamp(s string) time.Time { t, _ := time.Parse(time.RFC3339Nano, s); return t }

// 0=healthy, 1=unknown/overdue, 2=actual failed run.
func arcaneBackupState(jobs []backupJob, now time.Time) int {
	state, count := 0, 0
	for _, group := range jobs {
		if group.ID != "system-backup" {
			continue
		}
		for _, j := range group.Children {
			if !j.Enabled {
				continue
			}
			count++
			if j.LastRun == nil {
				state = max(state, 1)
				continue
			}
			switch strings.ToLower(j.LastRun.Status) {
			case "succeeded", "success":
				if parseStamp(j.LastSuccess).IsZero() {
					state = max(state, 1)
				}
			case "failed", "failure", "error", "canceled", "cancelled":
				state = 2
			default:
				state = max(state, 1)
			}
			if next := parseStamp(j.NextRun); next.IsZero() || now.After(next.Add(time.Hour)) {
				state = max(state, 1)
			}
		}
	}
	if count == 0 {
		return 1
	}
	return state
}
func arcaneBackupValues(w *config.Widget, request widgetRequest) []Value {
	if w.Validate() != nil {
		return unavailable(w)
	}
	var data struct {
		Jobs    []backupJob `json:"jobs"`
		Offline bool        `json:"offline"`
	}
	r, err := request(http.MethodGet, w.URL, nil)
	if err != nil || responseJSON(r, &data) != nil || data.Offline || data.Jobs == nil {
		return unavailable(w)
	}
	b, _ := json.Marshal(map[string]int{"state": arcaneBackupState(data.Jobs, time.Now())})
	return parseValues(w, b)
}

type kopiaSource struct {
	Source struct {
		Host string `json:"host"`
		User string `json:"userName"`
		Path string `json:"path"`
	} `json:"source"`
	Status   string `json:"status"`
	Schedule struct {
		IntervalSeconds int `json:"intervalSeconds"`
	} `json:"schedule"`
	LastSnapshot *struct {
		Start      string `json:"startTime"`
		End        string `json:"endTime"`
		Incomplete string `json:"incompleteReason"`
		Stats      *struct {
			Errors int `json:"errorCount"`
		} `json:"stats"`
	} `json:"lastSnapshot"`
	Next string `json:"nextSnapshotTime"`
}
type kopiaTask struct {
	Kind        string `json:"kind"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Start       string `json:"startTime"`
	End         string `json:"endTime"`
}

// Summarize scheduled sources only. Use the latest attempted snapshot tasks
// and manifest error counts; missed schedules are attention, not a fake failure.
func kopiaSummary(sources []kopiaSource, tasks []kopiaTask, now time.Time) map[string]any {
	state, count := 0, 0
	var last, next time.Time
	allLast, allNext := true, true
	for _, s := range sources {
		scheduled := s.Schedule.IntervalSeconds > 0 || s.Next != ""
		if !scheduled {
			continue
		}
		count++
		start, end := time.Time{}, time.Time{}
		active := strings.EqualFold(s.Status, "UPLOADING") || strings.EqualFold(s.Status, "RUNNING")
		if s.LastSnapshot == nil {
			allLast = false
			state = max(state, 1)
		} else {
			start = parseStamp(s.LastSnapshot.Start)
			end = parseStamp(s.LastSnapshot.End)
			if end.IsZero() || start.IsZero() {
				allLast = false
				state = max(state, 1)
			} else if end.After(last) {
				last = end
			}
			if s.LastSnapshot.Stats == nil {
				state = max(state, 1)
			} else if s.LastSnapshot.Stats.Errors > 0 {
				state = 2
			}
			if s.LastSnapshot.Incomplete != "" {
				if active {
					state = max(state, 1)
				} else {
					state = 2
				}
			}
			if s.Schedule.IntervalSeconds > 0 && !start.IsZero() && now.After(start.Add(time.Duration(s.Schedule.IntervalSeconds)*time.Second+time.Hour)) {
				state = max(state, 1)
			}
		}
		n := parseStamp(s.Next)
		if n.IsZero() {
			allNext = false
			state = max(state, 1)
		} else {
			if next.IsZero() || n.Before(next) {
				next = n
			}
			if now.After(n.Add(time.Hour)) {
				state = max(state, 1)
			}
		}
		prefix := s.Source.User + "@" + s.Source.Host + ":" + s.Source.Path
		var latest *kopiaTask
		for i := range tasks {
			t := &tasks[i]
			if !strings.EqualFold(t.Kind, "Snapshot") || (t.Description != prefix && !strings.HasPrefix(t.Description, prefix+" ")) {
				continue
			}
			if latest == nil || parseStamp(t.Start).After(parseStamp(latest.Start)) {
				latest = t
			}
		}
		if latest != nil {
			ts := parseStamp(latest.End)
			// A later completed failed attempt must not be hidden by the previous successful manifest.
			if !ts.IsZero() && (end.IsZero() || !ts.Before(end)) {
				switch strings.ToUpper(latest.Status) {
				case "FAILED", "FAILURE", "ERROR", "CANCELED", "CANCELLED":
					state = 2
				case "SUCCESS", "SUCCEEDED": // manifest statistics above still take precedence
				default:
					state = max(state, 1)
				}
			}
		}
	}
	result := map[string]any{"state": state}
	if count == 0 {
		result["state"] = 1
		return result
	}
	if allLast && !last.IsZero() {
		result["last"] = last.Unix()
	}
	if allNext && !next.IsZero() {
		result["next"] = next.Unix()
	}
	return result
}
func kopiaBackupValues(w *config.Widget, request widgetRequest, now time.Time) []Value {
	if w.Validate() != nil {
		return unavailable(w)
	}
	var sourceData struct {
		Sources []kopiaSource `json:"sources"`
	}
	r, err := request(http.MethodGet, w.URL, nil)
	if err != nil || responseJSON(r, &sourceData) != nil || sourceData.Sources == nil {
		return unavailable(w)
	}
	u, _ := url.Parse(w.URL)
	u.Path = "/api/v1/tasks"
	var taskData struct {
		Tasks []kopiaTask `json:"tasks"`
	}
	r, err = request(http.MethodGet, u.String(), nil)
	if err != nil || responseJSON(r, &taskData) != nil || taskData.Tasks == nil {
		return unavailable(w)
	}
	b, _ := json.Marshal(kopiaSummary(sourceData.Sources, taskData.Tasks, now))
	return parseValues(w, b)
}
