package app

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/conditions"
	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/notify"
	"github.com/enix/plakar-desktop/internal/plakarcli"
	"github.com/enix/plakar-desktop/internal/runner"
	"github.com/enix/plakar-desktop/internal/state"
	"github.com/enix/plakar-desktop/internal/status"
)

func newTestApp(t *testing.T, storesYML, configYML string) *App {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("PLAKAR_REPOSITORY", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "disabled:")
	plakarDir := filepath.Join(root, "config", "plakar")
	if err := os.MkdirAll(plakarDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if storesYML != "" {
		if err := os.WriteFile(filepath.Join(plakarDir, "stores.yml"), []byte(storesYML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath := filepath.Join(root, "config", "plakar-desktop", "config.yml")
	_ = os.MkdirAll(filepath.Dir(cfgPath), 0o700)
	if err := os.WriteFile(cfgPath, []byte(configYML), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{ConfigPath: cfgPath, StateDir: filepath.Join(root, "state"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.notifier.Close)
	return a
}

func titles(a *App) string {
	var out []string
	for _, d := range a.Datastores() {
		out = append(out, d.Target+"="+d.Title())
	}
	return strings.Join(out, " | ")
}

func TestDatastores(t *testing.T) {
	a := newTestApp(t,
		"version: v1.0.0\ndefault: s3\nstores:\n  s3: {location: s3://x/y}\n  nas: {location: fs:///mnt}\n",
		"jobs:\n  - {name: home, store: s3, paths: [/x], schedule: '@hourly'}\n  - {name: photos, store: '@s3', paths: [/y], schedule: '@daily'}\n  - {name: old, store: gone, paths: [/z], schedule: '@daily'}\n")
	want := "@nas=@nas | @s3=@s3 (default) — jobs: home, photos | @gone=@gone — jobs: old"
	if got := titles(a); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestDatastoresImplicitDefault(t *testing.T) {
	a := newTestApp(t, "", "jobs: []\n")
	if got := titles(a); got != "" {
		t.Errorf("expected no datastore, got %s", got)
	}
	_ = os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".plakar"), 0o700)
	if got := titles(a); got != "=Default store" {
		t.Errorf("expected implicit default store, got %s", got)
	}
}

func TestHoldReason(t *testing.T) {
	yes, no := true, false
	both := conditions.State{OnBattery: true, Metered: true}
	for want, c := range map[string]struct {
		conditions config.Conditions
		state      conditions.State
	}{
		"metered connection":             {config.Conditions{}, both}, // defaults
		"on battery":                     {config.Conditions{DisableOnBattery: true, DisableOnMetered: &no}, both},
		"on battery, metered connection": {config.Conditions{DisableOnBattery: true, DisableOnMetered: &yes}, both},
		"":                               {config.Conditions{DisableOnBattery: true}, conditions.State{}},
	} {
		if got := holdReason(c.conditions, c.state); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestLastRunPage(t *testing.T) {
	now := time.Now()
	run := func(id string, ago time.Duration) *state.Run { return &state.Run{ID: id, Start: now.Add(-ago)} }
	good := status.Job{Name: "good", Level: status.OK, LastRun: run("good", time.Hour), LastSuccess: now.Add(-time.Hour)}
	bad := status.Job{Name: "bad", Level: status.Failure, LastRun: run("bad", 3*time.Hour)}
	worse := status.Job{Name: "worse", Level: status.Failure, LastRun: run("worse", 2*time.Hour)}
	off := status.Job{Name: "off", Level: status.Failure, LastRun: run("off", time.Minute), Disabled: true}
	cli := status.Job{Name: "my job", Level: status.OK, LastSuccess: now}
	for _, c := range []struct {
		want    string
		jobs    []status.Job
		running []state.Run
	}{
		{"/runs", nil, nil},
		{"/runs", []status.Job{{Name: "new"}}, nil},
		{"/runs/log?id=good", []status.Job{good, off}, nil},
		{"/runs/log?id=worse", []status.Job{good, bad, worse}, nil},
		{"/runs/log?id=live", []status.Job{good, bad}, []state.Run{*run("older", 2*time.Minute), *run("live", time.Minute)}},
		{"/runs?job=my+job", []status.Job{good, cli}, nil},
	} {
		if got := lastRunPage(status.Aggregate(c.jobs, false, "", now), c.running); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

func TestJobRunPage(t *testing.T) {
	sum := status.Aggregate([]status.Job{
		{Name: "home", Level: status.Failure, LastRun: &state.Run{ID: "failed", Job: "home"}},
		{Name: "my job"},
	}, false, "", time.Now())
	running := []state.Run{{ID: "live", Job: "other"}}
	for job, want := range map[string]string{"home": "/runs/log?id=failed", "my job": "/runs?job=my+job", "other": "/runs/log?id=live"} {
		if got := jobRunPage(job, sum, running); got != want {
			t.Errorf("%s: got %s, want %s", job, got, want)
		}
	}
}

func TestRunNotifications(t *testing.T) {
	a := newTestApp(t, "", "notifications: {on_success: true}\njobs: []\n")
	for _, c := range []struct {
		prev, now state.Status
		want      string
	}{
		{"", state.StatusSuccess, "Backup succeeded"},
		{state.StatusFailure, state.StatusSuccess, "Backup restored"},
		{state.StatusFailure, state.StatusWarning, "Backup completed with errors"},
		{state.StatusWarning, state.StatusWarning, ""}, // already told
		{state.StatusSuccess, state.StatusFailure, "Backup failed"},
	} {
		var log strings.Builder
		a.notifier = notify.New(AppName, slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo})))
		log.Reset()
		a.lastStatus["home"] = c.prev
		a.RunFinished(state.Run{Job: "home", Kind: state.KindBackup, Status: c.now})
		if got := log.String(); c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s then %s: got %q, want %q", c.prev, c.now, got, c.want)
		}
	}
}

func TestUsedPolicies(t *testing.T) {
	use := func(name, policy string) config.Job {
		return config.Job{Name: name, Retention: &config.Retention{Policy: policy}}
	}
	got := usedPolicies([]plakarcli.Policy{{Name: "a"}, {Name: "b"}}, []config.Job{use("j1", "a"), use("j2", "gone"), use("j3", "a"), {Name: "j4"}})
	if len(got) != 3 || strings.Join(got[0].Jobs, " ") != "j1 j3" || got[0].Missing || got[1].Jobs != nil ||
		got[2].Name != "gone" || !got[2].Missing || strings.Join(got[2].Jobs, " ") != "j2" {
		t.Errorf("got %+v", got)
	}
}

func TestCurrentTask(t *testing.T) {
	off := false
	a := &App{cfg: &config.Config{Jobs: []config.Job{
		{Name: "on", Store: "@new", Retention: &config.Retention{Policy: "new"}},
		{Name: "off", Enabled: &off, Retention: &config.Retention{Policy: "p"}},
		{Name: "plain"},
	}}}
	for _, c := range []struct {
		job     string
		kind    state.Kind
		trigger state.Trigger
		want    bool
	}{
		{"on", state.KindRetention, state.TriggerSchedule, true},
		{"off", state.KindRetention, state.TriggerSchedule, false},
		{"off", state.KindBackup, state.TriggerCatchUp, false},
		{"off", state.KindBackup, state.TriggerManual, true},
		{"plain", state.KindRetention, state.TriggerSchedule, false},
		{"plain", state.KindBackup, state.TriggerSchedule, true},
		{"deleted", state.KindBackup, state.TriggerManual, false},
	} {
		got, ok := a.currentTask(runner.Task{Job: config.Job{Name: c.job, Store: "@old"}, Kind: c.kind, Trigger: c.trigger})
		if ok != c.want {
			t.Errorf("%+v: got %v", c, ok)
		}
		if c.job == "on" && (got.Job.Store != "@new" || got.Job.Retention.Policy != "new") {
			t.Errorf("old settings kept: %+v", got.Job)
		}
	}
}
