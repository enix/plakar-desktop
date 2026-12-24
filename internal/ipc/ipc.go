// Package ipc exposes the running instance over a Unix socket (HTTP), used by the
// `status`, `backup-now` and `reload` subcommands and to enforce a single instance.
package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/enix/plakar-desktop/internal/status"
)

// SocketPath returns $XDG_RUNTIME_DIR/plakar-desktop.sock (or a per-user path in the
// temporary directory when XDG_RUNTIME_DIR is not set).
func SocketPath() string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "plakar-desktop.sock")
	}
	return filepath.Join(os.TempDir(), "plakar-desktop-"+strconv.Itoa(os.Getuid())+".sock")
}

// Handler is implemented by the application.
type Handler interface {
	Summary() status.Summary
	BackupNow(job string)
	HasJob(name string) bool
	ReloadConfig() error
	// ConfigureURL returns a single-use address of the configuration UI.
	ConfigureURL() (string, error)
}

// ErrAlreadyRunning is returned by Listen when another instance answers on the socket.
var ErrAlreadyRunning = errors.New("plakar-desktop is already running")

// Server serves the control API.
type Server struct {
	path string
	lock *os.File
	srv  *http.Server
	ln   net.Listener
}

// Listen binds the socket. A stale socket left by a crashed instance is replaced: a lock
// held for the life of the process, not the socket, tells whether an instance is running.
func Listen(path string, h Handler) (*Server, error) {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	for range 5 { // Running holds the lock for an instant
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		time.Sleep(20 * time.Millisecond)
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("lock %s: %w", lock.Name(), err)
	}
	if Ping(path) == nil { // an older version, which does not lock
		lock.Close()
		return nil, ErrAlreadyRunning
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		lock.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h.Summary())
	})
	mux.HandleFunc("POST /backup", func(w http.ResponseWriter, r *http.Request) {
		job := r.URL.Query().Get("job")
		if job != "" && !h.HasJob(job) {
			http.Error(w, fmt.Sprintf("unknown job %q", job), http.StatusNotFound)
			return
		}
		h.BackupNow(job)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, r *http.Request) {
		if err := h.ReloadConfig(); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("POST /configure", func(w http.ResponseWriter, r *http.Request) {
		u, err := h.ConfigureURL()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, u)
	})
	s := &Server{path: path, lock: lock, ln: ln, srv: &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// Close stops the server and removes the socket.
func (s *Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	_ = os.Remove(s.path)
	s.lock.Close() // last; the file stays, removing it would defeat the lock
}

func client(path string) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", path)
			},
		},
	}
}

// Running reports whether an instance is running, even if it does not answer.
func Running(path string) bool {
	if lock, err := os.Open(path + ".lock"); err == nil {
		defer lock.Close()
		if errors.Is(syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB), syscall.EWOULDBLOCK) {
			return true
		}
	}
	return Ping(path) == nil // an older version, which does not lock
}

// Ping returns nil if an instance answers on the socket.
func Ping(path string) error {
	_, err := GetStatus(path)
	return err
}

// GetStatus fetches the status from the running instance.
func GetStatus(path string) (*status.Summary, error) {
	resp, err := client(path).Get("http://plakar-desktop/status")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status: %s", resp.Status)
	}
	var s status.Summary
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return nil, err
	}
	return &s, nil
}

// RequestBackup asks the running instance to back up a job ("" for all).
func RequestBackup(path, job string) error {
	_, err := post(path, "/backup?job="+url.QueryEscape(job))
	return err
}

// RequestReload asks the running instance to reload its configuration.
func RequestReload(path string) error {
	_, err := post(path, "/reload")
	return err
}

// ConfigureURL asks the running instance for an address of its configuration UI.
func ConfigureURL(path string) (string, error) {
	return post(path, "/configure")
}

func post(path, endpoint string) (string, error) {
	resp, err := client(path).Post("http://plakar-desktop"+endpoint, "text/plain", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("%s: %s", resp.Status, string(body))
	}
	return string(body), err
}
