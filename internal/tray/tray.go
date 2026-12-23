// Package tray renders the system tray icon and menu (StatusNotifierItem on Linux).
package tray

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"fyne.io/systray"

	"github.com/enix/plakar-desktop/internal/status"
)

// Controller is implemented by the application; menu actions call it.
type Controller interface {
	Summary() status.Summary
	BackupNow(job string) // "" means all jobs
	PauseFor(d time.Duration)
	PauseUntilTomorrow()
	Resume()
	Datastores() []Datastore
	LaunchUI(target string)
	OpenLastRun(job string) // "" means the run the header is about
	Configure()
	NewJob()
	Reload()
	OpenConfigDir()
	Quit()
}

// Datastore is a plakar store shown in the Datastores menu.
type Datastore struct {
	// Target is passed to `plakar at`; "" means plakar's implicit default store.
	Target  string
	Label   string
	Default bool
	Jobs    []string
}

// Title is the menu label of a datastore, e.g. "@nas (default) — jobs: home, photos".
func (d Datastore) Title() string {
	s := d.Label
	if d.Default {
		s += " (default)"
	}
	if len(d.Jobs) > 0 {
		s += " — jobs: " + strings.Join(d.Jobs, ", ")
	}
	return s
}

// Tray owns the systray menu. All methods must be called after systray is ready.
type Tray struct {
	ctl Controller

	mu      sync.Mutex
	stop    chan struct{}
	header  *systray.MenuItem
	pause   *systray.MenuItem
	resume  *systray.MenuItem
	jobRows map[string]*systray.MenuItem
}

// New creates a tray bound to a controller.
func New(ctl Controller) *Tray {
	return &Tray{ctl: ctl}
}

// Build (re)creates the whole menu, e.g. after a configuration reload.
func (t *Tray) Build() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stop != nil {
		close(t.stop)
	}
	t.stop = make(chan struct{})
	systray.ResetMenu()
	systray.SetTitle("plakar-desktop")

	sum := t.ctl.Summary()

	t.header = systray.AddMenuItem("", "Open the log of this backup")
	t.on(t.header, func() { t.ctl.OpenLastRun("") })
	systray.AddSeparator()

	backup := systray.AddMenuItem("Back up now", "Start a backup immediately")
	if len(sum.Jobs) == 0 {
		backup.Disable()
	} else {
		t.on(backup.AddSubMenuItem("All jobs", ""), func() { t.ctl.BackupNow("") })
		for _, j := range sum.Jobs {
			name, label := j.Name, j.DisplayName()
			t.on(backup.AddSubMenuItem(label, "Back up "+label+" to "+j.Store), func() { t.ctl.BackupNow(name) })
		}
	}

	t.pause = systray.AddMenuItem("Pause", "Pause scheduled backups")
	t.on(t.pause.AddSubMenuItem("For 1 hour", ""), func() { t.ctl.PauseFor(time.Hour) })
	t.on(t.pause.AddSubMenuItem("Until tomorrow", ""), t.ctl.PauseUntilTomorrow)
	t.on(t.pause.AddSubMenuItem("Indefinitely", ""), func() { t.ctl.PauseFor(0) })
	t.resume = systray.AddMenuItem("Resume", "Resume scheduled backups")
	t.on(t.resume, t.ctl.Resume)

	systray.AddSeparator()

	jobs := systray.AddMenuItem("Jobs", "Status of each job")
	t.jobRows = map[string]*systray.MenuItem{}
	if len(sum.Jobs) == 0 {
		jobs.SetTitle("Jobs (none configured)")
		jobs.Disable()
	}
	for _, j := range sum.Jobs {
		name := j.Name
		row := jobs.AddSubMenuItem(j.DisplayName(), "Open the log of the last run")
		t.on(row, func() { t.ctl.OpenLastRun(name) })
		t.jobRows[j.Name] = row
	}

	stores := systray.AddMenuItem("Datastores", "Open a store in Plakar UI to browse and restore snapshots")
	datastores := t.ctl.Datastores()
	if len(datastores) == 0 {
		stores.SetTitle("Datastores (none configured)")
		stores.Disable()
	}
	for _, d := range datastores {
		target, label := d.Target, d.Label
		t.on(stores.AddSubMenuItem(d.Title(), "Open "+label+" in Plakar UI"), func() { t.ctl.LaunchUI(target) })
	}
	systray.AddSeparator()

	t.on(systray.AddMenuItem("New job…", "Create a backup job in the browser"), t.ctl.NewJob)
	t.on(systray.AddMenuItem("Configure…", "Manage backup jobs in the browser"), t.ctl.Configure)
	t.on(systray.AddMenuItem("Reload configuration", ""), t.ctl.Reload)
	t.on(systray.AddMenuItem("Open configuration folder", ""), t.ctl.OpenConfigDir)
	systray.AddSeparator()
	t.on(systray.AddMenuItem("Quit", "Quit plakar-desktop"), t.ctl.Quit)

	t.refreshLocked(sum)
}

// on runs fn for each click until the menu is rebuilt.
func (t *Tray) on(item *systray.MenuItem, fn func()) {
	stop := t.stop
	go func() {
		for {
			select {
			case <-stop:
				return
			case _, ok := <-item.ClickedCh:
				if !ok { // the item was removed: not a click
					return
				}
				fn()
			}
		}
	}()
}

// Refresh updates the icon, tooltip and status lines.
func (t *Tray) Refresh() {
	sum := t.ctl.Summary()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refreshLocked(sum)
}

func (t *Tray) refreshLocked(sum status.Summary) {
	if t.header == nil {
		return
	}
	systray.SetIcon(Icon(sum.Level, sum.Running))
	head := HeaderText(sum)
	t.header.SetTitle(head)
	if len(sum.Jobs) == 0 {
		t.header.Disable()
	} else {
		t.header.Enable()
	}
	systray.SetTooltip("plakar-desktop — " + head)

	if sum.Paused {
		t.pause.Hide()
		t.resume.Show()
	} else {
		t.pause.Show()
		t.resume.Hide()
	}
	for _, j := range sum.Jobs {
		if row, ok := t.jobRows[j.Name]; ok {
			row.SetTitle(JobText(j, sum.At))
		}
	}
}

// HeaderText is the first line of the menu.
func HeaderText(sum status.Summary) string {
	switch {
	case len(sum.Jobs) == 0:
		return "No backup job configured"
	case sum.Running:
		return "Backup in progress…"
	}
	prefix := ""
	switch sum.Level {
	case status.Failure:
		prefix = "Last backup failed — "
	case status.Stale:
		prefix = "Backups overdue — "
	}
	if sum.Paused {
		prefix = "Paused — " + prefix
	}
	if sum.Hold != "" && !sum.Paused {
		prefix = "On hold (" + sum.Hold + ") — " + prefix
	}
	if sum.Latest == nil {
		return prefix + "No successful backup yet"
	}
	return fmt.Sprintf("%sLast backup: %s (%s → %s)", prefix, status.Ago(sum.Latest.LastSuccess, sum.At), sum.Latest.DisplayName(), sum.Latest.Store)
}

// JobText is the status line of a job in the Jobs submenu.
func JobText(j status.Job, now time.Time) string {
	if j.Disabled && !j.Running {
		return fmt.Sprintf("%s: disabled, last success %s", j.DisplayName(), status.Ago(j.LastSuccess, now))
	}
	state := j.Level.String()
	if j.Running {
		state = "running"
	}
	return fmt.Sprintf("%s: %s, last success %s — next %s", j.DisplayName(), state, status.Ago(j.LastSuccess, now), status.When(j.Next, now))
}
