// Package config loads and validates the plakar-desktop configuration file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"
)

// CurrentVersion is the configuration format version understood by this build.
const CurrentVersion = 1

// DefaultStaleAfter is used when notifications.stale_after is not set.
const DefaultStaleAfter = 72 * time.Hour

// DefaultUIIdleTimeout is used when ui.idle_timeout is not set.
const DefaultUIIdleTimeout = 30 * time.Minute

// Config is the root of config.yml.
type Config struct {
	Version  int `yaml:"version"`
	Settings `yaml:",inline"`
	Jobs     []Job `yaml:"jobs"`
}

// Settings are the preferences of the application, i.e. everything but the jobs.
type Settings struct {
	Plakar        Plakar        `yaml:"plakar"`
	Conditions    Conditions    `yaml:"conditions"`
	Notifications Notifications `yaml:"notifications"`
	UI            UI            `yaml:"ui"`
	Logs          Logs          `yaml:"logs"`
}

// validate applies defaults; the error, if any, is a FieldErrors.
func (s *Settings) validate() error {
	var errs FieldErrors
	fail := func(field, message string) {
		errs = append(errs, FieldError{Field: field, Message: field + " " + message})
	}
	if s.Plakar.Binary == "" {
		s.Plakar.Binary = "plakar"
	}
	if s.Notifications.StaleAfter == 0 {
		s.Notifications.StaleAfter = DefaultStaleAfter
	}
	if s.Notifications.StaleAfter < 0 {
		fail("notifications.stale_after", "must be positive")
	}
	if s.UI.IdleTimeout != nil && *s.UI.IdleTimeout < 0 {
		fail("ui.idle_timeout", "must be positive or 0 (disabled)")
	}
	if s.Logs.Successful() < 0 {
		fail("logs.keep_successful", "must be 0 or more")
	}
	if d := s.Logs.ErrorsDays(); d < 1 || d > 36500 {
		fail("logs.keep_errors_days", "must be between 1 and 36500")
	}
	if n := s.Logs.ErrorsSizeMB(); n < 1 || n > 1<<20 {
		fail("logs.max_errors_size_mb", "must be between 1 and 1048576")
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

// Conditions holds when scheduled runs are put on hold.
type Conditions struct {
	DisableOnBattery bool  `yaml:"disable_on_battery"`
	DisableOnMetered *bool `yaml:"disable_on_metered"`
}

// OnMetered reports whether metered connections put scheduled runs on hold (default true).
func (c Conditions) OnMetered() bool { return c.DisableOnMetered == nil || *c.DisableOnMetered }

// Logs holds how long the logs of runs are kept.
type Logs struct {
	KeepSuccessful  *int `yaml:"keep_successful"`
	KeepErrorsDays  *int `yaml:"keep_errors_days"`
	MaxErrorsSizeMB *int `yaml:"max_errors_size_mb"`
}

func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// Successful is the number of logs of successful runs kept for each job (default 50).
func (l Logs) Successful() int { return intOr(l.KeepSuccessful, 50) }

// ErrorsDays is how long runs with errors and their logs are kept (default one year).
func (l Logs) ErrorsDays() int { return intOr(l.KeepErrorsDays, 365) }

// ErrorsSizeMB bounds the total size of the logs of runs with errors (default 500).
func (l Logs) ErrorsSizeMB() int { return intOr(l.MaxErrorsSizeMB, 500) }

// UI holds settings of the plakar web UI processes started from the tray.
type UI struct {
	// IdleTimeout stops a `plakar ui` process this long after it was last opened from
	// the tray. 0 disables it; unset means DefaultUIIdleTimeout.
	IdleTimeout *time.Duration `yaml:"idle_timeout"`
}

// IdleTimeoutOrDefault returns the effective idle timeout (0 means disabled).
func (u UI) IdleTimeoutOrDefault() time.Duration {
	if u.IdleTimeout == nil {
		return DefaultUIIdleTimeout
	}
	return *u.IdleTimeout
}

// Plakar holds how the plakar binary is invoked.
type Plakar struct {
	// Binary is a path or a name looked up in PATH.
	Binary string `yaml:"binary"`
	// ExtraArgs are global options passed before "at" on every command.
	ExtraArgs []string `yaml:"extra_args"`
}

// Notifications holds desktop notification preferences.
type Notifications struct {
	OnSuccess  bool          `yaml:"on_success"`
	OnFailure  *bool         `yaml:"on_failure"`
	StaleAfter time.Duration `yaml:"stale_after"`
}

// NotifyOnFailure reports whether failures trigger a notification (default true).
func (n Notifications) NotifyOnFailure() bool {
	return n.OnFailure == nil || *n.OnFailure
}

// Job is a scheduled backup of a set of paths to a plakar store.
type Job struct {
	// Name identifies the job and its snapshots (-job); it must not change once the job
	// has run. Label is what is displayed instead, if set.
	Name  string `yaml:"name"`
	Label string `yaml:"label"`
	// Enabled is false for jobs that are kept but not scheduled (default true).
	Enabled    *bool      `yaml:"enabled"`
	Store      string     `yaml:"store"`
	Paths      []string   `yaml:"paths"`
	Ignore     []string   `yaml:"ignore"`
	IgnoreFile string     `yaml:"ignore_file"`
	Tags       []string   `yaml:"tags"`
	Schedule   string     `yaml:"schedule"`
	CatchUp    *bool      `yaml:"catch_up"`
	Check      bool       `yaml:"check"`
	Retention  *Retention `yaml:"retention"`

	// Parsed schedules, filled by Validate.
	BackupSchedule    cron.Schedule `yaml:"-"`
	RetentionSchedule cron.Schedule `yaml:"-"`
}

// Retention applies a named plakar policy to the job's snapshots on a schedule.
type Retention struct {
	Policy   string `yaml:"policy"`
	Schedule string `yaml:"schedule"`
}

// IsEnabled reports whether the job is scheduled (default true).
func (j Job) IsEnabled() bool {
	return j.Enabled == nil || *j.Enabled
}

// DisplayName returns the label of the job, or its name.
func (j Job) DisplayName() string {
	if j.Label != "" {
		return j.Label
	}
	return j.Name
}

// CatchUpEnabled reports whether missed runs are caught up (default true).
func (j Job) CatchUpEnabled() bool {
	return j.CatchUp == nil || *j.CatchUp
}

// DefaultPath returns the default location of config.yml.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "plakar-desktop", "config.yml"), nil
}

// Load reads and validates the configuration at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse decodes and validates a configuration document.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	// Do not ignore what follows silently.
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("parse config: the file must contain a single YAML document (remove what follows the \"---\" line)")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

var jobNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// ParseSchedule parses a 5-field cron expression or a descriptor such as "@daily".
func ParseSchedule(expr string) (cron.Schedule, error) { return cronParser.Parse(expr) }

// Validate applies defaults, normalizes values and checks the configuration.
func (c *Config) Validate() error {
	if c.Version == 0 {
		c.Version = CurrentVersion
	}
	if c.Version != CurrentVersion {
		return fmt.Errorf("unsupported config version %d (expected %d)", c.Version, CurrentVersion)
	}
	if err := c.Settings.validate(); err != nil {
		return err
	}

	var errs []error
	seen := map[string]bool{}
	for i := range c.Jobs {
		j := &c.Jobs[i]
		if err := j.validate(); err != nil {
			errs = append(errs, fmt.Errorf("job #%d (%s): %w", i+1, j.Name, err))
			continue
		}
		if seen[j.Name] {
			errs = append(errs, fmt.Errorf("job #%d: duplicate name %q", i+1, j.Name))
		}
		seen[j.Name] = true
	}
	return errors.Join(errs...)
}

// FieldError is a validation error of one setting.
type FieldError struct {
	Field   string // YAML key, e.g. "schedule" or "logs.keep_successful"
	Message string
}

// FieldErrors lists everything wrong with a job, or with the preferences.
type FieldErrors []FieldError

func (e FieldErrors) Error() string {
	msgs := make([]string, len(e))
	for i, f := range e {
		msgs[i] = f.Message
	}
	return strings.Join(msgs, "; ")
}

// Validated checks a job without modifying it; the error, if any, is a FieldErrors.
func (j Job) Validated() error {
	j.Paths = append([]string(nil), j.Paths...)
	return j.validate()
}

// validate normalizes the job; the error, if any, is a FieldErrors.
func (j *Job) validate() error {
	var errs FieldErrors
	fail := func(field, format string, args ...any) {
		errs = append(errs, FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	schedule := func(field, what, expr string) cron.Schedule {
		if expr == "" {
			fail(field, "%s is required (5-field cron expression)", what)
			return nil
		}
		s, err := ParseSchedule(expr)
		if err != nil {
			fail(field, "invalid %s %q: %v", what, expr, err)
			return nil
		}
		return s
	}

	if !jobNameRe.MatchString(j.Name) {
		fail("name", "name must be non-empty and contain only letters, digits, '.', '_' or '-'")
	}
	if strings.ContainsFunc(j.Label, unicode.IsControl) {
		fail("label", "label must be a single line of text")
	}
	j.Store = NormalizeStore(j.Store)
	if j.Store == "" {
		fail("store", "store is required (name of a store from `plakar store add`)")
	}
	if len(j.Paths) == 0 {
		fail("paths", "at least one path is required")
	}
	for i, p := range j.Paths {
		ep, err := ExpandPath(p)
		if err != nil {
			fail("paths", "%v", err)
			continue
		}
		j.Paths[i] = ep
	}
	if j.IgnoreFile != "" {
		if ep, err := ExpandPath(j.IgnoreFile); err != nil {
			fail("ignore_file", "%v", err)
		} else {
			j.IgnoreFile = ep
		}
	}
	for _, t := range j.Tags {
		if t == "" || strings.Contains(t, ",") {
			fail("tags", "invalid tag %q", t)
		}
	}
	j.BackupSchedule = schedule("schedule", "schedule", j.Schedule)
	if j.Retention != nil {
		if j.Retention.Policy == "" {
			fail("retention.policy", "retention.policy is required")
		}
		j.RetentionSchedule = schedule("retention.schedule", "retention schedule", j.Retention.Schedule)
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

// NormalizeStore turns "name" or "@name" into "@name".
func NormalizeStore(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "@" + strings.TrimPrefix(s, "@")
}

// ExpandPath expands a leading "~" and requires an absolute result.
func ExpandPath(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path %q must be absolute or start with ~/", p)
	}
	return filepath.Clean(p), nil
}

// Job returns the job with the given name.
func (c *Config) Job(name string) (*Job, bool) {
	for i := range c.Jobs {
		if c.Jobs[i].Name == name {
			return &c.Jobs[i], true
		}
	}
	return nil, false
}

// Example is written when no configuration file exists yet.
const Example = `# plakar-desktop configuration.
# Stores are configured with the plakar CLI (plakar store add ...) and referenced here by name.
version: 1

plakar:
  binary: plakar          # path or name in PATH
  extra_args: []          # global options passed to every plakar command

conditions:               # scheduled runs are put on hold, "Back up now" always works
  disable_on_battery: false
  disable_on_metered: true # metered connections, e.g. through a phone

notifications:
  on_success: false
  on_failure: true
  stale_after: 72h        # warn when no backup succeeded within this duration

ui:
  idle_timeout: 30m       # stop a plakar ui process 30 min after it was last opened from the tray (0: never)

logs:
  keep_successful: 50     # logs of successful runs kept, per job
  keep_errors_days: 365   # runs with errors and their logs
  max_errors_size_mb: 500 # total size of the logs of runs with errors (the oldest are deleted first)

jobs: []
# jobs:
#   - name: home                  # identifies the snapshots of the job: do not change it afterwards
#     label: Home folder          # optional, displayed instead of the name
#     enabled: true               # false: keep the job but do not schedule it
#     store: "@mystore"           # a store defined with: plakar store add mystore ...
#     paths:
#       - ~/Documents
#     ignore:
#       - node_modules/
#       - .cache/
#     tags: [laptop]
#     schedule: "0 * * * *"       # 5-field cron, local time
#     catch_up: true              # run missed backups at startup / resume
#     check: false
#     retention:
#       policy: weekly            # see: plakar policy show
#       schedule: "30 12 * * 0"
`

// WriteExample creates path with the example configuration if it does not exist.
func WriteExample(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, []byte(Example), 0o600); err != nil {
		return false, err
	}
	return true, nil
}
