package uimanager

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/plakarcli"
)

// TestIntegrationEnsure starts the real `plakar ui` on a throwaway store.
func TestIntegrationEnsure(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	bin, err := exec.LookPath("plakar")
	if err != nil {
		t.Skip("plakar not installed")
	}
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	t.Setenv("PLAKAR_PASSPHRASE", "integration-test")
	client := &plakarcli.Client{Binary: bin, ExtraArgs: []string{"-cachedir", filepath.Join(dir, "cache")}}
	if res, _ := client.Run(t.Context(), client.Args(store, "create"), nil, nil); !res.OK() {
		t.Fatalf("create: %+v", res)
	}
	m := New(client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.StopAll()

	url, err := m.ensure(store)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.Contains(url, "plakar_token=") {
		t.Fatalf("unexpected url %q", url)
	}
	again, err := m.ensure(store)
	if err != nil || again != url {
		t.Errorf("process not reused: %q vs %q (%v)", again, url, err)
	}

	token := url[strings.Index(url, "plakar_token=")+len("plakar_token="):]
	base := url[:strings.Index(url, "?")]
	req, _ := http.NewRequest("GET", base+"/api/info", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("api/info: %s", resp.Status)
	}
}

func TestEnsureFailure(t *testing.T) {
	if _, err := exec.LookPath("plakar"); err != nil {
		t.Skip("plakar not installed")
	}
	dir := t.TempDir()
	os.Unsetenv("PLAKAR_PASSPHRASE")
	m := New(&plakarcli.Client{Binary: "plakar", ExtraArgs: []string{"-cachedir", filepath.Join(dir, "cache")}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := m.ensure(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "Store unreachable") {
		t.Errorf("expected a store unreachable error, got %v", err)
	}
}

// noListenWait is for fake UIs, which never listen.
func noListenWait(t *testing.T) {
	t.Helper()
	old := listenTimeout
	listenTimeout = 0
	t.Cleanup(func() { listenTimeout = old })
}

func fakeUI(t *testing.T) *plakarcli.Client {
	t.Helper()
	noListenWait(t)
	bin := filepath.Join(t.TempDir(), "plakar")
	script := "#!/bin/sh\necho 'launching webUI at http://127.0.0.1:1?plakar_token=x'\nexec sleep 30\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &plakarcli.Client{Binary: bin}
}

func TestStopIdle(t *testing.T) {
	m := New(fakeUI(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.StopAll()
	if _, err := m.ensure("@a"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ensure("@b"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.procs["@a"].lastOpen = time.Now().Add(-31 * time.Minute)
	m.mu.Unlock()

	m.StopIdle(time.Now(), 0) // disabled
	if len(m.Running()) != 2 {
		t.Fatalf("timeout 0 must not stop anything: %v", m.Running())
	}
	m.StopIdle(time.Now(), 30*time.Minute)
	if got := m.Running(); len(got) != 1 || got[0] != "@b" {
		t.Fatalf("running = %v, want [@b]", got)
	}
	// Reopening a stopped store starts a new process.
	if _, err := m.ensure("@a"); err != nil || len(m.Running()) != 2 {
		t.Fatalf("restart failed: %v %v", err, m.Running())
	}
}

func TestEnsureRefreshesLastOpen(t *testing.T) {
	m := New(fakeUI(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.StopAll()
	if _, err := m.ensure("@a"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.procs["@a"].lastOpen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if _, err := m.ensure("@a"); err != nil {
		t.Fatal(err)
	}
	m.StopIdle(time.Now(), 30*time.Minute)
	if len(m.Running()) != 1 {
		t.Fatal("reopened UI was stopped")
	}
}

func TestConcurrentEnsureStartsOneProcess(t *testing.T) {
	noListenWait(t)
	dir := t.TempDir()
	bin, starts := filepath.Join(dir, "plakar"), filepath.Join(dir, "starts")
	script := "#!/bin/sh\necho x >> " + starts + "\nsleep 0.2\necho 'launching webUI at http://127.0.0.1:1?plakar_token=x'\nexec sleep 30\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(&plakarcli.Client{Binary: bin}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.StopAll()
	errs := make(chan error, 3)
	for range cap(errs) {
		go func() { _, err := m.ensure("@a"); errs <- err }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if data, _ := os.ReadFile(starts); string(data) != "x\n" {
		t.Errorf("started %d processes", len(data)/2)
	}
}
