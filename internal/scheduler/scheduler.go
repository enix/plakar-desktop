// Package scheduler triggers job operations from their cron schedules.
//
// The scheduler polls on a short tick instead of arming one timer per job: this makes it
// robust to suspend/resume and clock changes. For each job operation it persists the time
// it was last scheduled (a "mark"); an operation is due when the next cron occurrence after
// the mark is in the past. If that occurrence was missed (the machine was off or asleep, or
// the scheduler was paused) the operation is either caught up once or skipped, depending
// on the job's catch_up setting.
package scheduler

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/runner"
	"github.com/enix/plakar-desktop/internal/state"
)

// Enqueuer accepts tasks; implemented by *runner.Runner.
type Enqueuer interface {
	Enqueue(t runner.Task) bool
}

// Scheduler triggers jobs.
type Scheduler struct {
	state  *state.Store
	runner Enqueuer
	log    *slog.Logger

	// Tick is the polling period, Grace the delay after startup or resume before
	// anything runs.
	Tick  time.Duration
	Grace time.Duration

	mu         sync.Mutex
	jobs       []config.Job
	lastTick   time.Time
	graceUntil time.Time
}

// New creates a scheduler; call SetJobs then Run.
func New(st *state.Store, r Enqueuer, log *slog.Logger) *Scheduler {
	return &Scheduler{state: st, runner: r, log: log, Tick: 30 * time.Second, Grace: 2 * time.Minute}
}

// SetJobs replaces the scheduled jobs (configuration reload). Operations whose schedule
// changed count from now: a new schedule must not look like a missed run.
func (s *Scheduler) SetJobs(jobs []config.Job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := map[string]string{}
	for _, j := range jobs {
		now[markName(j.Name, state.KindBackup)] = j.Schedule
		if j.Retention != nil {
			now[markName(j.Name, state.KindRetention)] = j.Retention.Schedule
		}
	}
	forget := func(job string, kind state.Kind, schedule string) {
		if name := markName(job, kind); now[name] != schedule {
			s.setMark(name, time.Time{})
		}
	}
	for _, j := range s.jobs {
		forget(j.Name, state.KindBackup, j.Schedule)
		if j.Retention != nil {
			forget(j.Name, state.KindRetention, j.Retention.Schedule)
		}
	}
	s.jobs = append([]config.Job(nil), jobs...)
}

// Run polls until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	s.Start(time.Now())
	t := time.NewTicker(s.Tick)
	defer t.Stop()
	s.Poll(time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.Poll(now)
		}
	}
}

// Start initializes the scheduler clock; Run calls it.
func (s *Scheduler) Start(now time.Time) {
	now = now.Round(0)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastTick = now
	s.graceUntil = now.Add(s.Grace)
}

// Poll evaluates every job at time now.
func (s *Scheduler) Poll(now time.Time) {
	now = now.Round(0) // wall clock: the monotonic clock stops during suspend
	s.mu.Lock()
	if now.Sub(s.lastTick) > 3*s.Tick {
		s.log.Info("clock jump or resume from sleep detected", "gap", now.Sub(s.lastTick).Round(time.Second))
		s.graceUntil = now.Add(s.Grace)
	}
	s.lastTick = now
	jobs := s.jobs
	graceUntil := s.graceUntil
	s.mu.Unlock()

	paused := now.Before(s.state.PausedUntil())
	for _, j := range jobs {
		s.evaluate(j, state.KindBackup, j.BackupSchedule, now, graceUntil, paused)
		if j.Retention != nil {
			s.evaluate(j, state.KindRetention, j.RetentionSchedule, now, graceUntil, paused)
		}
	}
}

func markName(job string, kind state.Kind) string { return job + "/" + string(kind) }

func (s *Scheduler) evaluate(j config.Job, kind state.Kind, sched cron.Schedule, now, graceUntil time.Time, paused bool) {
	if sched == nil {
		return
	}
	name := markName(j.Name, kind)
	base := s.state.Mark(name)
	if base.IsZero() {
		// New job: start counting from now, do not run immediately. The job may have been
		// added long after the scheduler started.
		base = now
		s.setMark(name, base)
	}
	next := sched.Next(base)
	if !j.IsEnabled() {
		// Forget occurrences missed while disabled: enabling the job is not a catch-up.
		if !now.Before(next) {
			s.setMark(name, now)
		}
		return
	}
	if now.Before(next) || paused || now.Before(graceUntil) {
		return
	}
	trigger := state.TriggerSchedule
	if now.Sub(next) > 2*s.Tick {
		if !j.CatchUpEnabled() {
			s.log.Info("missed run skipped (catch_up disabled)", "job", j.Name, "kind", kind, "scheduled", next)
			s.setMark(name, now)
			return
		}
		trigger = state.TriggerCatchUp
	}
	if !s.runner.Enqueue(runner.Task{Job: j, Kind: kind, Trigger: trigger}) {
		s.log.Info("run already queued or in progress", "job", j.Name, "kind", kind)
	}
	s.setMark(name, now)
}

func (s *Scheduler) setMark(name string, t time.Time) {
	if err := s.state.SetMark(name, t); err != nil {
		s.log.Error("cannot persist scheduler state", "err", err)
	}
}

// Next returns the next time a job operation will be triggered (ignoring pause and grace).
func (s *Scheduler) Next(j config.Job, kind state.Kind, now time.Time) time.Time {
	sched := j.BackupSchedule
	if kind == state.KindRetention {
		sched = j.RetentionSchedule
	}
	if sched == nil || !j.IsEnabled() {
		return time.Time{}
	}
	base := s.state.Mark(markName(j.Name, kind))
	if base.IsZero() {
		base = now
	}
	next := sched.Next(base)
	if next.Before(now) {
		return now // due (catch-up pending)
	}
	return next
}
