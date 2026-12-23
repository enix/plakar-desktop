// Package uimanager starts plakar's built-in web UI (`plakar ui`) for a store and opens it
// in the default browser.
package uimanager

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/enix/plakar-desktop/internal/plakarcli"
)

var urlRe = regexp.MustCompile(`launching webUI at (http://\S+)`)

// StartTimeout bounds how long plakar may take to print its URL (opening a remote store
// can be slow).
var StartTimeout = 60 * time.Second

// Manager keeps one `plakar ui` process per store.
type Manager struct {
	log *slog.Logger

	mu     sync.Mutex
	client *plakarcli.Client
	procs  map[string]*proc
	starts map[string]*sync.Mutex // per store: held while its UI is looked up or started
}

type proc struct {
	cmd      *exec.Cmd
	url      string
	done     chan struct{}
	lastOpen time.Time
}

// New creates a manager.
func New(client *plakarcli.Client, log *slog.Logger) *Manager {
	return &Manager{client: client, log: log, procs: map[string]*proc{}, starts: map[string]*sync.Mutex{}}
}

// SetClient replaces the plakar client used for new processes.
func (m *Manager) SetClient(c *plakarcli.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.client = c
}

// Open starts (or reuses) the UI for a store and opens it in the browser. It resets the
// store's idle timer (see StopIdle).
func (m *Manager) Open(store string) error {
	url, err := m.ensure(store)
	if err != nil {
		return err
	}
	return OpenURL(url)
}

// StopIdle stops the UI processes that were last opened more than timeout ago. The app
// cannot see browser activity, so "idle" means "not opened from the tray since".
// A zero or negative timeout disables it.
func (m *Manager) StopIdle(now time.Time, timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	m.mu.Lock()
	idle := map[string]*proc{}
	for store, p := range m.procs {
		if now.Sub(p.lastOpen) > timeout {
			idle[store] = p
			delete(m.procs, store)
		}
	}
	m.mu.Unlock()
	for store, p := range idle {
		m.log.Info("stopping idle plakar ui", "store", store, "idle_timeout", timeout)
		m.stop(store, p)
	}
}

// Running returns the stores that currently have a UI process.
func (m *Manager) Running() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for store, p := range m.procs {
		select {
		case <-p.done:
		default:
			out = append(out, store)
		}
	}
	return out
}

func (m *Manager) ensure(store string) (string, error) {
	// A second request made while the UI starts waits for it and reuses it.
	m.mu.Lock()
	start := m.starts[store]
	if start == nil {
		start = &sync.Mutex{}
		m.starts[store] = start
	}
	m.mu.Unlock()
	start.Lock()
	defer start.Unlock()

	m.mu.Lock()
	if p, ok := m.procs[store]; ok {
		select {
		case <-p.done:
			delete(m.procs, store)
		default:
			p.lastOpen = time.Now()
			m.mu.Unlock()
			return p.url, nil
		}
	}
	client := m.client
	m.mu.Unlock()

	port, err := freePort()
	if err != nil {
		return "", err
	}
	args := client.Args(store, "ui", "-no-spawn", "-addr", fmt.Sprintf("127.0.0.1:%d", port))
	cmd := exec.Command(client.BinaryPath(), args...)
	cmd.Stdin = nil
	cmd.SysProcAttr = plakarcli.ProcAttr()
	// Do not wait forever for a process left behind by plakar that holds its output.
	cmd.WaitDelay = 5 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw

	// Start and wait from one goroutine locked to its OS thread, so that the
	// parent-death signal is only sent when plakar-desktop itself dies.
	p := &proc{cmd: cmd, done: make(chan struct{})}
	started := make(chan error, 1)
	waitErr := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			pw.Close()
			started <- err
			return
		}
		started <- nil
		err := cmd.Wait()
		pw.Close()
		close(p.done)
		waitErr <- err
	}()
	if err := <-started; err != nil {
		return "", fmt.Errorf("start plakar ui: %w", err)
	}

	urlCh := make(chan string, 1)
	var lastLines []string
	var linesMu sync.Mutex
	go func() {
		sc := bufio.NewScanner(pr)
		found := false
		for sc.Scan() {
			line := sc.Text()
			if !found {
				if mm := urlRe.FindStringSubmatch(line); mm != nil {
					found = true
					urlCh <- mm[1]
					continue
				}
				linesMu.Lock()
				lastLines = append(lastLines, line)
				linesMu.Unlock()
			}
			m.log.Debug("plakar ui", "store", store, "line", line)
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	select {
	case url := <-urlCh:
		waitListening(port, p.done)
		p.url = url
		p.lastOpen = time.Now()
		m.mu.Lock()
		m.procs[store] = p
		m.mu.Unlock()
		m.log.Info("plakar ui started", "store", store, "port", port)
		return url, nil
	case err := <-waitErr:
		linesMu.Lock()
		msg := strings.Join(lastLines, "; ")
		linesMu.Unlock()
		code := cmd.ProcessState.ExitCode()
		return "", fmt.Errorf("plakar ui exited (%s): %s %v", plakarcli.ExitMessage(code), msg, errOrEmpty(err))
	case <-time.After(StartTimeout):
		_ = cmd.Process.Kill()
		return "", errors.New("plakar ui did not start in time")
	}
}

// listenTimeout bounds waitListening; a variable for the tests.
var listenTimeout = 3 * time.Second

// waitListening waits for the UI to accept connections: plakar prints its URL just before
// it listens. It gives up after a short time, the URL is then opened anyway.
func waitListening(port int, done <-chan struct{}) {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for deadline := time.Now().Add(listenTimeout); time.Now().Before(deadline); {
		if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			conn.Close()
			return
		}
		select {
		case <-done:
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func errOrEmpty(err error) string {
	if err == nil {
		return ""
	}
	return "(" + err.Error() + ")"
}

// StopAll terminates all UI processes.
func (m *Manager) StopAll() {
	m.mu.Lock()
	procs := m.procs
	m.procs = map[string]*proc{}
	m.mu.Unlock()
	for store, p := range procs {
		m.stop(store, p)
	}
}

func (m *Manager) stop(store string, p *proc) {
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
	m.log.Info("plakar ui stopped", "store", store)
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// OpenURL opens a URL or a file with the desktop's default handler.
func OpenURL(target string) error {
	cmd := exec.Command("xdg-open", target)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("xdg-open: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
