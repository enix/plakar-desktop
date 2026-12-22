package webui

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
)

// pathWait bounds how long a page waits for a file system, e.g. an unreachable network
// share. No warning is shown for a path that does not answer in time.
const pathWait = 500 * time.Millisecond

// pathChecker looks for paths that do not exist.
type pathChecker struct {
	mu      sync.Mutex
	pending map[string]bool // checks in progress: never more than one per path
	stat    func(string) (os.FileInfo, error)
}

func newPathChecker() *pathChecker {
	return &pathChecker{pending: map[string]bool{}, stat: os.Stat}
}

// missing returns the paths that do not exist, as they are written.
func (c *pathChecker) missing(paths []string) []string {
	type check struct {
		done chan struct{}
		gone *bool
	}
	checks := make([]check, len(paths))
	for i, p := range paths {
		abs, err := config.ExpandPath(p)
		if err != nil {
			continue // reported as invalid
		}
		c.mu.Lock()
		if c.pending[abs] {
			c.mu.Unlock()
			continue
		}
		ch := check{make(chan struct{}), new(bool)}
		checks[i] = ch
		c.pending[abs] = true
		c.mu.Unlock()
		go func() {
			_, err := c.stat(abs)
			*ch.gone = errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
			c.mu.Lock()
			delete(c.pending, abs)
			c.mu.Unlock()
			close(ch.done)
		}()
	}
	timeout := time.After(pathWait)
	var out []string
	for i, ch := range checks {
		if ch.done == nil {
			continue
		}
		select {
		case <-ch.done:
			if *ch.gone {
				out = append(out, paths[i])
			}
		case <-timeout:
			return out
		}
	}
	return out
}

// missingText is the warning about missing paths, or "".
func (c *pathChecker) missingText(paths []string) string {
	missing := c.missing(paths)
	if len(missing) == 0 {
		return ""
	}
	return "Not found: " + strings.Join(missing, ", ") + ". Backups fail while a folder is missing."
}

// checkFolders answers with the warning about the paths of the form being edited.
func (s *Server) checkFolders(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(s.paths.missingText(lines(r.PostForm.Get("paths")))))
}
