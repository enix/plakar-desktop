// Package runner executes job operations (backup, retention) with plakar, one at a time
// per store, and records the results.
package runner

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/plakarcli"
	"github.com/enix/plakar-desktop/internal/state"
)

// Task is a requested operation on a job.
type Task struct {
	Job     config.Job
	Kind    state.Kind
	Trigger state.Trigger
	// Dropped, if set, is called when the runner closes before the task has started.
	Dropped func()
}

func (t Task) drop() {
	if t.Dropped != nil {
		t.Dropped()
	}
}

func (t Task) key() string { return t.Job.Name + "/" + string(t.Kind) }

// Events receives run lifecycle notifications. Callbacks run on runner goroutines.
type Events interface {
	RunStarted(r state.Run)
	RunFinished(r state.Run)
}

// Runner serializes tasks per store.
type Runner struct {
	client *plakarcli.Client
	state  *state.Store
	events Events
	log    *slog.Logger
	// Current, if set before the first task, is called when a queued task is about to start.
	// It returns the task with the current settings of its job, or false if it must no
	// longer run.
	Current func(Task) (Task, bool)

	mu      sync.Mutex
	queues  map[string]*storeQueue
	pending map[string]bool // task keys queued or running
	running map[string]runningTask
	closed  bool
	wg      sync.WaitGroup
}

type runningTask struct {
	run    state.Run
	cancel context.CancelFunc
}

type storeQueue struct {
	tasks []Task
}

// New creates a runner.
func New(client *plakarcli.Client, st *state.Store, events Events, log *slog.Logger) *Runner {
	return &Runner{
		client:  client,
		state:   st,
		events:  events,
		log:     log,
		queues:  map[string]*storeQueue{},
		pending: map[string]bool{},
		running: map[string]runningTask{},
	}
}

// SetClient replaces the plakar client used for subsequent tasks (config reload).
func (r *Runner) SetClient(c *plakarcli.Client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.client = c
}

// Enqueue schedules a task. It returns false if the same task is already queued or
// running, or if the runner is closed.
func (r *Runner) Enqueue(t Task) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		t.drop()
		return false
	}
	if r.pending[t.key()] {
		return false
	}
	r.pending[t.key()] = true
	q, ok := r.queues[t.Job.Store]
	if !ok {
		q = &storeQueue{}
		r.queues[t.Job.Store] = q
	}
	q.tasks = append(q.tasks, t)
	if len(q.tasks) == 1 {
		r.wg.Add(1)
		go r.drain(t.Job.Store, q)
	}
	return true
}

func (r *Runner) drain(store string, q *storeQueue) {
	defer r.wg.Done()
	for {
		r.mu.Lock()
		t := q.tasks[0] // never empty: see below
		r.mu.Unlock()

		// The configuration may have changed while the task was waiting.
		valid := true
		if r.Current != nil {
			t, valid = r.Current(t)
		}
		moved := valid && t.Job.Store != store
		switch {
		case !valid:
			r.log.Info("queued run skipped: the job was deleted or disabled", "job", t.Job.Name, "kind", t.Kind)
		case !moved:
			r.execute(t)
		}

		r.mu.Lock()
		q.tasks = q.tasks[1:]
		delete(r.pending, t.key())
		// Without releasing the lock in between: Enqueue would start a second drain on an
		// empty queue that is still registered.
		if len(q.tasks) == 0 {
			delete(r.queues, store)
		}
		empty := len(q.tasks) == 0
		r.mu.Unlock()
		if moved {
			r.Enqueue(t) // in the queue of its new store
		}
		if empty {
			return
		}
	}
}

// Running returns the runs currently in progress.
func (r *Runner) Running() []state.Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]state.Run, 0, len(r.running))
	for _, rt := range r.running {
		out = append(out, rt.run)
	}
	return out
}

// IsRunning reports whether a job has an operation in progress.
func (r *Runner) IsRunning(job string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rt := range r.running {
		if rt.run.Job == job {
			return true
		}
	}
	return false
}

// CancelAll cancels running tasks and drops queued ones.
func (r *Runner) CancelAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.queues {
		if len(q.tasks) > 1 {
			for _, t := range q.tasks[1:] {
				delete(r.pending, t.key())
				t.drop()
			}
			q.tasks = q.tasks[:1]
		}
	}
	for _, rt := range r.running {
		rt.cancel()
	}
}

// Close cancels everything and waits for running plakar processes to exit.
func (r *Runner) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.CancelAll()
	r.wg.Wait()
}

// RunNow executes a task synchronously (one-shot mode, no queue).
func (r *Runner) RunNow(t Task) state.Run {
	return r.execute(t)
}

func (r *Runner) execute(t Task) state.Run {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	run := r.state.NewRun(t.Job.Name, t.Job.Store, t.Kind, t.Trigger)
	r.mu.Lock()
	if r.closed { // checked here: Close cancels the runs registered below
		r.mu.Unlock()
		t.drop()
		return state.Run{}
	}
	client := r.client
	r.running[t.key()] = runningTask{run: run, cancel: cancel}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.running, t.key())
		r.mu.Unlock()
	}()

	if r.events != nil {
		r.events.RunStarted(run)
	}
	r.log.Info("run started", "job", run.Job, "store", run.Store, "kind", run.Kind, "trigger", run.Trigger, "id", run.ID)

	var out io.Writer
	logf, err := os.OpenFile(run.LogFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		r.log.Error("cannot create run log", "err", err)
		logf = nil
	} else {
		out = logf
	}

	var steps [][]string
	switch t.Kind {
	case state.KindBackup:
		steps = [][]string{client.Args(t.Job.Store, BackupArgs(t.Job)...)}
	case state.KindRetention:
		steps = [][]string{
			client.Args(t.Job.Store, RetentionArgs(t.Job)...),
			client.Args(t.Job.Store, "maintenance"),
		}
	}

	var res plakarcli.Result
	for _, args := range steps {
		if logf != nil {
			fmt.Fprintf(logf, "$ %s %s\n", client.BinaryPath(), strings.Join(args, " "))
		}
		prev := res
		res, err = client.Run(ctx, args, out, nil)
		// Do not lose the errors of prune when maintenance succeeds.
		res.PathErrors += prev.PathErrors
		if res.Summary == nil {
			res.Summary = prev.Summary
		}
		if err != nil || !res.OK() {
			break
		}
	}
	if logf != nil {
		fmt.Fprintf(logf, "# exit code %d\n", res.ExitCode)
		logf.Close()
	}

	run.End = time.Now()
	run.ExitCode = res.ExitCode
	run.PathErrors = res.PathErrors
	run.Message = res.Message()
	if res.Summary != nil {
		run.SnapshotID = res.Summary.SnapshotID
		run.BytesIn = res.Summary.In
		run.BytesOut = res.Summary.Out
	}
	switch {
	case !res.OK():
		run.Status = state.StatusFailure
	case res.PathErrors > 0 || (res.Summary != nil && res.Summary.Errors > 0):
		run.Status = state.StatusWarning
	default:
		run.Status = state.StatusSuccess
	}

	if err := r.state.Record(run); err != nil {
		r.log.Error("cannot record run", "err", err)
	}
	r.log.Info("run finished", "job", run.Job, "kind", run.Kind, "status", run.Status, "exit_code", run.ExitCode, "message", run.Message, "snapshot", run.SnapshotID)
	if r.events != nil {
		r.events.RunFinished(run)
	}
	return run
}

// BackupArgs returns the backup subcommand arguments for a job (after "at <store>").
func BackupArgs(j config.Job) []string {
	args := []string{"backup", "-no-progress", "-job", j.Name}
	if j.Check {
		args = append(args, "-check")
	}
	if len(j.Tags) > 0 {
		args = append(args, "-tag", strings.Join(j.Tags, ","))
	}
	for _, p := range j.Ignore {
		args = append(args, "-ignore", p)
	}
	if j.IgnoreFile != "" {
		args = append(args, "-ignore-file", j.IgnoreFile)
	}
	return append(args, j.Paths...)
}

// RetentionArgs returns the prune arguments for a job: the job's policy applied to the
// job's snapshots only.
func RetentionArgs(j config.Job) []string {
	return []string{"prune", "-job", j.Name, "-policy", j.Retention.Policy, "-apply"}
}
