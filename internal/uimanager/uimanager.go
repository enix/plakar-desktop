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
}

type proc struct {
	cmd  *exec.Cmd
	url  string
	done chan struct{}
}

// New creates a manager.
func New(client *plakarcli.Client, log *slog.Logger) *Manager {
	return &Manager{client: client, log: log, procs: map[string]*proc{}}
}

// SetClient replaces the plakar client used for new processes.
func (m *Manager) SetClient(c *plakarcli.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.client = c
}

// Open starts (or reuses) the UI for a store and opens it in the browser.
func (m *Manager) Open(store string) error {
	url, err := m.ensure(store)
	if err != nil {
		return err
	}
	return OpenURL(url)
}

func (m *Manager) ensure(store string) (string, error) {
	m.mu.Lock()
	if p, ok := m.procs[store]; ok {
		select {
		case <-p.done:
			delete(m.procs, store)
		default:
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start plakar ui: %w", err)
	}

	p := &proc{cmd: cmd, done: make(chan struct{})}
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
	waitErr := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		pw.Close()
		close(p.done)
		waitErr <- err
	}()

	select {
	case url := <-urlCh:
		p.url = url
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
		_ = p.cmd.Process.Signal(os.Interrupt)
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			_ = p.cmd.Process.Kill()
			<-p.done
		}
		m.log.Info("plakar ui stopped", "store", store)
	}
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
