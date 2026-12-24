package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/enix/plakar-desktop/internal/config"
)

const conflictMessage = "The configuration file was changed by something else in the meantime. Nothing was saved and your input is kept: save again to apply it to the current file."

// commonPatterns are proposed as exclusions.
var commonPatterns = []string{"node_modules/", ".venv/", "__pycache__/", ".cache/", ".local/share/Trash/", "*.tmp"}

type option struct {
	Value, Text string
	Selected    bool
}

type editorPage struct {
	CSRF     string
	Revision string
	New      bool
	Title    string
	Form     jobForm
	Errors   fieldErrors
	Error    string // not related to a field
	Stores   []option
	Policies []option
	Patterns []string
	Missing  string // warning about folders
}

// ScheduleField is what the "schedule" template needs.
type ScheduleField struct {
	Prefix, Legend, Error string
	Form                  scheduleForm
}

// BackupField returns the schedule of the backups.
func (p editorPage) BackupField() ScheduleField {
	return ScheduleField{"schedule.", "Schedule", p.Errors["schedule"], p.Form.Schedule}
}

// RetentionField returns the schedule of the retention.
func (p editorPage) RetentionField() ScheduleField {
	return ScheduleField{"retention.", "Retention schedule", p.Errors["retention.schedule"], p.Form.RetentionSchedule}
}

// Kinds lists the kinds of schedule.
func (f ScheduleField) Kinds() []option {
	return options(f.Form.Kind, "hourly", "Every hour", "daily", "Every day", "weekly", "Every week", "custom", "Custom (cron)")
}

// Weekdays lists the days of the week, from Monday.
func (f ScheduleField) Weekdays() []option {
	return options(f.Form.Weekday, "1", "Monday", "2", "Tuesday", "3", "Wednesday", "4", "Thursday", "5", "Friday", "6", "Saturday", "0", "Sunday")
}

func options(selected string, valueText ...string) []option {
	var out []option
	for i := 0; i < len(valueText); i += 2 {
		out = append(out, option{valueText[i], valueText[i+1], valueText[i] == selected})
	}
	return out
}

// choices lists names, keeping a selected one that does not exist.
func choices(selected string, names []string) []option {
	var out []option
	for _, n := range names {
		out = append(out, option{n, n, n == selected})
	}
	if selected != "" && !slices.Contains(names, selected) {
		out = append(out, option{selected, selected + " (not found)", true})
	}
	return out
}

func (s *Server) renderEditor(w http.ResponseWriter, r *http.Request, code int, p editorPage) {
	p.CSRF = csrfOf(r)
	p.Patterns = commonPatterns
	p.Missing = s.paths.missingText(lines(p.Form.Paths))
	var stores []string
	configured, _ := s.backend.Stores()
	stores = append(stores, configured...)
	p.Stores = choices(p.Form.Store, stores)
	policies, err := s.backend.Policies()
	if err != nil && p.Error == "" {
		p.Error = "Cannot read the plakar policies: " + err.Error()
	}
	var names []string
	for _, pol := range policies {
		if !pol.Missing {
			names = append(names, pol.Name)
		}
	}
	p.Policies = choices(p.Form.Policy, names)
	s.render(w, code, "editor.html", p)
}

func (s *Server) newJob(w http.ResponseWriter, r *http.Request) {
	snap, err := s.backend.ReadConfig()
	if err != nil {
		s.renderList(w, r, http.StatusUnprocessableEntity, err)
		return
	}
	stores, def := s.backend.Stores()
	if len(stores) == 0 {
		s.renderList(w, r, http.StatusOK, errors.New("Create a datastore first: a job needs one to back up to."))
		return
	}
	j := config.Job{Schedule: "0 12 * * *", Store: def}
	if def == "" && len(stores) == 1 {
		j.Store = stores[0]
	}
	if from := r.URL.Query().Get("from"); from != "" {
		src, ok := findJob(snap, from)
		if !ok {
			s.renderList(w, r, http.StatusNotFound, config.ErrJobNotFound)
			return
		}
		j = src
		j.Label, j.Name = src.DisplayName()+" (copy)", ""
	}
	s.renderEditor(w, r, http.StatusOK, editorPage{New: true, Title: "New job", Revision: snap.Revision, Form: newJobForm(j)})
}

func (s *Server) editJob(w http.ResponseWriter, r *http.Request) {
	snap, err := s.backend.ReadConfig()
	if err != nil {
		s.renderList(w, r, http.StatusUnprocessableEntity, err)
		return
	}
	j, ok := findJob(snap, r.URL.Query().Get("job"))
	if !ok {
		s.renderList(w, r, http.StatusNotFound, config.ErrJobNotFound)
		return
	}
	p := editorPage{Title: "Edit " + j.DisplayName(), Revision: snap.Revision, Form: newJobForm(j), Errors: fieldErrors{}}
	var invalid config.FieldErrors
	if errors.As(j.Validated(), &invalid) {
		p.Errors.add(invalid)
	}
	s.renderEditor(w, r, http.StatusOK, p)
}

func findJob(snap *config.Snapshot, name string) (config.Job, bool) {
	i := slices.IndexFunc(snap.Config.Jobs, func(j config.Job) bool { return j.Name == name })
	if i < 0 {
		return config.Job{}, false
	}
	return snap.Config.Jobs[i], true
}

// saveJob handles the form of the editor, for a new or an existing job.
func (s *Server) saveJob(isNew bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		form := readJobForm(r.PostForm)
		var errs fieldErrors
		err := s.backend.EditConfig(r.PostForm.Get("revision"), func(e *config.Editor) error {
			base := config.Job{}
			if !isNew {
				var ok bool
				if base, ok = e.Job(form.Name); !ok {
					return config.ErrJobNotFound
				}
			}
			var j config.Job
			j, errs = form.apply(base)
			save := e.UpdateJob
			if isNew {
				save = e.AddJob
				j.Name = form.Name
				if j.Name == "" {
					j.Name = freeName(e, jobName(form.Label))
				}
			}
			err := save(j)
			var invalid config.FieldErrors
			if errors.As(err, &invalid) {
				errs.add(invalid)
			}
			return err
		})
		if err == nil {
			done := "saved"
			if isNew {
				done = "created"
			}
			s.finish(w, r, done, nil)
			return
		}
		if errors.Is(err, config.ErrJobNotFound) {
			s.finish(w, r, "", err)
			return
		}

		p := editorPage{New: isNew, Title: "New job", Revision: r.PostForm.Get("revision"), Form: form, Errors: errs}
		if !isNew {
			p.Title = "Edit " + (config.Job{Name: form.Name, Label: form.Label}).DisplayName()
		}
		code := http.StatusUnprocessableEntity
		switch {
		case errors.Is(err, config.ErrConflict):
			code = http.StatusConflict
			p.Error = conflictMessage
			if snap, err := s.backend.ReadConfig(); err == nil {
				p.Revision = snap.Revision
			}
		case len(errs) == 0:
			p.Error = err.Error()
		}
		s.renderEditor(w, r, code, p)
	}
}

// freeName returns name, or name-2, name-3… if it is taken.
func freeName(e *config.Editor, name string) string {
	if name == "" {
		return ""
	}
	free := name
	for i := 2; ; i++ {
		if _, taken := e.Job(free); !taken {
			return free
		}
		free = name + "-" + strconv.Itoa(i)
	}
}

func (s *Server) previewSchedule(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(readScheduleForm(r.URL.Query(), "").Preview()))
}

// chooseFolders shows the native folder chooser and answers with the chosen paths.
func (s *Server) chooseFolders(w http.ResponseWriter, r *http.Request) {
	if !s.choosing.TryLock() {
		http.Error(w, "The folder chooser is already open.", http.StatusConflict)
		return
	}
	defer s.choosing.Unlock()
	paths, err := s.backend.ChooseFolders(r.Context())
	if err != nil {
		s.log.Warn("folder chooser", "err", err)
		http.Error(w, "Cannot open the folder chooser, type the paths instead: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	out := make([]string, 0, len(paths))
	home, _ := os.UserHomeDir()
	for _, p := range paths {
		if strings.ContainsAny(p, "\r\n") {
			http.Error(w, "A folder name with a line break is not supported.", http.StatusUnprocessableEntity)
			return
		}
		out = append(out, shorten(p, home))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// shorten writes paths under the home directory with "~".
func shorten(p, home string) string {
	if home == "" {
		return p
	}
	rel, err := filepath.Rel(home, p)
	switch {
	case err != nil || rel == ".." || strings.HasPrefix(rel, "../"):
		return p
	case rel == ".":
		return "~"
	}
	return "~/" + rel
}
