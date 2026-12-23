package tray

import (
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/systray"

	"github.com/enix/plakar-desktop/internal/status"
)

type fakeController struct {
	Controller
	tray    *Tray
	reloads atomic.Int32
	others  atomic.Int32
}

func (f *fakeController) Summary() status.Summary { return status.Summary{} }
func (f *fakeController) Datastores() []Datastore { return nil }

// Actions that rebuilding the menu must not trigger.
func (f *fakeController) BackupNow(string)       { f.others.Add(1) }
func (f *fakeController) PauseFor(time.Duration) { f.others.Add(1) }
func (f *fakeController) PauseUntilTomorrow()    { f.others.Add(1) }
func (f *fakeController) Resume()                { f.others.Add(1) }
func (f *fakeController) OpenLastRun(string)     { f.others.Add(1) }
func (f *fakeController) Configure()             { f.others.Add(1) }
func (f *fakeController) NewJob()                { f.others.Add(1) }
func (f *fakeController) Reload()                { f.others.Add(1) }
func (f *fakeController) OpenConfigDir()         { f.others.Add(1) }
func (f *fakeController) Quit()                  { f.others.Add(1) }

// Rebuilding the menu closes the channels of the removed items: it is not a click.
func TestRebuildFromClickRunsActionOnce(t *testing.T) {
	f := &fakeController{}
	f.tray = New(f)
	f.tray.Build()
	const clicks = 20
	for range clicks {
		f.tray.mu.Lock()
		item := systray.AddMenuItem("Reload", "")
		f.tray.on(item, func() { f.reloads.Add(1); f.tray.Build() })
		f.tray.mu.Unlock()
		item.ClickedCh <- struct{}{}
		time.Sleep(20 * time.Millisecond)
	}
	if n := f.reloads.Load(); n != clicks {
		t.Errorf("action ran %d times for %d clicks", n, clicks)
	}
	if n := f.others.Load(); n != 0 {
		t.Errorf("%d actions ran without a click", n)
	}
}
