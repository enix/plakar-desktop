package runner

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/plakarcli"
	"github.com/enix/plakar-desktop/internal/state"
)

func TestBackupArgs(t *testing.T) {
	j := config.Job{
		Name:       "home",
		Paths:      []string{"/a", "/b"},
		Ignore:     []string{"node_modules/", "*.tmp"},
		IgnoreFile: "/x/ignore",
		Tags:       []string{"t1", "t2"},
		Check:      true,
	}
	want := []string{"backup", "-no-progress", "-job", "home", "-check", "-tag", "t1,t2",
		"-ignore", "node_modules/", "-ignore", "*.tmp", "-ignore-file", "/x/ignore", "/a", "/b"}
	if got := BackupArgs(j); !reflect.DeepEqual(got, want) {
		t.Errorf("BackupArgs = %q", got)
	}
	j.Retention = &config.Retention{Policy: "weekly"}
	if got := RetentionArgs(j); strings.Join(got, " ") != "prune -job home -policy weekly -apply" {
		t.Errorf("RetentionArgs = %q", got)
	}
}

type events struct {
	mu       sync.Mutex
	started  int
	finished []state.Run
	done     chan struct{}
}

func (e *events) RunStarted(state.Run) { e.mu.Lock(); e.started++; e.mu.Unlock() }
func (e *events) RunFinished(r state.Run) {
	e.mu.Lock()
	e.finished = append(e.finished, r)
	e.mu.Unlock()
	e.done <- struct{}{}
}

func newRunner(t *testing.T, script string) (*Runner, *events, *state.Store) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "plakar")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ev := &events{done: make(chan struct{}, 10)}
	r := New(&plakarcli.Client{Binary: bin}, st, ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return r, ev, st
}

func wait(t *testing.T, ev *events) {
	t.Helper()
	select {
	case <-ev.done:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for run")
	}
}

func TestRunnerStatusMapping(t *testing.T) {
	cases := []struct {
		script string
		want   state.Status
	}{
		{`echo "abcdef12: backup completed without errors in 1s (in: 1 B, out: 2 B)"`, state.StatusSuccess},
		{`echo "abcdef12: KO ✘ /x: denied"; echo "abcdef12: backup completed with 1 error in 1s (in: 1 B, out: 2 B)"`, state.StatusWarning},
		{`echo "plakar: failed to unlock repository" >&2; exit 77`, state.StatusFailure},
	}
	for _, c := range cases {
		r, ev, st := newRunner(t, c.script)
		job := config.Job{Name: "j", Store: "@s", Paths: []string{"/x"}}
		if !r.Enqueue(Task{Job: job, Kind: state.KindBackup, Trigger: state.TriggerManual}) {
			t.Fatal("enqueue refused")
		}
		wait(t, ev)
		run := ev.finished[0]
		if run.Status != c.want {
			t.Errorf("%q: status %s, want %s (%s)", c.script, run.Status, c.want, run.Message)
		}
		if last, ok := st.Last("j", state.KindBackup); !ok || last.ID != run.ID {
			t.Error("run not recorded")
		}
		if _, err := os.Stat(run.LogFile); err != nil {
			t.Errorf("log file missing: %v", err)
		}
		r.Close()
	}
}

func TestRunnerDedupAndSerialize(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "running")
	// Fails if two plakar processes run at the same time on the store.
	r, ev, _ := newRunner(t, `if [ -e `+marker+` ]; then exit 9; fi; touch `+marker+`; sleep 0.3; rm `+marker)
	a := config.Job{Name: "a", Store: "@s", Paths: []string{"/x"}}
	b := config.Job{Name: "b", Store: "@s", Paths: []string{"/x"}}
	if !r.Enqueue(Task{Job: a, Kind: state.KindBackup}) || !r.Enqueue(Task{Job: b, Kind: state.KindBackup}) {
		t.Fatal("enqueue refused")
	}
	if r.Enqueue(Task{Job: a, Kind: state.KindBackup}) {
		t.Error("duplicate task accepted")
	}
	wait(t, ev)
	wait(t, ev)
	for _, run := range ev.finished {
		if run.Status != state.StatusSuccess {
			t.Errorf("%s: %s (exit %d) — runs overlapped?", run.Job, run.Status, run.ExitCode)
		}
	}
	r.Close()
}

func TestRetentionRunsPruneThenMaintenance(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "calls")
	r, ev, _ := newRunner(t, `echo "$@" >> `+logf)
	j := config.Job{Name: "a", Store: "@s", Paths: []string{"/x"}, Retention: &config.Retention{Policy: "p"}}
	r.Enqueue(Task{Job: j, Kind: state.KindRetention})
	wait(t, ev)
	data, _ := os.ReadFile(logf)
	want := "at @s prune -job a -policy p -apply\nat @s maintenance\n"
	if string(data) != want {
		t.Errorf("calls = %q", data)
	}
	r.Close()
}

// TestIntegrationBackup runs a real backup job with plakar on a throwaway store.
func TestIntegrationBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	bin, err := exec.LookPath("plakar")
	if err != nil {
		t.Skip("plakar not installed")
	}
	dir := t.TempDir()
	store, data := filepath.Join(dir, "store"), filepath.Join(dir, "data")
	_ = os.MkdirAll(filepath.Join(data, "node_modules"), 0o700)
	_ = os.WriteFile(filepath.Join(data, "keep.txt"), []byte("keep"), 0o600)
	_ = os.WriteFile(filepath.Join(data, "node_modules", "skip.js"), []byte("skip"), 0o600)
	t.Setenv("PLAKAR_PASSPHRASE", "integration-test")
	client := &plakarcli.Client{Binary: bin, ExtraArgs: []string{"-cachedir", filepath.Join(dir, "cache")}}
	if res, _ := client.Run(t.Context(), client.Args(store, "create"), nil, nil); !res.OK() {
		t.Fatalf("create: %+v", res)
	}
	st, _ := state.Open(filepath.Join(dir, "state"))
	r := New(client, st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	job := config.Job{Name: "it", Store: store, Paths: []string{data}, Ignore: []string{"node_modules/"}, Tags: []string{"test"}}
	run := r.RunNow(Task{Job: job, Kind: state.KindBackup, Trigger: state.TriggerManual})
	if run.Status != state.StatusSuccess || run.SnapshotID == "" {
		t.Fatalf("run = %+v", run)
	}
	out, _, _ := client.Output(t.Context(), client.Args(store, "ls", "-recursive", run.SnapshotID))
	if !strings.Contains(out, "keep.txt") || strings.Contains(out, "skip.js") {
		t.Errorf("unexpected snapshot content:\n%s", out)
	}
}

// Enqueue must not start a second drain on a queue that has just become empty.
func TestEnqueueWhileQueueEmpties(t *testing.T) {
	st, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A binary that does not exist makes runs very short.
	r := New(&plakarcli.Client{Binary: "/nonexistent/plakar"}, st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	job := config.Job{Name: "a", Store: "@s", Paths: []string{"/x"}}
	accepted := 0
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); {
		if r.Enqueue(Task{Job: job, Kind: state.KindBackup}) {
			accepted++
		}
	}
	for pending := true; pending; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		pending = len(r.pending) > 0
		r.mu.Unlock()
	}
	r.Close()
	if got := len(st.Runs("")); got != accepted {
		t.Errorf("%d runs for %d accepted tasks", got, accepted)
	}
}

func TestCloseDropsQueuedTasks(t *testing.T) {
	r, ev, st := newRunner(t, `exec sleep 10`)
	var dropped []string
	task := func(name string) Task {
		return Task{Job: config.Job{Name: name, Store: "@s", Paths: []string{"/x"}}, Kind: state.KindBackup,
			Dropped: func() { dropped = append(dropped, name) }}
	}
	r.Enqueue(task("a"))
	for len(r.Running()) == 0 {
		time.Sleep(time.Millisecond)
	}
	r.Enqueue(task("b"))
	r.Close()
	if r.Enqueue(task("c")) {
		t.Error("task accepted after Close")
	}
	if len(ev.finished) != 1 || len(st.Runs("")) != 1 || strings.Join(dropped, " ") != "b c" {
		t.Errorf("finished = %v, dropped = %q", ev.finished, dropped)
	}
}

func TestQueuedTaskUsesCurrentSettings(t *testing.T) {
	r, ev, _ := newRunner(t, "sleep 0.5\n")
	var mu sync.Mutex
	current := map[string]config.Job{}
	r.Current = func(task Task) (Task, bool) {
		mu.Lock()
		defer mu.Unlock()
		j, ok := current[task.Job.Name]
		task.Job = j
		return task, ok
	}
	job := func(name, store, policy string) config.Job {
		return config.Job{Name: name, Store: store, Paths: []string{"/x"}, Retention: &config.Retention{Policy: policy}}
	}
	current["first"] = job("first", "@s", "p")
	for _, name := range []string{"first", "deleted", "changed", "moved"} {
		r.Enqueue(Task{Job: job(name, "@s", "old"), Kind: state.KindRetention})
	}
	mu.Lock()
	current["changed"] = job("changed", "@s", "new")
	current["moved"] = job("moved", "@other", "new")
	mu.Unlock()
	for range 3 {
		wait(t, ev)
	}
	r.Close()
	stores := map[string]string{}
	for _, run := range ev.finished {
		stores[run.Job] = run.Store
		log, _ := os.ReadFile(run.LogFile)
		if run.Job != "first" && !strings.Contains(string(log), "-policy new") {
			t.Errorf("%s ran with old settings:\n%s", run.Job, log)
		}
	}
	if want := map[string]string{"first": "@s", "changed": "@s", "moved": "@other"}; !reflect.DeepEqual(stores, want) {
		t.Errorf("runs = %v, want %v", stores, want)
	}
}

func TestPruneErrorsKeptAfterMaintenance(t *testing.T) {
	r, _, _ := newRunner(t, `case "$*" in *prune*) echo "9cd2e238: prune completed with 2 errors in 6ms (in: 0 B, out: 0 B)";; esac
`)
	run := r.RunNow(Task{Job: config.Job{Name: "j", Store: "@s", Retention: &config.Retention{Policy: "p"}}, Kind: state.KindRetention})
	if run.Status != state.StatusWarning {
		log, _ := os.ReadFile(run.LogFile)
		t.Errorf("status = %s\n%s", run.Status, log)
	}
}
