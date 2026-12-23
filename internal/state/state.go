// Package state persists plakar-desktop's own state: run history, scheduler marks,
// pause state and per-run logs. It never stores plakar configuration.
package state

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kind is the type of operation a run performed.
type Kind string

const (
	KindBackup    Kind = "backup"
	KindRetention Kind = "retention"
)

// Trigger is what started a run.
type Trigger string

const (
	TriggerSchedule Trigger = "schedule"
	TriggerCatchUp  Trigger = "catchup"
	TriggerManual   Trigger = "manual"
)

// Status is the outcome of a run.
type Status string

const (
	StatusSuccess Status = "success"
	StatusWarning Status = "warning"
	StatusFailure Status = "failure"
)

// Run is one execution of a job operation; it is one line of history.jsonl.
type Run struct {
	ID         string    `json:"id"`
	Job        string    `json:"job"`
	Store      string    `json:"store"`
	Kind       Kind      `json:"kind"`
	Trigger    Trigger   `json:"trigger"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	ExitCode   int       `json:"exit_code"`
	Status     Status    `json:"status"`
	Message    string    `json:"message,omitempty"`
	SnapshotID string    `json:"snapshot_id,omitempty"`
	BytesIn    string    `json:"bytes_in,omitempty"`
	BytesOut   string    `json:"bytes_out,omitempty"`
	PathErrors int       `json:"path_errors,omitempty"`
	LogFile    string    `json:"log_file,omitempty"`
}

// Succeeded reports whether the run produced a usable result.
func (r Run) Succeeded() bool { return r.Status == StatusSuccess || r.Status == StatusWarning }

const (
	historyFile    = "history.jsonl"
	stateFile      = "state.json"
	logsDir        = "logs"
	historyCompact = 1000 // most recent runs, always kept
	historySlack   = 1000 // runs to drop before the file is rewritten
	historyErrors  = 5000 // older runs with errors
)

// Retention is what Clean keeps. "Errors" are failed, incomplete and interrupted runs.
type Retention struct {
	LogsOK     int           // logs of successful runs, per job
	ErrorAge   time.Duration // runs with errors and their logs
	ErrorsSize int64         // total size of the logs of runs with errors, in bytes
}

// trim keeps the most recent runs, runs with errors since cutoff, and the last successful
// backup of each job, however old.
func trim(runs []Run, cutoff time.Time) []Run {
	recent := max(0, len(runs)-historyCompact)
	succeeded := map[string]bool{} // jobs whose last successful backup is kept
	backedUp := func(r Run) bool { return r.Kind == KindBackup && r.Succeeded() }
	for _, r := range runs[recent:] {
		if backedUp(r) {
			succeeded[r.Job] = true
		}
	}
	var older []Run // newest first
	errs := 0
	for i := recent - 1; i >= 0; i-- {
		r := runs[i]
		isErr := r.Status != StatusSuccess && r.Start.After(cutoff) && errs < historyErrors
		if isErr {
			errs++
		}
		if isErr || backedUp(r) && !succeeded[r.Job] {
			older = append(older, r)
		}
		if backedUp(r) {
			succeeded[r.Job] = true
		}
	}
	slices.Reverse(older)
	return append(older, runs[recent:]...)
}

type persisted struct {
	Marks       map[string]time.Time `json:"marks"`
	PausedUntil time.Time            `json:"paused_until,omitempty"`
}

// Store is the on-disk application state. It is safe for concurrent use.
type Store struct {
	dir string

	mu          sync.Mutex
	runs        []Run // chronological, bounded by Clean
	last        map[string]Run
	lastSuccess map[string]time.Time
	seeded      map[string]time.Time
	p           persisted
}

// DefaultDir returns $XDG_STATE_HOME/plakar-desktop (default ~/.local/state/plakar-desktop).
func DefaultDir() (string, error) {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "plakar-desktop"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "plakar-desktop"), nil
}

// Open loads (or creates) the state directory.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, logsDir), 0o700); err != nil {
		return nil, err
	}
	s := &Store{
		dir:         dir,
		last:        map[string]Run{},
		lastSuccess: map[string]time.Time{},
		seeded:      map[string]time.Time{},
		p:           persisted{Marks: map[string]time.Time{}},
	}
	if err := s.loadHistory(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &s.p); err != nil {
			// Backups matter more than the marks and the pause: start without them.
			path := filepath.Join(dir, stateFile)
			slog.Warn("unreadable state set aside", "path", path+".corrupt", "err", err)
			if err := os.Rename(path, path+".corrupt"); err != nil {
				return nil, fmt.Errorf("set aside unreadable %s: %w", stateFile, err)
			}
			s.p = persisted{}
		}
		if s.p.Marks == nil {
			s.p.Marks = map[string]time.Time{}
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return s, nil
}

// Dir returns the state directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) loadHistory() error {
	f, err := os.Open(filepath.Join(s.dir, historyFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var r Run
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue // skip corrupted lines
		}
		s.index(r)
	}
	return sc.Err()
}

func (s *Store) index(r Run) {
	s.runs = append(s.runs, r)
	s.last[key(r.Job, r.Kind)] = r
	if r.Kind == KindBackup && r.Succeeded() && r.End.After(s.lastSuccess[r.Job]) {
		s.lastSuccess[r.Job] = r.End
	}
}

// Clean applies a retention to the logs and the history.
func (s *Store) Clean(now time.Time, keep Retention) error {
	return errors.Join(s.cleanLogs(now, keep), s.cleanHistory(now.Add(-keep.ErrorAge)))
}

// cleanHistory rewrites the history once enough runs can be dropped.
func (s *Store) cleanHistory(cutoff time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := trim(s.runs, cutoff)
	if len(s.runs)-len(kept) < historySlack {
		return nil
	}
	s.runs = kept
	var b strings.Builder
	for _, r := range s.runs {
		line, _ := json.Marshal(r)
		b.Write(line)
		b.WriteByte('\n')
	}
	return writeAtomic(filepath.Join(s.dir, historyFile), []byte(b.String()))
}

func key(job string, kind Kind) string { return job + "/" + string(kind) }

// NewRun prepares a run record with a fresh ID and log file path.
func (s *Store) NewRun(job, store string, kind Kind, trigger Trigger) Run {
	var b [6]byte
	_, _ = rand.Read(b[:])
	now := time.Now()
	id := now.Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
	return Run{
		ID:      id,
		Job:     job,
		Store:   store,
		Kind:    kind,
		Trigger: trigger,
		Start:   now,
		LogFile: filepath.Join(s.dir, logsDir, id+".log"),
	}
}

// Record appends a finished run to the history.
func (s *Store) Record(r Run) error {
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(s.dir, historyFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	cerr := f.Close()
	s.index(r)
	return errors.Join(werr, cerr)
}

// Last returns the last run of a job for a kind.
func (s *Store) Last(job string, kind Kind) (Run, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.last[key(job, kind)]
	return r, ok
}

// LastSuccess returns when the job last backed up successfully, taking into account
// snapshots found in the store (see Seed).
func (s *Store) LastSuccess(job string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.lastSuccess[job]
	if st := s.seeded[job]; st.After(t) {
		t = st
	}
	return t
}

// Seed records the time of the latest snapshot found in the store for a job, so that
// backups made outside the app (e.g. from the CLI) count as successes.
func (s *Store) Seed(job string, t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.After(s.seeded[job]) {
		s.seeded[job] = t
	}
}

// Runs returns the runs of a job ("" for all jobs) still in the history, newest first.
func (s *Store) Runs(job string) []Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Run
	for i := len(s.runs) - 1; i >= 0; i-- {
		if job == "" || s.runs[i].Job == job {
			out = append(out, s.runs[i])
		}
	}
	return out
}

// Mark returns a persisted scheduler timestamp.
func (s *Store) Mark(name string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.Marks[name]
}

// SetMark persists a scheduler timestamp.
func (s *Store) SetMark(name string, t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p.Marks[name] = t
	return s.saveLocked()
}

// PausedUntil returns the end of the current pause (zero if not paused).
func (s *Store) PausedUntil() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.PausedUntil
}

// SetPausedUntil persists the pause state; the zero time resumes.
func (s *Store) SetPausedUntil(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p.PausedUntil = t
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.p, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, stateFile), data)
}

// cleanLogs deletes the logs that are no longer worth keeping. A log without a run in the
// history belongs to a run in progress or interrupted, and is kept like an error. The most
// recent log of an error is kept whatever its size.
func (s *Store) cleanLogs(now time.Time, keep Retention) error {
	dir := filepath.Join(s.dir, logsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	// Read the history after the directory: a log listed as successful is complete.
	ok := map[string]string{} // log of a successful run -> job
	for _, r := range s.Runs("") {
		if r.Status == StatusSuccess {
			ok[r.ID+".log"] = r.Job
		}
	}
	type logFile struct {
		name string
		mod  time.Time
		size int64
	}
	var files []logFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, logFile{e.Name(), info.ModTime(), info.Size()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	var (
		errs      []error
		succeeded = map[string]int{}
		failed    int
		size      int64
	)
	for _, f := range files {
		var drop bool
		if job, found := ok[f.name]; found {
			succeeded[job]++
			drop = succeeded[job] > keep.LogsOK
		} else {
			failed++
			size += f.size
			drop = now.Sub(f.mod) > keep.ErrorAge || failed > 1 && size > keep.ErrorsSize
		}
		if drop {
			if err := os.Remove(filepath.Join(dir, f.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	// Otherwise a power failure after the rename could leave an empty file.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
