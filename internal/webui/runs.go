package webui

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/state"
)

const (
	runsPerPage = 50
	// maxLogShown bounds the log in a page: plakar writes one line per file. The whole
	// log is available as plain text.
	maxLogShown = 512 << 10
)

// runRow is a run as displayed.
type runRow struct {
	state.Run
	JobLabel string
	State    string // CSS class
	Text     string
}

func (r runRow) Running() bool   { return r.End.IsZero() }
func (r runRow) Started() string { return r.Start.Local().Format("Mon 2 Jan 2006 15:04") }

func (r runRow) Operation() string {
	if r.Kind == state.KindRetention {
		return "Retention"
	}
	return "Backup"
}

func (r runRow) StartedBy() string {
	switch r.Trigger {
	case state.TriggerCatchUp:
		return "Catch-up"
	case state.TriggerManual:
		return "Manual"
	}
	return "Schedule"
}

func (r runRow) Duration() string {
	end := r.End
	if r.Running() {
		end = time.Now() // so far
	}
	d := end.Sub(r.Start)
	if d < time.Second {
		return "< 1s"
	}
	return d.Round(time.Second).String()
}

// Detail is the message of the run unless it only repeats its state.
func (r runRow) Detail() string {
	if r.Status == state.StatusSuccess {
		return ""
	}
	return r.Message
}

// labels returns the display names of the current jobs.
func (s *Server) labels() map[string]string {
	out := map[string]string{}
	for _, j := range s.backend.Summary().Jobs {
		out[j.Name] = j.DisplayName()
	}
	return out
}

func newRunRow(r state.Run, labels map[string]string) runRow {
	row := runRow{Run: r, JobLabel: labels[r.Job]}
	if row.JobLabel == "" {
		row.JobLabel = r.Job // deleted job
	}
	switch {
	case row.Running():
		row.State, row.Text = "running", "Running…"
	case r.Status == state.StatusSuccess:
		row.State, row.Text = "ok", "OK"
	case r.Status == state.StatusWarning:
		row.State, row.Text = "warning", "Completed with errors"
	default:
		row.State, row.Text = "failure", "Failed"
	}
	return row
}

// listRuns shows the history of a job, or of all jobs.
func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	job := r.URL.Query().Get("job")
	runs := s.backend.Runs(job)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	last := max(1, (len(runs)+runsPerPage-1)/runsPerPage)
	page = min(max(page, 1), last)
	link := func(n int) string {
		if n < 1 || n > last {
			return ""
		}
		return "/runs?" + url.Values{"job": {job}, "page": {strconv.Itoa(n)}}.Encode()
	}
	labels := s.labels()
	p := struct {
		Title, Job   string
		Total        int
		Runs         []runRow
		Newer, Older string
		Logs         config.Logs
	}{Logs: s.backend.LogSettings(), Title: "All runs", Job: job, Total: len(runs), Newer: link(page - 1), Older: link(page + 1)}
	if job != "" {
		p.Title = "Runs of " + newRunRow(state.Run{Job: job}, labels).JobLabel
	}
	for _, run := range runs[(page-1)*runsPerPage : min(page*runsPerPage, len(runs))] {
		p.Runs = append(p.Runs, newRunRow(run, labels))
	}
	s.render(w, http.StatusOK, "runs.html", p)
}

// findRun returns the run designated by the request, or answers that it does not exist.
func (s *Server) findRun(w http.ResponseWriter, r *http.Request) (state.Run, bool) {
	id := r.URL.Query().Get("id")
	for _, run := range s.backend.Runs("") {
		if run.ID == id && id != "" {
			return run, true
		}
	}
	s.renderList(w, r, http.StatusNotFound, errors.New("This run is no longer in the history."))
	return state.Run{}, false
}

// showLog shows a run with the end of its log.
func (s *Server) showLog(w http.ResponseWriter, r *http.Request) {
	run, ok := s.findRun(w, r)
	if !ok {
		return
	}
	p := struct {
		runRow
		Log      logText
		HideOK   bool
		Missing  bool
		ReadFail string
		Logs     config.Logs
	}{Logs: s.backend.LogSettings(), runRow: newRunRow(run, s.labels()), HideOK: r.URL.Query().Get("hide") == "ok"}
	log, err := readLog(run.LogFile, p.HideOK, maxLogShown)
	switch {
	case errors.Is(err, fs.ErrNotExist) || run.LogFile == "":
		p.Missing = true
	case err != nil:
		p.ReadFail = err.Error()
	}
	p.Log = log
	s.render(w, http.StatusOK, "log.html", p)
}

// rawLog serves the whole log as plain text.
func (s *Server) rawLog(w http.ResponseWriter, r *http.Request) {
	run, ok := s.findRun(w, r)
	if !ok {
		return
	}
	f, err := os.Open(run.LogFile)
	if err != nil {
		http.Error(w, "The log of this run is not available.", http.StatusNotFound)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.Copy(w, f)
}

type logText struct {
	Text   string
	Cut    bool // the beginning is missing
	Hidden int  // number of lines filtered out
}

// okLine matches the line plakar writes for each file or folder saved without error.
var okLine = regexp.MustCompile(`^[0-9a-f]+: OK ✓ `)

// readLog returns the last limit bytes of a log, starting at a line, optionally without
// the lines of files saved without error.
func readLog(path string, hideOK bool, limit int) (logText, error) {
	var out logText
	f, err := os.Open(path)
	if err != nil {
		return out, err
	}
	defer f.Close()

	var buf []byte
	if hideOK {
		rd := bufio.NewReaderSize(f, 64<<10)
		for {
			line, err := rd.ReadBytes('\n')
			if okLine.Match(line) {
				out.Hidden++
			} else {
				buf = append(buf, line...)
			}
			if len(buf) > 2*limit {
				buf = append(buf[:0], buf[len(buf)-limit-1:]...)
				out.Cut = true
			}
			if err == io.EOF {
				break
			} else if err != nil {
				return out, err
			}
		}
	} else {
		fi, err := f.Stat()
		if err != nil {
			return out, err
		}
		if skip := fi.Size() - int64(limit) - 1; skip > 0 {
			if _, err := f.Seek(skip, io.SeekStart); err != nil {
				return out, err
			}
			out.Cut = true
		}
		// The log of a run in progress grows: do not follow it.
		if buf, err = io.ReadAll(io.LimitReader(f, int64(limit)+1)); err != nil {
			return out, err
		}
	}
	if len(buf) > limit {
		out.Cut = true
		buf = buf[len(buf)-limit-1:]
	}
	if out.Cut {
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		}
	}
	out.Text = strings.ToValidUTF8(string(buf), "\uFFFD")
	return out, nil
}
