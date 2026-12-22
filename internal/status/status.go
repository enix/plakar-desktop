// Package status computes per-job and aggregated backup status.
package status

import (
	"fmt"
	"time"

	"github.com/enix/plakar-desktop/internal/state"
)

// Level is a job status, ordered by increasing severity.
type Level int

const (
	Unknown Level = iota
	OK
	Paused
	Warning
	Stale
	Failure
)

func (l Level) String() string {
	switch l {
	case OK:
		return "ok"
	case Paused:
		return "paused"
	case Warning:
		return "warning"
	case Stale:
		return "stale"
	case Failure:
		return "failure"
	default:
		return "unknown"
	}
}

// MarshalText implements encoding.TextMarshaler.
func (l Level) MarshalText() ([]byte, error) { return []byte(l.String()), nil }

// Job is the status of one job.
type Job struct {
	Name        string     `json:"name"`
	Label       string     `json:"label,omitempty"`
	Store       string     `json:"store"`
	Disabled    bool       `json:"disabled,omitempty"`
	Level       Level      `json:"level"`
	Running     bool       `json:"running"`
	LastRun     *state.Run `json:"last_run,omitempty"`
	LastSuccess time.Time  `json:"last_success,omitzero"`
	Next        time.Time  `json:"next,omitzero"`
}

// DisplayName returns the label of the job, or its name.
func (j Job) DisplayName() string {
	if j.Label != "" {
		return j.Label
	}
	return j.Name
}

// Input is what Compute needs to know about a job.
type Input struct {
	LastRun     *state.Run // last backup run, if any
	LastSuccess time.Time  // last successful backup, including snapshots found in the store
	StaleAfter  time.Duration
	Now         time.Time
}

// Compute returns the level of a job (pause and running are handled by the caller).
func Compute(in Input) Level {
	if in.LastRun != nil && in.LastRun.Status == state.StatusFailure {
		return Failure
	}
	if in.LastSuccess.IsZero() {
		return Unknown
	}
	if in.StaleAfter > 0 && in.Now.Sub(in.LastSuccess) > in.StaleAfter {
		return Stale
	}
	if in.LastRun != nil && in.LastRun.Status == state.StatusWarning {
		return Warning
	}
	return OK
}

// Summary is the aggregated status shown by the tray.
type Summary struct {
	Level   Level     `json:"level"`
	Running bool      `json:"running"`
	Paused  bool      `json:"paused"`
	Hold    string    `json:"hold,omitempty"` // why scheduled runs wait, e.g. "on battery"
	Jobs    []Job     `json:"jobs"`
	Latest  *Job      `json:"-"` // job with the most recent successful backup
	At      time.Time `json:"at"`
}

// Aggregate combines job statuses: the most severe level of enabled jobs wins, and a
// pause, or runs on hold for the given reason, replace ok/unknown.
func Aggregate(jobs []Job, paused bool, hold string, now time.Time) Summary {
	s := Summary{Jobs: jobs, Paused: paused, Hold: hold, At: now}
	for i := range jobs {
		j := &jobs[i]
		if !j.Disabled && j.Level > s.Level {
			s.Level = j.Level
		}
		if j.Running {
			s.Running = true
		}
		if !j.LastSuccess.IsZero() && (s.Latest == nil || j.LastSuccess.After(s.Latest.LastSuccess)) {
			s.Latest = j
		}
	}
	if (paused || hold != "" && len(jobs) > 0) && s.Level < Paused {
		s.Level = Paused
	}
	return s
}

// Ago formats the time elapsed since t in a compact human form.
func Ago(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

// When formats a future time relative to now (time of day if today, else date and time).
func When(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	if !t.After(now) {
		return "pending"
	}
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return t.Format("15:04")
	}
	return t.Format("Mon 02 Jan 15:04")
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (l *Level) UnmarshalText(b []byte) error {
	for _, v := range []Level{Unknown, OK, Paused, Warning, Stale, Failure} {
		if v.String() == string(b) {
			*l = v
			return nil
		}
	}
	return fmt.Errorf("unknown status level %q", b)
}
