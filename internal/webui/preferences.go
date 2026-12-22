package webui

import (
	"errors"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
)

// durationForm edits a duration as a number and a unit.
type durationForm struct{ Value, Unit string }

var units = []struct {
	name string
	d    time.Duration
}{{"days", 24 * time.Hour}, {"hours", time.Hour}, {"minutes", time.Minute}}

func newDurationForm(d time.Duration) durationForm {
	for _, u := range units {
		if d != 0 && d%u.d == 0 {
			return durationForm{strconv.FormatInt(int64(d/u.d), 10), u.name}
		}
	}
	return durationForm{strconv.FormatInt(int64(d.Round(time.Minute)/time.Minute), 10), "minutes"}
}

// Units lists the units, with the current one selected.
func (f durationForm) Units() []option {
	return options(f.Unit, "minutes", "minutes", "hours", "hours", "days", "days")
}

func (f durationForm) duration(minimum int) (time.Duration, error) {
	n, err := strconv.Atoi(f.Value)
	if err != nil || n < minimum || n > 10000 {
		return 0, errors.New("must be a number between " + strconv.Itoa(minimum) + " and 10000")
	}
	for _, u := range units {
		if u.name == f.Unit {
			return time.Duration(n) * u.d, nil
		}
	}
	return 0, errors.New("unknown unit")
}

// preferencesForm is the content of the preferences page.
type preferencesForm struct {
	OnSuccess, OnFailure                 bool
	NotOnBattery, NotOnMetered           bool
	StaleAfter, IdleTimeout              durationForm
	KeepSuccessful, ErrorsDays, ErrorsMB string
	Binary, ExtraArgs                    string
}

func newPreferencesForm(s config.Settings) preferencesForm {
	stale := s.Notifications.StaleAfter
	if stale == 0 {
		stale = config.DefaultStaleAfter
	}
	binary := s.Plakar.Binary
	if binary == "" {
		binary = "plakar"
	}
	return preferencesForm{
		NotOnBattery:   s.Conditions.DisableOnBattery,
		NotOnMetered:   s.Conditions.OnMetered(),
		OnSuccess:      s.Notifications.OnSuccess,
		OnFailure:      s.Notifications.NotifyOnFailure(),
		StaleAfter:     newDurationForm(stale),
		IdleTimeout:    newDurationForm(s.UI.IdleTimeoutOrDefault()),
		KeepSuccessful: strconv.Itoa(s.Logs.Successful()),
		ErrorsDays:     strconv.Itoa(s.Logs.ErrorsDays()),
		ErrorsMB:       strconv.Itoa(s.Logs.ErrorsSizeMB()),
		Binary:         binary,
		ExtraArgs:      strings.Join(s.Plakar.ExtraArgs, "\n"),
	}
}

func readPreferencesForm(v url.Values) preferencesForm {
	get := func(k string) string { return strings.TrimSpace(v.Get(k)) }
	return preferencesForm{
		NotOnBattery:   v.Get("disable_on_battery") != "",
		NotOnMetered:   v.Get("disable_on_metered") != "",
		OnSuccess:      v.Get("on_success") != "",
		OnFailure:      v.Get("on_failure") != "",
		StaleAfter:     durationForm{get("stale_after"), get("stale_after.unit")},
		IdleTimeout:    durationForm{get("idle_timeout"), get("idle_timeout.unit")},
		KeepSuccessful: get("keep_successful"),
		ErrorsDays:     get("keep_errors_days"),
		ErrorsMB:       get("max_errors_size_mb"),
		Binary:         get("binary"),
		ExtraArgs:      strings.ReplaceAll(v.Get("extra_args"), "\r\n", "\n"),
	}
}

// apply returns s with the settings changed in the form; the others are kept as they are
// written in the file, or absent from it.
func (f preferencesForm) apply(s config.Settings) (config.Settings, fieldErrors) {
	errs := fieldErrors{}
	was := newPreferencesForm(s)
	s.Conditions.DisableOnBattery = f.NotOnBattery
	if f.NotOnMetered != was.NotOnMetered {
		s.Conditions.DisableOnMetered = &f.NotOnMetered
	}
	s.Notifications.OnSuccess = f.OnSuccess
	if f.OnFailure != was.OnFailure {
		s.Notifications.OnFailure = &f.OnFailure
	}
	if f.StaleAfter != was.StaleAfter {
		d, err := f.StaleAfter.duration(1)
		if err != nil {
			errs["notifications.stale_after"] = err.Error()
		}
		s.Notifications.StaleAfter = d
	}
	if f.IdleTimeout != was.IdleTimeout {
		d, err := f.IdleTimeout.duration(0)
		if err != nil {
			errs["ui.idle_timeout"] = err.Error()
		}
		s.UI.IdleTimeout = &d
	}
	number := func(key, now, was string, p **int) {
		if now == was {
			return
		}
		n, err := strconv.Atoi(now)
		if err != nil {
			errs[key] = "must be a whole number"
			return
		}
		*p = &n
	}
	number("logs.keep_successful", f.KeepSuccessful, was.KeepSuccessful, &s.Logs.KeepSuccessful)
	number("logs.keep_errors_days", f.ErrorsDays, was.ErrorsDays, &s.Logs.KeepErrorsDays)
	number("logs.max_errors_size_mb", f.ErrorsMB, was.ErrorsMB, &s.Logs.MaxErrorsSizeMB)
	if f.Binary != was.Binary {
		s.Plakar.Binary = f.Binary
		if f.Binary != "" { // empty: back to the default
			if _, err := exec.LookPath(f.Binary); err != nil {
				errs["plakar.binary"] = "this command cannot be run: " + err.Error()
			}
		}
	}
	if v := lines(f.ExtraArgs); !slices.Equal(v, lines(was.ExtraArgs)) {
		s.Plakar.ExtraArgs = v
	}
	return s, errs
}

type preferencesPage struct {
	CSRF, Revision, ConfigPath string
	Form                       preferencesForm
	Errors                     fieldErrors
	Error                      string
	Autostart                  bool
	AutostartOther             string // command started instead of this program
}

func (s *Server) renderPreferences(w http.ResponseWriter, r *http.Request, code int, p preferencesPage) {
	p.CSRF, p.ConfigPath = csrfOf(r), s.backend.ConfigPath()
	_, p.AutostartOther, _ = s.backend.Autostart()
	s.render(w, code, "preferences.html", p)
}

func (s *Server) showPreferences(w http.ResponseWriter, r *http.Request) {
	snap, err := s.backend.ReadConfig()
	if err != nil {
		s.renderList(w, r, http.StatusUnprocessableEntity, err)
		return
	}
	p := preferencesPage{Revision: snap.Revision, Form: newPreferencesForm(snap.Config.Settings)}
	if p.Autostart, _, err = s.backend.Autostart(); err != nil {
		p.Error = "Cannot read the autostart entry: " + err.Error()
	}
	s.renderPreferences(w, r, http.StatusOK, p)
}

// errInvalidForm stops an edit whose form has errors, which are shown next to the fields.
var errInvalidForm = errors.New("invalid form")

func (s *Server) savePreferences(w http.ResponseWriter, r *http.Request) {
	form := readPreferencesForm(r.PostForm)
	var errs fieldErrors
	err := s.backend.EditConfig(r.PostForm.Get("revision"), func(e *config.Editor) error {
		var settings config.Settings
		settings, errs = form.apply(e.Settings())
		err := e.UpdateSettings(settings)
		var invalid config.FieldErrors
		if errors.As(err, &invalid) {
			errs.add(invalid)
		}
		if err == nil && len(errs) > 0 {
			return errInvalidForm
		}
		return err
	})
	p := preferencesPage{Revision: r.PostForm.Get("revision"), Form: form, Errors: errs, Autostart: r.PostForm.Get("autostart") != ""}
	if err == nil {
		// Last, and not part of the file: nothing changes if the form is refused.
		on, _, err := s.backend.Autostart()
		if err != nil || on != p.Autostart {
			err = s.backend.SetAutostart(p.Autostart)
		}
		if err == nil {
			s.finish(w, r, "preferences", nil)
			return
		}
		p.Error = "The other preferences are saved, but the start with the session could not be changed: " + err.Error()
		if snap, err := s.backend.ReadConfig(); err == nil {
			p.Revision = snap.Revision
		}
		s.renderPreferences(w, r, http.StatusInternalServerError, p)
		return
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
	s.renderPreferences(w, r, code, p)
}
