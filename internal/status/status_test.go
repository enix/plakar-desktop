package status

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/state"
)

func TestCompute(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	ok := &state.Run{Status: state.StatusSuccess}
	warn := &state.Run{Status: state.StatusWarning}
	fail := &state.Run{Status: state.StatusFailure}
	cases := []struct {
		name string
		in   Input
		want Level
	}{
		{"never", Input{Now: now, StaleAfter: time.Hour}, Unknown},
		{"ok", Input{LastRun: ok, LastSuccess: now.Add(-time.Minute), StaleAfter: time.Hour, Now: now}, OK},
		{"seeded from store", Input{LastSuccess: now.Add(-time.Minute), StaleAfter: time.Hour, Now: now}, OK},
		{"warning", Input{LastRun: warn, LastSuccess: now.Add(-time.Minute), StaleAfter: time.Hour, Now: now}, Warning},
		{"stale", Input{LastRun: ok, LastSuccess: now.Add(-2 * time.Hour), StaleAfter: time.Hour, Now: now}, Stale},
		{"failure wins", Input{LastRun: fail, LastSuccess: now.Add(-2 * time.Hour), StaleAfter: time.Hour, Now: now}, Failure},
		{"failure never succeeded", Input{LastRun: fail, Now: now}, Failure},
	}
	for _, c := range cases {
		if got := Compute(c.in); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestAggregate(t *testing.T) {
	now := time.Now()
	jobs := []Job{
		{Name: "a", Level: OK, LastSuccess: now.Add(-time.Hour)},
		{Name: "b", Level: Warning, Running: true, LastSuccess: now.Add(-time.Minute)},
	}
	s := Aggregate(jobs, false, "", now)
	if s.Level != Warning || !s.Running || s.Latest == nil || s.Latest.Name != "b" {
		t.Errorf("summary = %+v", s)
	}
	s = Aggregate([]Job{{Name: "a", Level: OK}}, true, "", now)
	if s.Level != Paused {
		t.Errorf("paused summary level = %v", s.Level)
	}
	s = Aggregate([]Job{{Name: "a", Level: Failure}}, true, "", now)
	if s.Level != Failure {
		t.Errorf("failure must win over pause, got %v", s.Level)
	}
}

func TestLevelJSON(t *testing.T) {
	b, err := json.Marshal(Job{Name: "a", Level: Stale})
	if err != nil {
		t.Fatal(err)
	}
	var j Job
	if err := json.Unmarshal(b, &j); err != nil || j.Level != Stale {
		t.Errorf("round trip: %s -> %+v (%v)", b, j, err)
	}
}

func TestAgo(t *testing.T) {
	now := time.Now()
	for d, want := range map[time.Duration]string{
		10 * time.Second: "just now",
		5 * time.Minute:  "5 min ago",
		3 * time.Hour:    "3 h ago",
		72 * time.Hour:   "3 days ago",
	} {
		if got := Ago(now.Add(-d), now); got != want {
			t.Errorf("Ago(%v) = %q want %q", d, got, want)
		}
	}
	if Ago(time.Time{}, now) != "never" {
		t.Error("zero time")
	}
}

func TestAggregateIgnoresDisabledJobs(t *testing.T) {
	s := Aggregate([]Job{{Name: "a", Level: OK}, {Name: "b", Level: Failure, Disabled: true}}, false, "", time.Now())
	if s.Level != OK {
		t.Errorf("level = %v, want ok", s.Level)
	}
}

func TestHoldShowsAsPaused(t *testing.T) {
	now := time.Now()
	for level, want := range map[Level]Level{OK: Paused, Unknown: Paused, Warning: Warning, Failure: Failure} {
		if s := Aggregate([]Job{{Name: "a", Level: level}}, false, "on battery", now); s.Level != want || s.Paused || s.Hold == "" {
			t.Errorf("%v: %+v", level, s)
		}
	}
	if s := Aggregate(nil, false, "on battery", now); s.Level != Unknown {
		t.Errorf("without jobs: %v", s.Level)
	}
}
