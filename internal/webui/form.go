package webui

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/enix/plakar-desktop/internal/config"
)

// scheduleForm edits a cron expression. Every field is always submitted, only those of
// the selected kind are used.
type scheduleForm struct {
	Kind    string // hourly, daily, weekly or custom
	Minute  string // hourly
	Time    string // daily, weekly: "15:04"
	Weekday string // weekly: 0 (Sunday) to 6
	Expr    string // custom
}

var simpleCron = regexp.MustCompile(`^([0-9]{1,2}) (\*|[0-9]{1,2}) \* \* (\*|[0-6])$`)

func newScheduleForm(expr string) scheduleForm {
	f := scheduleForm{Kind: "custom", Minute: "0", Time: "12:00", Weekday: "0", Expr: expr}
	simple := strings.Join(strings.Fields(expr), " ")
	switch simple {
	case "@hourly":
		simple = "0 * * * *"
	case "@daily", "@midnight":
		simple = "0 0 * * *"
	case "@weekly":
		simple = "0 0 * * 0"
	}
	m := simpleCron.FindStringSubmatch(simple)
	if m == nil {
		return f
	}
	minute, _ := strconv.Atoi(m[1])
	hour, _ := strconv.Atoi(m[2])
	switch {
	case minute > 59 || hour > 23:
	case m[2] == "*" && m[3] == "*":
		f.Kind, f.Minute = "hourly", strconv.Itoa(minute)
	case m[2] == "*":
	case m[3] == "*":
		f.Kind, f.Time = "daily", fmt.Sprintf("%02d:%02d", hour, minute)
	default:
		f.Kind, f.Time, f.Weekday = "weekly", fmt.Sprintf("%02d:%02d", hour, minute), m[3]
	}
	return f
}

func readScheduleForm(v url.Values, prefix string) scheduleForm {
	get := func(k string) string { return strings.TrimSpace(v.Get(prefix + k)) }
	return scheduleForm{Kind: get("kind"), Minute: get("minute"), Time: get("time"), Weekday: get("weekday"), Expr: get("expr")}
}

// cron returns the cron expression, or an error to show next to the field.
func (f scheduleForm) cron() (string, error) {
	expr := f.Expr
	switch f.Kind {
	case "hourly":
		m, err := strconv.Atoi(f.Minute)
		if err != nil || m < 0 || m > 59 {
			return "", fmt.Errorf("the minute must be between 0 and 59")
		}
		expr = fmt.Sprintf("%d * * * *", m)
	case "daily", "weekly":
		t, err := time.Parse("15:04", f.Time)
		if err != nil {
			return "", fmt.Errorf("a time is required, for example 12:30")
		}
		expr = fmt.Sprintf("%d %d * * *", t.Minute(), t.Hour())
		if f.Kind == "weekly" {
			expr = fmt.Sprintf("%d %d * * %s", t.Minute(), t.Hour(), f.Weekday)
		}
	}
	if expr == "" {
		return "", fmt.Errorf("a cron expression is required, for example 0 * * * *")
	}
	if _, err := config.ParseSchedule(expr); err != nil {
		return "", fmt.Errorf("invalid schedule %q: %v", expr, err)
	}
	return expr, nil
}

// Preview describes the next three runs.
func (f scheduleForm) Preview() string {
	expr, err := f.cron()
	if err != nil {
		return err.Error()
	}
	s, err := config.ParseSchedule(expr)
	if err != nil {
		return err.Error()
	}
	var runs []string
	t := time.Now()
	for range 3 {
		if t = s.Next(t); t.IsZero() {
			break
		}
		runs = append(runs, t.Format("Mon 2 Jan 15:04"))
	}
	if len(runs) == 0 {
		return "This schedule never runs"
	}
	return "Next runs: " + strings.Join(runs, ", ")
}

// jobForm is the content of the job editor.
type jobForm struct {
	Label, Name, Store string
	Paths, Ignore      string // one per line
	Schedule           scheduleForm
	Policy             string // "" disables retention
	RetentionSchedule  scheduleForm
	Tags, IgnoreFile   string
	Check, CatchUp     bool
}

func newJobForm(j config.Job) jobForm {
	f := jobForm{
		Label:             j.Label,
		Name:              j.Name,
		Store:             config.NormalizeStore(j.Store),
		Paths:             strings.Join(j.Paths, "\n"),
		Ignore:            strings.Join(j.Ignore, "\n"),
		Schedule:          newScheduleForm(j.Schedule),
		RetentionSchedule: newScheduleForm("30 12 * * 0"),
		Tags:              strings.Join(j.Tags, ", "),
		IgnoreFile:        j.IgnoreFile,
		Check:             j.Check,
		CatchUp:           j.CatchUpEnabled(),
	}
	if j.Retention != nil {
		f.Policy, f.RetentionSchedule = j.Retention.Policy, newScheduleForm(j.Retention.Schedule)
	}
	return f
}

func readJobForm(v url.Values) jobForm {
	get := func(k string) string { return strings.TrimSpace(v.Get(k)) }
	text := func(k string) string { return strings.ReplaceAll(v.Get(k), "\r\n", "\n") }
	return jobForm{
		Label:             get("label"),
		Name:              get("name"),
		Store:             get("store"),
		Paths:             text("paths"),
		Ignore:            text("ignore"),
		Schedule:          readScheduleForm(v, "schedule."),
		Policy:            get("policy"),
		RetentionSchedule: readScheduleForm(v, "retention."),
		Tags:              get("tags"),
		IgnoreFile:        get("ignore_file"),
		Check:             v.Get("check") != "",
		CatchUp:           v.Get("catch_up") != "",
	}
}

// apply returns j with the settings changed in the form. Settings that the form shows
// unchanged are kept exactly as they are written in the file.
func (f jobForm) apply(j config.Job) (config.Job, fieldErrors) {
	errs := fieldErrors{}
	was := newJobForm(j)
	j.Label = f.Label
	if f.Store != was.Store {
		j.Store = f.Store
	}
	if v := lines(f.Paths); !slices.Equal(v, lines(was.Paths)) {
		j.Paths = v
	}
	if v := lines(f.Ignore); !slices.Equal(v, lines(was.Ignore)) {
		j.Ignore = v
	}
	if f.Tags != was.Tags {
		j.Tags = nil
		for t := range strings.SplitSeq(f.Tags, ",") {
			if t = strings.TrimSpace(t); t != "" {
				j.Tags = append(j.Tags, t)
			}
		}
	}
	j.IgnoreFile = f.IgnoreFile
	j.Check = f.Check
	if f.CatchUp != was.CatchUp {
		j.CatchUp = &f.CatchUp
	}
	schedule := func(field string, now, was scheduleForm, expr string) string {
		if now == was && expr != "" {
			return expr
		}
		expr, err := now.cron()
		if err != nil {
			errs[field] = err.Error()
		}
		return expr
	}
	j.Schedule = schedule("schedule", f.Schedule, was.Schedule, j.Schedule)
	if f.Policy == "" {
		j.Retention = nil
	} else {
		r := config.Retention{}
		if j.Retention != nil {
			r = *j.Retention
		}
		r.Policy = f.Policy
		r.Schedule = schedule("retention.schedule", f.RetentionSchedule, was.RetentionSchedule, r.Schedule)
		j.Retention = &r
	}
	return j, errs
}

// lines splits a text area, dropping blank lines.
func lines(s string) []string {
	var out []string
	for l := range strings.SplitSeq(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// jobName derives a job name from its label: "Données perso" becomes "donnees-perso".
func jobName(label string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(label)) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case unicode.Is(unicode.Mn, r): // accent
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	s := b.String()
	return strings.Trim(s[:min(len(s), 40)], "-")
}

// fieldErrors maps the key of a setting to its error.
type fieldErrors map[string]string

func (e fieldErrors) add(errs config.FieldErrors) {
	for _, f := range errs {
		if e[f.Field] == "" {
			e[f.Field] = f.Message
		}
	}
}
