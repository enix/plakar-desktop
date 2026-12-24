// Package app wires configuration, scheduler, runner, notifications, plakar UI and tray.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/enix/plakar-desktop/internal/autostart"
	"github.com/enix/plakar-desktop/internal/conditions"
	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/ipc"
	"github.com/enix/plakar-desktop/internal/notify"
	"github.com/enix/plakar-desktop/internal/plakarcli"
	"github.com/enix/plakar-desktop/internal/portal"
	"github.com/enix/plakar-desktop/internal/runner"
	"github.com/enix/plakar-desktop/internal/scheduler"
	"github.com/enix/plakar-desktop/internal/state"
	"github.com/enix/plakar-desktop/internal/status"
	"github.com/enix/plakar-desktop/internal/tray"
	"github.com/enix/plakar-desktop/internal/uimanager"
	"github.com/enix/plakar-desktop/internal/webui"
)

// AppName is used for notifications and the autostart entry.
const AppName = "plakar-desktop"

// Refresher is the tray (or nothing, in headless mode).
type Refresher interface {
	Build()
	Refresh()
}

// Options configure the application.
type Options struct {
	ConfigPath string
	StateDir   string
	SocketPath string
	Log        *slog.Logger
	// OnQuit is called when the user asks to quit.
	OnQuit func()
}

// App is the running application.
type App struct {
	opts Options
	log  *slog.Logger

	state    *state.Store
	runner   *runner.Runner
	sched    *scheduler.Scheduler
	notifier *notify.Notifier
	ui       *uimanager.Manager
	computer conditions.Checker
	ipc      *ipc.Server
	web      *webui.Server

	reloadMu sync.Mutex // serializes configuration reloads

	mu            sync.Mutex
	cfg           *config.Config
	cfgRevision   string // last configuration read from disk, valid or not
	cfgErr        error  // why it could not be used
	tray          Refresher
	lastStatus    map[string]state.Status // last backup outcome per job
	staleNotified map[string]time.Time

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New opens the state and loads the configuration (writing an example if none exists).
func New(opts Options) (*App, error) {
	st, err := state.Open(opts.StateDir)
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	a := &App{
		opts:          opts,
		log:           opts.Log,
		state:         st,
		notifier:      notify.New(AppName, opts.Log),
		lastStatus:    map[string]state.Status{},
		staleNotified: map[string]time.Time{},
	}
	if created, err := config.WriteExample(opts.ConfigPath); err != nil {
		a.log.Warn("cannot write example configuration", "err", err)
	} else if created {
		a.log.Info("example configuration written", "path", opts.ConfigPath)
	}
	cfg, err := a.loadConfig()
	if err != nil {
		a.log.Error("invalid configuration", "path", opts.ConfigPath, "err", err)
		a.notifyConfigError(err)
		cfg = &config.Config{}
		_ = cfg.Validate()
	}
	a.cfg = cfg
	client := clientFor(cfg)
	a.runner = runner.New(client, st, a, opts.Log)
	a.runner.Current = a.currentTask
	a.sched = scheduler.New(st, a.runner, opts.Log)
	a.sched.Hold = a.hold
	a.ui = uimanager.New(client, opts.Log)
	a.web = webui.New(a, opts.Log)
	a.applyConfig(cfg)
	for _, j := range cfg.Jobs {
		if r, ok := st.Last(j.Name, state.KindBackup); ok {
			a.lastStatus[j.Name] = r.Status
		}
	}
	return a, nil
}

func clientFor(cfg *config.Config) *plakarcli.Client {
	return &plakarcli.Client{Binary: cfg.Plakar.Binary, ExtraArgs: cfg.Plakar.ExtraArgs}
}

// AttachTray sets the tray to refresh; call before Start.
func (a *App) AttachTray(t Refresher) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tray = t
}

// Start launches the IPC server, the scheduler and background checks.
func (a *App) Start() error {
	srv, err := ipc.Listen(a.opts.SocketPath, a)
	if err != nil {
		return err
	}
	a.ipc = srv
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel

	// With an invalid configuration, the defaults could delete what the user wants to keep.
	if _, err := a.ConfigState(); err == nil {
		a.cleanState()
	}
	a.wg.Add(3)
	go func() { defer a.wg.Done(); a.sched.Run(ctx) }()
	go func() { defer a.wg.Done(); a.checkPlakar(ctx) }()
	go func() { defer a.wg.Done(); a.loop(ctx) }()
	return nil
}

// Stop cancels running operations and releases resources.
func (a *App) Stop() {
	if a.cancel != nil {
		a.cancel()
	}
	a.web.Close()
	a.runner.Close()
	a.wg.Wait()
	a.ui.StopAll()
	if a.ipc != nil {
		a.ipc.Close()
	}
	a.notifier.Close()
}

// LogSettings implements webui.Backend.
func (a *App) LogSettings() config.Logs {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Logs
}

// LogRetention converts the configuration of logs.
func LogRetention(l config.Logs) state.Retention {
	return state.Retention{
		LogsOK:     l.Successful(),
		ErrorAge:   time.Duration(l.ErrorsDays()) * 24 * time.Hour,
		ErrorsSize: int64(l.ErrorsSizeMB()) << 20,
	}
}

// cleanState applies the log retention of the configuration in use.
func (a *App) cleanState() {
	if err := a.state.Clean(time.Now(), LogRetention(a.LogSettings())); err != nil {
		a.log.Warn("cleaning logs and history", "err", err)
	}
}

func (a *App) loop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			a.checkStale()
			a.mu.Lock()
			idle := a.cfg.UI.IdleTimeoutOrDefault()
			a.mu.Unlock()
			a.ui.StopIdle(now, idle)
			a.refresh()
		}
	}
}

// checkPlakar verifies the plakar binary and seeds the last success of jobs without
// history from the snapshots present in their store.
func (a *App) checkPlakar(ctx context.Context) {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	client := clientFor(cfg)
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	v, err := client.Version(cctx)
	cancel()
	if err != nil {
		a.notifier.Send(notify.Notification{
			Summary: "plakar not available",
			Body:    fmt.Sprintf("Cannot run %q: %v", client.BinaryPath(), err),
			Icon:    "dialog-error",
			Urgency: notify.UrgencyCritical,
		})
		return
	}
	a.log.Info("plakar found", "version", v)
	if !plakarcli.VersionAtLeast(v, plakarcli.MinVersion) {
		a.notifier.Send(notify.Notification{
			Summary: "plakar is too old",
			Body:    fmt.Sprintf("plakar %s is installed, %s or newer is required.", v, plakarcli.MinVersion),
			Icon:    "dialog-warning",
			Urgency: notify.UrgencyNormal,
		})
	}
	for _, j := range cfg.Jobs {
		if _, ok := a.state.Last(j.Name, state.KindBackup); ok {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		snap, err := client.LatestSnapshot(cctx, j.Store, j.Name)
		cancel()
		if err != nil {
			a.log.Warn("cannot read latest snapshot", "job", j.Name, "store", j.Store, "err", err)
			continue
		}
		if snap != nil {
			a.log.Info("found existing snapshot", "job", j.Name, "snapshot", snap.ID, "time", snap.Time)
			a.state.Seed(j.Name, snap.Time)
		}
	}
	a.refresh()
}

func (a *App) refresh() {
	a.mu.Lock()
	t := a.tray
	a.mu.Unlock()
	if t != nil {
		t.Refresh()
	}
}

func (a *App) applyConfig(cfg *config.Config) {
	client := clientFor(cfg)
	a.runner.SetClient(client)
	a.ui.SetClient(client)
	a.sched.SetJobs(cfg.Jobs)

	known := map[string]bool{}
	for _, s := range a.plakarStores() {
		known[s] = true
	}
	for _, j := range cfg.Jobs {
		if !known[j.Store] {
			a.log.Warn("job references a store missing from the plakar configuration", "job", j.Name, "store", j.Store)
		}
	}
	a.mu.Lock()
	a.cfg = cfg
	a.mu.Unlock()
}

func (a *App) plakarStores() []string {
	dir, err := plakarcli.ConfigDir()
	if err != nil {
		return nil
	}
	names, err := plakarcli.StoreNames(dir)
	if err != nil {
		a.log.Warn("cannot list plakar stores", "err", err)
	}
	return names
}

func (a *App) notifyConfigError(err error) {
	a.notifier.Send(notify.Notification{
		Summary:    "Invalid plakar-desktop configuration",
		Body:       err.Error(),
		Icon:       "dialog-error",
		Urgency:    notify.UrgencyCritical,
		ReplaceKey: "config",
		Actions:    []notify.Action{{Key: "open", Label: "Open configuration", Invoke: func() { a.openPath(a.opts.ConfigPath) }}},
	})
}

// ---- status ----

// Summary implements tray.Controller and ipc.Handler.
func (a *App) Summary() status.Summary {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	now := time.Now()
	jobs := make([]status.Job, 0, len(cfg.Jobs))
	for _, j := range cfg.Jobs {
		js := status.Job{
			Name:        j.Name,
			Label:       j.Label,
			Disabled:    !j.IsEnabled(),
			Store:       j.Store,
			Running:     a.runner.IsRunning(j.Name),
			LastSuccess: a.state.LastSuccess(j.Name),
			Next:        a.sched.Next(j, state.KindBackup, now),
		}
		if r, ok := a.state.Last(j.Name, state.KindBackup); ok {
			js.LastRun = &r
		}
		js.Level = status.Compute(status.Input{
			LastRun:     js.LastRun,
			LastSuccess: js.LastSuccess,
			StaleAfter:  cfg.Notifications.StaleAfter,
			Now:         now,
		})
		jobs = append(jobs, js)
	}
	return status.Aggregate(jobs, now.Before(a.state.PausedUntil()), a.hold(), now)
}

// hold returns why scheduled runs must wait, or "".
func (a *App) hold() string {
	a.mu.Lock()
	c := a.cfg.Conditions
	a.mu.Unlock()
	if !c.DisableOnBattery && !c.OnMetered() {
		return ""
	}
	return holdReason(c, a.computer.Get())
}

func holdReason(c config.Conditions, s conditions.State) string {
	var reasons []string
	if c.DisableOnBattery && s.OnBattery {
		reasons = append(reasons, "on battery")
	}
	if c.OnMetered() && s.Metered {
		reasons = append(reasons, "metered connection")
	}
	return strings.Join(reasons, ", ")
}

// HasJob implements ipc.Handler.
func (a *App) HasJob(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.cfg.Job(name)
	return ok
}

// ---- runner events ----

// RunStarted implements runner.Events.
func (a *App) RunStarted(state.Run) { a.refresh() }

// RunFinished implements runner.Events.
func (a *App) RunFinished(r state.Run) {
	defer a.refresh()
	a.cleanState()
	a.mu.Lock()
	cfg := a.cfg
	prev := a.lastStatus[r.Job]
	if r.Kind == state.KindBackup {
		a.lastStatus[r.Job] = r.Status
	}
	a.mu.Unlock()
	name := r.Job
	if j, ok := cfg.Job(r.Job); ok {
		name = j.DisplayName()
	}

	viewLog := []notify.Action{{Key: "log", Label: "View log", Invoke: func() { a.openPath(r.LogFile) }}}
	what := "Backup"
	if r.Kind == state.KindRetention {
		what = "Retention"
	}
	body := r.Message
	if r.Kind == state.KindBackup {
		body += " (some files could not be read)"
	}
	switch {
	case r.Status == state.StatusFailure:
		if cfg.Notifications.NotifyOnFailure() {
			a.notifier.Send(notify.Notification{
				Summary:    fmt.Sprintf("%s failed: %s", what, name),
				Body:       r.Message,
				Icon:       "dialog-error",
				Urgency:    notify.UrgencyCritical,
				ReplaceKey: "run/" + r.Job,
				Actions:    viewLog,
			})
		}
	case r.Kind == state.KindBackup && r.Status == state.StatusSuccess && prev == state.StatusFailure:
		a.notifier.Send(notify.Notification{
			Summary:    "Backup restored: " + name,
			Body:       fmt.Sprintf("Backup to %s succeeded again (snapshot %s).", r.Store, r.SnapshotID),
			Icon:       "emblem-ok-symbolic",
			Urgency:    notify.UrgencyNormal,
			ReplaceKey: "run/" + r.Job,
		})
	case r.Status == state.StatusWarning && prev != state.StatusWarning && cfg.Notifications.NotifyOnFailure():
		a.notifier.Send(notify.Notification{
			Summary:    what + " completed with errors: " + name,
			Body:       body,
			Icon:       "dialog-warning",
			Urgency:    notify.UrgencyNormal,
			ReplaceKey: "run/" + r.Job,
			Actions:    viewLog,
		})
	case r.Kind == state.KindBackup && r.Status == state.StatusSuccess && cfg.Notifications.OnSuccess:
		a.notifier.Send(notify.Notification{
			Summary:    "Backup succeeded: " + name,
			Body:       fmt.Sprintf("Snapshot %s on %s (written: %s).", r.SnapshotID, r.Store, r.BytesOut),
			Icon:       "emblem-ok-symbolic",
			Urgency:    notify.UrgencyLow,
			ReplaceKey: "run/" + r.Job,
		})
	}
}

func (a *App) checkStale() {
	sum := a.Summary()
	now := time.Now()
	a.mu.Lock()
	staleAfter := a.cfg.Notifications.StaleAfter
	var toNotify []status.Job
	for _, j := range sum.Jobs {
		if j.Level != status.Stale || j.Disabled {
			delete(a.staleNotified, j.Name)
			continue
		}
		if last, ok := a.staleNotified[j.Name]; ok && now.Sub(last) < 24*time.Hour {
			continue
		}
		a.staleNotified[j.Name] = now
		toNotify = append(toNotify, j)
	}
	a.mu.Unlock()
	for _, j := range toNotify {
		a.notifier.Send(notify.Notification{
			Summary:    "Backup overdue: " + j.DisplayName(),
			Body:       fmt.Sprintf("No successful backup to %s for more than %s (last: %s).", j.Store, staleAfter, status.Ago(j.LastSuccess, now)),
			Icon:       "dialog-warning",
			Urgency:    notify.UrgencyNormal,
			ReplaceKey: "stale/" + j.Name,
			Actions:    []notify.Action{{Key: "backup", Label: "Back up now", Invoke: func() { a.BackupNow(j.Name) }}},
		})
	}
}

// currentTask implements runner.Runner.Current: a task that was queued before a change of
// the configuration, e.g. a prune, must not run with the old settings.
func (a *App) currentTask(t runner.Task) (runner.Task, bool) {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	j, ok := cfg.Job(t.Job.Name)
	if !ok || t.Trigger != state.TriggerManual && !j.IsEnabled() || t.Kind == state.KindRetention && j.Retention == nil {
		return t, false
	}
	t.Job = *j
	return t, true
}

// ---- actions ----

// BackupNow implements tray.Controller and ipc.Handler: "" means all enabled jobs, a
// disabled job can still be run by name.
func (a *App) BackupNow(job string) {
	a.mu.Lock()
	jobs := a.cfg.Jobs
	a.mu.Unlock()
	for _, j := range jobs {
		if job == "" && j.IsEnabled() || j.Name == job {
			if !a.runner.Enqueue(runner.Task{Job: j, Kind: state.KindBackup, Trigger: state.TriggerManual}) {
				a.log.Info("backup already queued or running", "job", j.Name)
			}
		}
	}
	a.refresh()
}

// PauseFor pauses scheduled runs for d (0 means indefinitely).
func (a *App) PauseFor(d time.Duration) {
	until := time.Now().Add(d)
	if d == 0 {
		until = time.Now().AddDate(100, 0, 0)
	}
	a.setPause(until)
}

// PauseUntilTomorrow pauses scheduled runs until midnight.
func (a *App) PauseUntilTomorrow() {
	y, m, d := time.Now().Date()
	a.setPause(time.Date(y, m, d+1, 0, 0, 0, 0, time.Local))
}

// Resume ends a pause; missed runs are caught up for jobs with catch_up.
func (a *App) Resume() { a.setPause(time.Time{}) }

func (a *App) setPause(until time.Time) {
	if err := a.state.SetPausedUntil(until); err != nil {
		a.log.Error("cannot persist pause", "err", err)
	}
	a.log.Info("pause changed", "until", until)
	a.refresh()
}

// Datastores lists the stores shown in the tray: the stores of the plakar configuration,
// stores used by jobs but missing from it, and plakar's implicit default store
// (PLAKAR_REPOSITORY or ~/.plakar) when no named default is configured.
func (a *App) Datastores() []tray.Datastore {
	a.mu.Lock()
	jobs := a.cfg.Jobs
	a.mu.Unlock()

	var (
		out   []tray.Datastore
		index = map[string]int{}
	)
	add := func(target, label string) int {
		if i, ok := index[target]; ok {
			return i
		}
		index[target] = len(out)
		out = append(out, tray.Datastore{Target: target, Label: label})
		return len(out) - 1
	}
	def := ""
	if dir, err := plakarcli.ConfigDir(); err == nil {
		def, _ = plakarcli.DefaultStore(dir)
		for _, s := range a.plakarStores() {
			add(s, s)
		}
		if def == "" && plakarcli.HasImplicitStore(dir) {
			add("", "Default store")
		}
	}
	if def != "" {
		if i, ok := index[def]; ok {
			out[i].Default = true
		}
	}
	for _, j := range jobs {
		i := add(j.Store, j.Store)
		out[i].Jobs = append(out[i].Jobs, j.DisplayName())
	}
	return out
}

// LaunchUI opens plakar's web UI on a store ("" lets plakar pick its default store).
func (a *App) LaunchUI(target string) {
	go func() {
		if err := a.ui.Open(target); err != nil {
			a.log.Error("cannot launch plakar ui", "store", target, "err", err)
			name := target
			if name == "" {
				name = "the default store"
			}
			a.notifier.Send(notify.Notification{
				Summary: "Cannot open " + name + " in Plakar UI",
				Body:    err.Error(),
				Icon:    "dialog-error",
				Urgency: notify.UrgencyNormal,
			})
		}
	}()
}

// Reload implements tray.Controller: it re-reads the configuration; on error the current one is kept.
func (a *App) Reload() {
	if err := a.ReloadConfig(); err != nil {
		a.notifyConfigError(err)
	}
}

// loadConfig reads the configuration and remembers which content was read.
func (a *App) loadConfig() (*config.Config, error) {
	data, err := os.ReadFile(a.opts.ConfigPath)
	var cfg *config.Config
	if err == nil {
		cfg, err = config.Parse(data)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfgRevision, a.cfgErr = config.Revision(data), err
	return cfg, err
}

// ReloadConfig is Reload without a notification; it implements webui.Backend and
// ipc.Handler.
func (a *App) ReloadConfig() error {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()
	cfg, err := a.loadConfig()
	if err != nil {
		a.log.Error("reload failed, keeping current configuration", "err", err)
		return err
	}
	a.applyConfig(cfg)
	a.log.Info("configuration reloaded", "jobs", len(cfg.Jobs))
	a.mu.Lock()
	t := a.tray
	a.mu.Unlock()
	if t != nil {
		t.Build()
	}
	return nil
}

// Runs implements webui.Backend.
func (a *App) Runs(job string) []state.Run {
	// A run is recorded before it stops being in progress: read in this order, it cannot
	// be missed, but may be seen twice.
	running := a.runner.Running()
	done := a.state.Runs(job)
	var out []state.Run
	for _, r := range running {
		if (job == "" || r.Job == job) && !slices.ContainsFunc(done, func(d state.Run) bool { return d.ID == r.ID }) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(x, y state.Run) int { return y.Start.Compare(x.Start) })
	return append(out, done...)
}

// Autostart implements webui.Backend.
func (a *App) Autostart() (enabled bool, other string, err error) {
	enabled, command, err := autostart.Status()
	if err != nil || !enabled {
		return false, "", err
	}
	if expected, err := autostart.Command(a.opts.ConfigPath); err == nil && command != expected {
		other = command
	}
	return true, other, nil
}

// SetAutostart implements webui.Backend.
func (a *App) SetAutostart(enabled bool) error {
	if !enabled {
		return autostart.Disable()
	}
	_, err := autostart.Enable(a.opts.ConfigPath)
	return err
}

// ConfigPath implements webui.Backend.
func (a *App) ConfigPath() string { return a.opts.ConfigPath }

// ReadConfig implements webui.Backend.
func (a *App) ReadConfig() (*config.Snapshot, error) { return config.Read(a.opts.ConfigPath) }

// ConfigState implements webui.Backend.
func (a *App) ConfigState() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfgRevision, a.cfgErr
}

// EditConfig implements webui.Backend.
func (a *App) EditConfig(revision string, fn func(*config.Editor) error) error {
	if _, err := config.Edit(a.opts.ConfigPath, revision, fn); err != nil {
		return err
	}
	return a.ReloadConfig()
}

// ConfigureURL implements ipc.Handler.
func (a *App) ConfigureURL() (string, error) { return a.web.URL("/") }

// Configure opens the configuration UI in the browser.
func (a *App) Configure() { a.openWeb("/") }

// OpenLastRun opens the log of the last run of a job, or of the run that the first line of
// the tray menu is about ("").
func (a *App) OpenLastRun(job string) {
	sum, running := a.Summary(), a.runner.Running()
	if job == "" {
		a.openWeb(lastRunPage(sum, running))
		return
	}
	a.openWeb(jobRunPage(job, sum, running))
}

func logPage(r *state.Run) string { return "/runs/log?" + url.Values{"id": {r.ID}}.Encode() }

// jobRunPage returns the page of the run in progress of a job, else of its last backup,
// whatever its outcome, else its history.
func jobRunPage(job string, sum status.Summary, running []state.Run) string {
	for i := range running { // at most one per job: they share a store, hence a queue
		if running[i].Job == job {
			return logPage(&running[i])
		}
	}
	for _, j := range sum.Jobs {
		if j.Name == job && j.LastRun != nil {
			return logPage(j.LastRun)
		}
	}
	return "/runs?" + url.Values{"job": {job}}.Encode()
}

// lastRunPage returns the page of the run in progress, else of the last failure if the
// status is a failure, else of the last successful backup.
func lastRunPage(sum status.Summary, running []state.Run) string {
	var run *state.Run
	latest := func(r *state.Run) {
		if r != nil && (run == nil || r.Start.After(run.Start)) {
			run = r
		}
	}
	for i := range running {
		latest(&running[i])
	}
	if run == nil && sum.Level == status.Failure {
		for _, j := range sum.Jobs {
			if j.Level == status.Failure && !j.Disabled {
				latest(j.LastRun)
			}
		}
	}
	if run == nil && sum.Latest != nil {
		// Its history if the backup was made outside of the application.
		return jobRunPage(sum.Latest.Name, sum, nil)
	}
	if run == nil {
		return "/runs"
	}
	return logPage(run)
}

// NewJob opens the form that creates a job.
func (a *App) NewJob() { a.openWeb("/jobs/new") }

// Stores implements webui.Backend.
func (a *App) Stores() ([]string, string) {
	def := ""
	if dir, err := plakarcli.ConfigDir(); err == nil {
		def, _ = plakarcli.DefaultStore(dir)
	}
	return a.plakarStores(), def
}

// Policies implements webui.Backend.
func (a *App) Policies() ([]webui.Policy, error) {
	dir, err := plakarcli.ConfigDir()
	if err != nil {
		return nil, err
	}
	policies, err := plakarcli.Policies(dir)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	jobs := a.cfg.Jobs
	a.mu.Unlock()
	return usedPolicies(policies, jobs), nil
}

// usedPolicies adds the jobs using each policy, and the policies that jobs reference but
// that do not exist.
func usedPolicies(policies []plakarcli.Policy, jobs []config.Job) []webui.Policy {
	var out []webui.Policy
	for _, p := range policies {
		out = append(out, webui.Policy{Policy: p})
	}
	for _, j := range jobs {
		if j.Retention == nil {
			continue
		}
		i := slices.IndexFunc(out, func(p webui.Policy) bool { return p.Name == j.Retention.Policy })
		if i < 0 {
			i = len(out)
			out = append(out, webui.Policy{Policy: plakarcli.Policy{Name: j.Retention.Policy}, Missing: true})
		}
		out[i].Jobs = append(out[i].Jobs, j.DisplayName())
	}
	return out
}

// ChooseFolders implements webui.Backend.
func (a *App) ChooseFolders(ctx context.Context) ([]string, error) {
	return portal.ChooseFolders(ctx, "Folders to back up")
}

func (a *App) openWeb(page string) {
	u, err := a.web.URL(page)
	if err == nil {
		err = uimanager.OpenURL(u)
	}
	if err != nil {
		a.log.Error("cannot open the configuration UI", "err", err)
		a.notifier.Send(notify.Notification{
			Summary: "Cannot open the configuration UI",
			Body:    err.Error(),
			Icon:    "dialog-error",
			Urgency: notify.UrgencyNormal,
		})
	}
}

// OpenConfigDir opens the configuration folder.
func (a *App) OpenConfigDir() { a.openPath(filepath.Dir(a.opts.ConfigPath)) }

// Quit asks the application to exit.
func (a *App) Quit() {
	if a.opts.OnQuit != nil {
		a.opts.OnQuit()
	}
}

func (a *App) openPath(p string) {
	if err := uimanager.OpenURL(p); err != nil {
		a.log.Error("cannot open", "path", p, "err", err)
	}
}
