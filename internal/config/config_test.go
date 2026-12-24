package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseValid(t *testing.T) {
	home, _ := os.UserHomeDir()
	cfg, err := Parse([]byte(`
version: 1
notifications:
  stale_after: 24h
jobs:
  - name: home
    store: mystore
    paths: [~/Documents, /etc]
    tags: [a, b]
    schedule: "0 * * * *"
    catch_up: false
    retention:
      policy: weekly
      schedule: "@weekly"
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Plakar.Binary != "plakar" {
		t.Errorf("default binary = %q", cfg.Plakar.Binary)
	}
	if cfg.Notifications.StaleAfter != 24*time.Hour {
		t.Errorf("stale_after = %v", cfg.Notifications.StaleAfter)
	}
	if !cfg.Notifications.NotifyOnFailure() {
		t.Error("on_failure should default to true")
	}
	if cfg.UI.IdleTimeoutOrDefault() != DefaultUIIdleTimeout {
		t.Errorf("idle timeout = %v", cfg.UI.IdleTimeoutOrDefault())
	}
	j := cfg.Jobs[0]
	if j.Store != "@mystore" {
		t.Errorf("store = %q, want @mystore", j.Store)
	}
	if j.Paths[0] != filepath.Join(home, "Documents") {
		t.Errorf("path not expanded: %q", j.Paths[0])
	}
	if j.CatchUpEnabled() {
		t.Error("catch_up should be false")
	}
	if j.BackupSchedule == nil || j.RetentionSchedule == nil {
		t.Error("schedules not parsed")
	}
}

func TestUIIdleTimeout(t *testing.T) {
	for doc, want := range map[string]time.Duration{
		"ui: {idle_timeout: 10m}": 10 * time.Minute,
		"ui: {idle_timeout: 0s}":  0,
		"ui: {}":                  DefaultUIIdleTimeout,
	} {
		cfg, err := Parse([]byte(doc))
		if err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
		if got := cfg.UI.IdleTimeoutOrDefault(); got != want {
			t.Errorf("%s: got %v want %v", doc, got, want)
		}
	}
	if _, err := Parse([]byte("ui: {idle_timeout: -1m}")); err == nil {
		t.Error("negative idle_timeout accepted")
	}
}

func TestLogs(t *testing.T) {
	cfg, err := Parse([]byte("logs: {keep_successful: 0, keep_errors_days: 30}"))
	if err != nil {
		t.Fatal(err)
	}
	if l := cfg.Logs; l.Successful() != 0 || l.ErrorsDays() != 30 || l.ErrorsSizeMB() != 500 {
		t.Errorf("logs = %d, %d, %d", l.Successful(), l.ErrorsDays(), l.ErrorsSizeMB())
	}
	for _, doc := range []string{"keep_successful: -1", "keep_errors_days: 0", "keep_errors_days: 999999", "max_errors_size_mb: 0"} {
		if _, err := Parse([]byte("logs: {" + doc + "}")); err == nil {
			t.Errorf("%s accepted", doc)
		}
	}
}

func TestParseEmpty(t *testing.T) {
	cfg, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Jobs) != 0 || cfg.Notifications.StaleAfter != DefaultStaleAfter {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"unknown field":       "jobs: []\nfoo: 1\n",
		"bad version":         "version: 9\n",
		"no store":            "jobs: [{name: a, paths: [/x], schedule: '* * * * *'}]",
		"no paths":            "jobs: [{name: a, store: s, schedule: '* * * * *'}]",
		"relative path":       "jobs: [{name: a, store: s, paths: [x], schedule: '* * * * *'}]",
		"bad cron":            "jobs: [{name: a, store: s, paths: [/x], schedule: 'nope'}]",
		"bad name":            "jobs: [{name: 'a b', store: s, paths: [/x], schedule: '* * * * *'}]",
		"duplicate":           "jobs: [{name: a, store: s, paths: [/x], schedule: '* * * * *'}, {name: a, store: s, paths: [/x], schedule: '* * * * *'}]",
		"tag with comma":      "jobs: [{name: a, store: s, paths: [/x], tags: ['a,b'], schedule: '* * * * *'}]",
		"retention no policy": "jobs: [{name: a, store: s, paths: [/x], schedule: '* * * * *', retention: {schedule: '@daily'}}]",
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(doc)); err == nil {
				t.Errorf("expected an error for %q", doc)
			}
		})
	}
}

func TestExampleIsValid(t *testing.T) {
	if _, err := Parse([]byte(Example)); err != nil {
		t.Fatal(err)
	}
	// The commented job must also be valid once uncommented.
	var b strings.Builder
	for _, line := range strings.Split(Example, "\n") {
		if line == "jobs: []" {
			continue
		}
		if strings.HasPrefix(line, "# ") && (strings.HasPrefix(line, "# jobs:") || strings.HasPrefix(line, "#  ")) {
			line = line[2:]
		}
		b.WriteString(line + "\n")
	}
	cfg, err := Parse([]byte(b.String()))
	if err != nil {
		t.Fatalf("uncommented example: %v\n%s", err, b.String())
	}
	if len(cfg.Jobs) != 1 {
		t.Fatalf("expected 1 job in uncommented example, got %d", len(cfg.Jobs))
	}
}

func TestWriteExample(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.yml")
	created, err := WriteExample(p)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	created, err = WriteExample(p)
	if err != nil || created {
		t.Fatalf("second call: created=%v err=%v", created, err)
	}
}

func TestSeveralDocumentsRefused(t *testing.T) {
	if _, err := Parse([]byte("version: 1\n---\njobs: []\n")); err == nil || !strings.Contains(err.Error(), "single YAML document") {
		t.Errorf("err = %v", err)
	}
	for _, ok := range []string{"", "---\nversion: 1\n", "version: 1\n...\n"} {
		if _, err := Parse([]byte(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}
