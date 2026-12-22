package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const editable = `# My laptop
version: 1

notifications:
  stale_after: 24h # one day

jobs:
  # Documents, every hour
  - name: home
    store: mystore
    paths:
      - ~/Documents # important
      - ~/Projects
    ignore: [node_modules/, .cache/]
    schedule: "0 * * * *" # hourly
    retention:
      policy: weekly # see plakar policy show
      schedule: "@weekly"

  # Pictures
  - name: photos
    store: "@nas"
    paths: [~/Pictures]
    schedule: "@daily"
`

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func content(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustRead(t *testing.T, p string) *Snapshot {
	t.Helper()
	s, err := Read(p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustEdit(t *testing.T, p string, fn func(*Editor) error) {
	t.Helper()
	rev, err := Edit(p, mustRead(t, p).Revision, fn)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, p).Revision; got != rev {
		t.Errorf("returned revision %s, file is at %s", rev, got)
	}
}

var newJob = Job{Name: "new", Store: "@s", Paths: []string{"~/x"}, Schedule: "* * * * *", Tags: []string{"true"}}

func TestUpdateJobKeepsTheRest(t *testing.T) {
	p := writeConfig(t, editable)
	j := mustRead(t, p).Config.Jobs[0]
	if j.Paths[0] != "~/Documents" {
		t.Fatalf("Read must not expand paths, got %q", j.Paths[0])
	}
	off := false
	j.Label = "Home: folder"
	j.Enabled = &off
	j.Schedule = "0 12 * * *"
	j.Paths = []string{"~/Documents", "~/Music"}
	j.Retention = &Retention{Policy: "monthly", Schedule: "@weekly"}
	mustEdit(t, p, func(e *Editor) error { return e.UpdateJob(j) })

	want := strings.NewReplacer(
		`"0 * * * *" # hourly`, `0 12 * * * # hourly`,
		"~/Projects", "~/Music",
		"policy: weekly", "policy: monthly",
		"- name: home\n", "- name: home\n    label: 'Home: folder'\n    enabled: false\n",
	).Replace(editable)
	if got := content(t, p); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestNoOpEditIsIdentical(t *testing.T) {
	p := writeConfig(t, editable)
	mustEdit(t, p, func(e *Editor) error { return nil })
	if got := content(t, p); got != editable {
		t.Errorf("no-op edit changed the file:\n%s", got)
	}
}

func TestAddAndDeleteJob(t *testing.T) {
	for name, doc := range map[string]string{
		"existing jobs": editable,
		"example":       Example,
		"empty":         "",
		"null jobs":     "version: 1\njobs:\n",
		"only comments": "# nothing yet\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := writeConfig(t, doc)
			before := len(mustRead(t, p).Config.Jobs)
			mustEdit(t, p, func(e *Editor) error { return e.AddJob(newJob) })
			out := content(t, p)
			cfg, err := Load(p)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if len(cfg.Jobs) != before+1 || cfg.Jobs[before].Tags[0] != "true" {
				t.Errorf("unexpected jobs in:\n%s", out)
			}
			for _, l := range strings.Split(doc, "\n") {
				if i := strings.Index(l, "#"); i >= 0 && !strings.Contains(out, l[i:]) {
					t.Errorf("comment %q lost in:\n%s", l[i:], out)
				}
			}
			mustEdit(t, p, func(e *Editor) error { return e.DeleteJob("new") })
			if got := len(mustRead(t, p).Config.Jobs); got != before {
				t.Errorf("%d jobs after deletion, want %d", got, before)
			}
		})
	}
}

func TestEditErrorsLeaveTheFileUntouched(t *testing.T) {
	shared := "jobs:\n  - &a {name: a, store: s, paths: [/x], schedule: '@daily'}\n  - {<<: *a, name: b}\n"
	cases := []struct {
		name, doc string
		fn        func(*Editor) error
		is        error
		field     string
	}{
		{"unknown job", editable, func(e *Editor) error { return e.DeleteJob("nope") }, ErrJobNotFound, ""},
		{"duplicate", editable, func(e *Editor) error { j := newJob; j.Name = "home"; return e.AddJob(j) }, nil, "name"},
		{"bad schedule", editable, func(e *Editor) error { j := newJob; j.Schedule = "x"; return e.AddJob(j) }, nil, "schedule"},
		{"shared values", shared, func(e *Editor) error { j := e.jobs[0]; j.Store = "other"; return e.UpdateJob(j) }, ErrNotEditable, ""},
		{"removed anchor", shared, func(e *Editor) error { return e.DeleteJob("a") }, ErrNotEditable, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := writeConfig(t, c.doc)
			_, err := Edit(p, mustRead(t, p).Revision, c.fn)
			if c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("err = %v, want %v", err, c.is)
			}
			if c.field != "" {
				var fe FieldErrors
				if !errors.As(err, &fe) || len(fe) != 1 || fe[0].Field != c.field {
					t.Errorf("err = %#v, want an error on %s", err, c.field)
				}
			}
			if content(t, p) != c.doc {
				t.Error("file modified")
			}
		})
	}
}

func TestEditConflict(t *testing.T) {
	p := writeConfig(t, editable)
	rev := mustRead(t, p).Revision
	changed := editable + "# edited by hand\n"
	if err := os.WriteFile(p, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Edit(p, rev, func(e *Editor) error { return e.DeleteJob("home") }); !errors.Is(err, ErrConflict) {
		t.Errorf("err = %v, want ErrConflict", err)
	}
	if content(t, p) != changed {
		t.Error("external change overwritten")
	}
}

func TestInvalidJobCanBeFixed(t *testing.T) {
	p := writeConfig(t, "jobs:\n  - name: a\n    store: s\n    paths: []\n    schedule: nope\n")
	j := mustRead(t, p).Config.Jobs[0]
	var fe FieldErrors
	if err := j.Validated(); !errors.As(err, &fe) || len(fe) != 2 {
		t.Errorf("expected errors on paths and schedule, got %v", err)
	}
	j.Paths, j.Schedule = []string{"/x"}, "@daily"
	mustEdit(t, p, func(e *Editor) error { return e.UpdateJob(j) })
	if _, err := Load(p); err != nil {
		t.Error(err)
	}
}

func TestBlankLinesInBlockScalar(t *testing.T) {
	p := writeConfig(t, "jobs:\n  - name: a\n    store: s\n    paths: [/x]\n    schedule: '@daily'\n    ignore:\n      - |\n        one\n\n        two\n")
	mustEdit(t, p, func(e *Editor) error { return e.AddJob(newJob) })
	if got := mustRead(t, p).Config.Jobs[0].Ignore[0]; got != "one\n\ntwo\n" {
		t.Errorf("block scalar changed: %q", got)
	}
}

func TestEditFollowsSymlinkAndKeepsMode(t *testing.T) {
	target := writeConfig(t, editable)
	if err := os.Chmod(target, 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "config.yml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	mustEdit(t, link, func(e *Editor) error { return e.DeleteJob("photos") })
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("symbolic link replaced by a file")
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
	if len(mustRead(t, target).Config.Jobs) != 1 {
		t.Error("target not edited")
	}
}

func TestUpdateSettings(t *testing.T) {
	p := writeConfig(t, editable)
	days, idle, off := 30, time.Duration(0), false
	mustEdit(t, p, func(e *Editor) error {
		s := e.Settings()
		s.Notifications.StaleAfter = 48 * time.Hour
		s.Notifications.OnFailure = &off
		s.UI.IdleTimeout = &idle
		s.Logs.KeepErrorsDays = &days
		return e.UpdateSettings(s)
	})
	out := content(t, p)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Notifications.StaleAfter != 48*time.Hour || cfg.Notifications.NotifyOnFailure() || cfg.UI.IdleTimeoutOrDefault() != 0 || cfg.Logs.ErrorsDays() != 30 {
		t.Errorf("settings not applied:\n%s", out)
	}
	if !strings.Contains(out, "stale_after: 48h # one day") || strings.Contains(out, "keep_successful") || strings.Contains(out, "plakar:") {
		t.Errorf("unexpected file:\n%s", out)
	}
	if out[strings.Index(out, "jobs:"):] != editable[strings.Index(editable, "jobs:"):] {
		t.Errorf("jobs changed:\n%s", out)
	}

	bad := -1
	_, err = Edit(p, mustRead(t, p).Revision, func(e *Editor) error {
		s := e.Settings()
		s.Logs.KeepSuccessful = &bad
		return e.UpdateSettings(s)
	})
	var fe FieldErrors
	if !errors.As(err, &fe) || fe[0].Field != "logs.keep_successful" || content(t, p) != out {
		t.Errorf("err = %v", err)
	}
}

func TestUpdateSettingsOfExample(t *testing.T) {
	p := writeConfig(t, Example)
	mustEdit(t, p, func(e *Editor) error {
		s := e.Settings()
		s.Notifications.OnSuccess = true
		s.Plakar.ExtraArgs = []string{"-concurrency", "4"}
		return e.UpdateSettings(s)
	})
	mustEdit(t, p, func(e *Editor) error {
		s := e.Settings()
		s.Notifications.OnSuccess = false
		s.Plakar.ExtraArgs = nil
		return e.UpdateSettings(s)
	})
	if out := content(t, p); !strings.Contains(out, "on_success: false") {
		t.Errorf("key removed instead of set to false:\n%s", out)
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "0s", 72 * time.Hour: "72h", 30 * time.Minute: "30m", 90 * time.Minute: "1h30m", 10 * time.Second: "10s", time.Hour + 10*time.Second: "1h0m10s"} {
		if got := formatDuration(&d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
