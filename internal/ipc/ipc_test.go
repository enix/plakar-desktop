package ipc

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/status"
)

type fakeHandler struct {
	busy      chan struct{} // Summary blocks until it is closed
	reloadErr error
}

func (f *fakeHandler) Summary() status.Summary {
	if f.busy != nil {
		<-f.busy
	}
	return status.Summary{}
}
func (f *fakeHandler) BackupNow(string)              {}
func (f *fakeHandler) HasJob(string) bool            { return false }
func (f *fakeHandler) ReloadConfig() error           { return f.reloadErr }
func (f *fakeHandler) ConfigureURL() (string, error) { return "http://x", nil }

func TestSingleInstance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	h := &fakeHandler{busy: make(chan struct{})}
	s, err := Listen(path, h)
	if err != nil {
		t.Fatal(err)
	}
	// Even if the running instance does not answer.
	if _, err := Listen(path, &fakeHandler{}); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("second instance: %v", err)
	}
	close(h.busy)
	if err := Ping(path); err != nil {
		t.Errorf("first instance lost its socket: %v", err)
	}
	s.Close()
	if s, err = Listen(path, &fakeHandler{}); err != nil {
		t.Fatalf("after Close: %v", err)
	}
	s.Close()
}

func TestReloadReportsErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	h := &fakeHandler{reloadErr: errors.New("job #1: schedule is required")}
	s, err := Listen(path, h)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := RequestReload(path); err == nil || !strings.Contains(err.Error(), "schedule is required") {
		t.Errorf("err = %v", err)
	}
	h.reloadErr = nil
	if err := RequestReload(path); err != nil {
		t.Error(err)
	}
}

func TestRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	if Running(path) {
		t.Error("running before Listen")
	}
	h := &fakeHandler{busy: make(chan struct{})} // does not answer
	s, err := Listen(path, h)
	if err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	if !Running(path) || time.Since(begin) > time.Second {
		t.Errorf("a busy instance must be detected at once (%v)", time.Since(begin))
	}
	close(h.busy)
	s.Close()
	if Running(path) {
		t.Error("running after Close")
	}
}
