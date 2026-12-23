package scheduler

import (
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/runner"
	"github.com/enix/plakar-desktop/internal/state"
)

type fakeRunner struct {
	tasks []runner.Task
	busy  bool
}

func (f *fakeRunner) Enqueue(t runner.Task) bool {
	if f.busy {
		return false
	}
	f.tasks = append(f.tasks, t)
	return true
}

func newSched(t *testing.T, cfgYAML string) (*Scheduler, *fakeRunner, *state.Store, []config.Job) {
	t.Helper()
	cfg, err := config.Parse([]byte(cfgYAML))
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{}
	s := New(st, fr, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetJobs(cfg.Jobs)
	return s, fr, st, cfg.Jobs
}

const hourly = `
jobs:
  - name: home
    store: s
    paths: [/x]
    schedule: "0 * * * *"
`

var t0 = time.Date(2026, 12, 22, 10, 30, 0, 0, time.Local)

// run simulates the app running continuously from "from" to "to", polling every tick.
func run(s *Scheduler, from, to time.Time) {
	for now := from; !now.After(to); now = now.Add(s.Tick) {
		s.Poll(now)
	}
	s.Poll(to)
}

func TestNewJobWaitsForSchedule(t *testing.T) {
	s, fr, _, _ := newSched(t, hourly)
	s.Start(t0)
	run(s, t0, t0.Add(29*time.Minute)) // until 10:59
	if len(fr.tasks) != 0 {
		t.Fatalf("new job ran immediately: %+v", fr.tasks)
	}
	run(s, t0.Add(29*time.Minute), time.Date(2026, 12, 22, 11, 0, 10, 0, time.Local))
	if len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerSchedule || fr.tasks[0].Kind != state.KindBackup {
		t.Fatalf("expected one scheduled backup, got %+v", fr.tasks)
	}
	// Same occurrence is not triggered twice.
	run(s, time.Date(2026, 12, 22, 11, 0, 10, 0, time.Local), time.Date(2026, 12, 22, 11, 5, 0, 0, time.Local))
	if len(fr.tasks) != 1 {
		t.Fatalf("triggered twice: %+v", fr.tasks)
	}
}

func TestCatchUpAfterDowntime(t *testing.T) {
	s, fr, st, _ := newSched(t, hourly)
	// Last scheduled yesterday; app starts now.
	if err := st.SetMark("home/backup", t0.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	s.Start(t0)
	run(s, t0, t0.Add(90*time.Second)) // within grace
	if len(fr.tasks) != 0 {
		t.Fatal("ran during grace period")
	}
	run(s, t0.Add(90*time.Second), t0.Add(2*time.Minute+time.Second))
	if len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerCatchUp {
		t.Fatalf("expected one catch-up, got %+v", fr.tasks)
	}
	// Only once, not once per missed occurrence.
	run(s, t0.Add(2*time.Minute+time.Second), t0.Add(10*time.Minute))
	if len(fr.tasks) != 1 {
		t.Fatalf("caught up more than once: %+v", fr.tasks)
	}
}

func TestCatchUpDisabled(t *testing.T) {
	s, fr, st, _ := newSched(t, `
jobs:
  - name: home
    store: s
    paths: [/x]
    schedule: "0 * * * *"
    catch_up: false
`)
	_ = st.SetMark("home/backup", t0.Add(-24*time.Hour))
	s.Start(t0)
	run(s, t0, t0.Add(5*time.Minute))
	if len(fr.tasks) != 0 {
		t.Fatalf("missed run should be skipped: %+v", fr.tasks)
	}
	run(s, t0.Add(5*time.Minute), time.Date(2026, 12, 22, 11, 0, 5, 0, time.Local))
	if len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerSchedule {
		t.Fatalf("next occurrence should run: %+v", fr.tasks)
	}
}

func TestResumeFromSleepGrace(t *testing.T) {
	s, fr, _, _ := newSched(t, hourly)
	s.Start(t0)
	run(s, t0, t0.Add(3*time.Minute))
	// Machine sleeps from 10:33 to 12:15: a tick gap, then grace applies.
	wake := time.Date(2026, 12, 22, 12, 15, 0, 0, time.Local)
	s.Poll(wake)
	if len(fr.tasks) != 0 {
		t.Fatal("ran right after resume")
	}
	run(s, wake, wake.Add(2*time.Minute+time.Second))
	if len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerCatchUp {
		t.Fatalf("expected catch-up after resume, got %+v", fr.tasks)
	}
}

func TestPause(t *testing.T) {
	s, fr, st, _ := newSched(t, hourly)
	s.Start(t0)
	_ = st.SetPausedUntil(time.Date(2026, 12, 22, 13, 0, 0, 0, time.Local))
	resume := time.Date(2026, 12, 22, 12, 30, 0, 0, time.Local)
	run(s, t0, resume)
	if len(fr.tasks) != 0 {
		t.Fatalf("ran while paused: %+v", fr.tasks)
	}
	_ = st.SetPausedUntil(time.Time{})
	s.Poll(resume.Add(10 * time.Second))
	if len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerCatchUp {
		t.Fatalf("expected catch-up after pause, got %+v", fr.tasks)
	}
}

func TestRetentionScheduled(t *testing.T) {
	s, fr, _, _ := newSched(t, `
jobs:
  - name: home
    store: s
    paths: [/x]
    schedule: "0 0 1 1 *"
    retention:
      policy: weekly
      schedule: "0 11 * * *"
`)
	s.Start(t0)
	run(s, t0, time.Date(2026, 12, 22, 11, 0, 5, 0, time.Local))
	if len(fr.tasks) != 1 || fr.tasks[0].Kind != state.KindRetention {
		t.Fatalf("expected retention task, got %+v", fr.tasks)
	}
}

func TestNext(t *testing.T) {
	s, _, st, jobs := newSched(t, hourly)
	_ = st.SetMark("home/backup", t0)
	if got := s.Next(jobs[0], state.KindBackup, t0); !got.Equal(time.Date(2026, 12, 22, 11, 0, 0, 0, time.Local)) {
		t.Errorf("Next = %v", got)
	}
}

func TestJobAddedLongAfterStartWaitsForSchedule(t *testing.T) {
	s, fr, _, jobs := newSched(t, hourly)
	s.SetJobs(nil)
	s.Start(t0)
	added := t0.Add(5 * time.Hour) // 15:30
	run(s, t0, added)
	s.SetJobs(jobs)
	run(s, added, added.Add(20*time.Minute))
	if len(fr.tasks) != 0 {
		t.Fatalf("job added at runtime ran immediately: %+v", fr.tasks)
	}
	run(s, added.Add(20*time.Minute), added.Add(31*time.Minute))
	if len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerSchedule {
		t.Fatalf("expected one scheduled backup, got %+v", fr.tasks)
	}
}

func TestDisabledJob(t *testing.T) {
	s, fr, _, jobs := newSched(t, hourly)
	off := append([]config.Job(nil), jobs...)
	no := false
	off[0].Enabled = &no
	s.SetJobs(off)
	s.Start(t0)
	end := t0.Add(5 * time.Hour) // 15:30
	run(s, t0, end)
	if len(fr.tasks) != 0 {
		t.Fatalf("disabled job ran: %+v", fr.tasks)
	}
	if next := s.Next(off[0], state.KindBackup, end); !next.IsZero() {
		t.Errorf("disabled job has a next run: %v", next)
	}
	s.SetJobs(jobs)
	run(s, end, end.Add(20*time.Minute))
	if len(fr.tasks) != 0 {
		t.Fatalf("enabling the job caught up runs missed while disabled: %+v", fr.tasks)
	}
	run(s, end.Add(20*time.Minute), end.Add(31*time.Minute))
	if len(fr.tasks) != 1 {
		t.Fatalf("expected one backup once enabled, got %+v", fr.tasks)
	}
}

func TestChangedScheduleCountsFromNow(t *testing.T) {
	s, fr, _, jobs := newSched(t, hourly)
	s.Start(t0)
	run(s, t0, t0.Add(time.Hour)) // 11:30, ran at 11:00
	fr.tasks = nil
	other, err := config.Parse([]byte("jobs: [{name: home, store: s, paths: [/x], schedule: '15 * * * *'}]"))
	if err != nil {
		t.Fatal(err)
	}
	// 11:15 is after the last run, but before the change.
	s.SetJobs(other.Jobs)
	run(s, t0.Add(time.Hour), t0.Add(100*time.Minute)) // 12:10
	if len(fr.tasks) != 0 {
		t.Fatalf("changed schedule ran immediately: %+v", fr.tasks)
	}
	// Reloading the same schedule keeps missed runs.
	s.SetJobs(other.Jobs)
	s.Poll(t0.Add(3 * time.Hour))
	run(s, t0.Add(3*time.Hour), t0.Add(3*time.Hour+s.Grace))
	if len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerCatchUp {
		t.Fatalf("expected a catch-up, got %+v", fr.tasks)
	}
	// A job removed, then added again, is a new job.
	fr.tasks = nil
	s.SetJobs(nil)
	run(s, t0.Add(3*time.Hour+s.Grace), t0.Add(5*time.Hour))
	s.SetJobs(jobs)
	run(s, t0.Add(5*time.Hour), t0.Add(5*time.Hour+10*time.Minute))
	if len(fr.tasks) != 0 {
		t.Fatalf("job added again ran immediately: %+v", fr.tasks)
	}
}

func TestHold(t *testing.T) {
	for _, catchUp := range []bool{true, false} {
		s, fr, _, _ := newSched(t, hourly+fmt.Sprintf("    catch_up: %v\n", catchUp))
		reason, checks := "on battery", 0
		s.Hold = func() string { checks++; return reason }
		s.Start(t0)
		run(s, t0, t0.Add(20*time.Minute))
		if checks != 0 {
			t.Errorf("conditions checked %d times although nothing is due", checks)
		}
		run(s, t0.Add(20*time.Minute), t0.Add(70*time.Minute)) // 11:40
		if len(fr.tasks) != 0 {
			t.Fatalf("ran while on hold: %+v", fr.tasks)
		}
		reason = ""
		run(s, t0.Add(70*time.Minute), t0.Add(80*time.Minute)) // 11:50
		if catchUp && (len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerCatchUp) || !catchUp && len(fr.tasks) != 0 {
			t.Errorf("catch_up=%v: %+v", catchUp, fr.tasks)
		}
	}
}

func TestImpossibleScheduleNeverRuns(t *testing.T) {
	s, fr, _, jobs := newSched(t, "jobs: [{name: home, store: s, paths: [/x], schedule: '0 0 30 2 *'}]")
	s.Start(t0)
	run(s, t0, t0.Add(10*time.Minute))
	if len(fr.tasks) != 0 {
		t.Fatalf("ran %d times", len(fr.tasks))
	}
	if next := s.Next(jobs[0], state.KindBackup, t0); !next.IsZero() {
		t.Errorf("Next = %v", next)
	}
}

func TestMarkInTheFuture(t *testing.T) {
	s, fr, st, _ := newSched(t, hourly)
	_ = st.SetMark("home/backup", t0.AddDate(3, 0, 0)) // set while the clock was wrong
	s.Start(t0)
	run(s, t0, t0.Add(31*time.Minute))
	if len(fr.tasks) != 1 || fr.tasks[0].Trigger != state.TriggerSchedule {
		t.Fatalf("expected one scheduled backup, got %+v", fr.tasks)
	}
}

func TestDroppedRunIsStillDue(t *testing.T) {
	s, fr, st, _ := newSched(t, hourly)
	s.Start(t0)
	run(s, t0, t0.Add(31*time.Minute))
	if len(fr.tasks) != 1 {
		t.Fatalf("tasks = %+v", fr.tasks)
	}
	fr.tasks[0].Dropped()
	if got := st.Mark("home/backup"); !got.Equal(t0) {
		t.Errorf("mark = %v, want %v", got, t0)
	}
}
