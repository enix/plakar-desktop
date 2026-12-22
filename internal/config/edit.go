package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

var (
	// ErrConflict is returned when the file changed since the caller read it.
	ErrConflict = errors.New("the configuration file was changed by something else, reload it and try again")
	// ErrJobNotFound is returned when an edited job does not exist (anymore).
	ErrJobNotFound = errors.New("job not found")
	// ErrNotEditable is returned when the document cannot be changed safely, e.g. because
	// it shares values between jobs with YAML anchors.
	ErrNotEditable = errors.New("this configuration file uses YAML features that cannot be edited safely, please edit it by hand")
)

// editMu serializes edits made by this process.
var editMu sync.Mutex

// Snapshot is the content of the configuration file as written by the user: paths are not
// expanded and defaults are not applied, so that it can be edited and written back.
type Snapshot struct {
	Config Config
	// Revision identifies the content of the file; pass it to Edit.
	Revision string
}

// Read returns the current content of the configuration file without validating jobs, so
// that an invalid job can still be displayed and fixed. A missing file is an empty one.
func Read(path string) (*Snapshot, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := decodeRaw(data)
	if err != nil {
		return nil, err
	}
	return &Snapshot{Config: *cfg, Revision: Revision(data)}, nil
}

// Edit applies fn to the configuration file and returns the new revision. It fails with
// ErrConflict if the file is not at the given revision, and never writes a file that does
// not validate. Comments, formatting of untouched values and key order are kept.
//
// fn may be called more than once and must only act on the Editor.
func Edit(path, rev string, fn func(*Editor) error) (string, error) {
	editMu.Lock()
	defer editMu.Unlock()

	data, err := readFile(path)
	if err != nil {
		return "", err
	}
	if Revision(data) != rev {
		return "", ErrConflict
	}
	out, err := edit(data, true, fn)
	if errors.Is(err, ErrNotEditable) {
		// Blank line markers may themselves be the problem (e.g. in block scalars).
		out, err = edit(data, false, fn)
	}
	if err != nil {
		return "", err
	}
	if _, err := Parse(out); err != nil {
		return "", err
	}
	// Narrow the window in which an external change could be overwritten.
	if now, err := readFile(path); err != nil {
		return "", err
	} else if !bytes.Equal(now, data) {
		return "", ErrConflict
	}
	if err := writeFileAtomic(path, out); err != nil {
		return "", err
	}
	return Revision(out), nil
}

// Editor changes the jobs and preferences of a configuration document.
type Editor struct {
	root *yaml.Node // top-level mapping
	// Expected result, compared with the encoded document.
	settings Settings
	jobs     []Job
}

// AddJob appends a job.
func (e *Editor) AddJob(j Job) error {
	var errs FieldErrors
	if err := j.Validated(); err != nil && !errors.As(err, &errs) {
		return err
	}
	if e.index(j.Name) >= 0 {
		errs = append(errs, FieldError{Field: "name", Message: fmt.Sprintf("a job named %q already exists", j.Name)})
	}
	if len(errs) > 0 {
		return errs
	}
	seq, err := e.jobsNode()
	if err != nil {
		return err
	}
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if err := writeJob(n, Job{}, j); err != nil {
		return err
	}
	if len(seq.Content) == 0 {
		seq.Style = 0 // "[]" becomes a block sequence
	}
	seq.Content = append(seq.Content, n)
	e.jobs = append(e.jobs, j)
	return nil
}

// UpdateJob replaces the settings of a job. The name cannot change: it identifies the
// job's snapshots in the store (-job), hence what retention applies to.
func (e *Editor) UpdateJob(j Job) error {
	i := e.index(j.Name)
	if i < 0 {
		return ErrJobNotFound
	}
	if err := j.Validated(); err != nil {
		return err
	}
	seq, err := e.jobsNode()
	if err != nil {
		return err
	}
	if seq.Content[i].Kind != yaml.MappingNode {
		return ErrNotEditable
	}
	if err := writeJob(seq.Content[i], e.jobs[i], j); err != nil {
		return err
	}
	e.jobs[i] = j
	return nil
}

// DeleteJob removes a job from the configuration; its snapshots are left untouched.
func (e *Editor) DeleteJob(name string) error {
	i := e.index(name)
	if i < 0 {
		return ErrJobNotFound
	}
	seq, err := e.jobsNode()
	if err != nil {
		return err
	}
	seq.Content = append(seq.Content[:i], seq.Content[i+1:]...)
	if len(seq.Content) == 0 {
		seq.Style = yaml.FlowStyle
	}
	e.jobs = append(e.jobs[:i], e.jobs[i+1:]...)
	return nil
}

// Job returns a job as written in the file.
func (e *Editor) Job(name string) (Job, bool) {
	if i := e.index(name); i >= 0 {
		return e.jobs[i], true
	}
	return Job{}, false
}

// Settings returns the preferences as written in the file.
func (e *Editor) Settings() Settings { return e.settings }

// UpdateSettings replaces the preferences.
func (e *Editor) UpdateSettings(s Settings) error {
	checked := s
	if err := checked.validate(); err != nil {
		return err
	}
	old := e.settings
	type field struct {
		key      string
		old, new any
	}
	for _, section := range []struct {
		key    string
		fields []field
	}{
		{"plakar", []field{
			{"binary", old.Plakar.Binary, s.Plakar.Binary},
			{"extra_args", old.Plakar.ExtraArgs, s.Plakar.ExtraArgs},
		}},
		{"conditions", []field{
			{"disable_on_battery", old.Conditions.DisableOnBattery, s.Conditions.DisableOnBattery},
			{"disable_on_metered", old.Conditions.DisableOnMetered, s.Conditions.DisableOnMetered},
		}},
		{"notifications", []field{
			{"on_success", old.Notifications.OnSuccess, s.Notifications.OnSuccess},
			{"on_failure", old.Notifications.OnFailure, s.Notifications.OnFailure},
			{"stale_after", formatDuration(&old.Notifications.StaleAfter), formatDuration(&s.Notifications.StaleAfter)},
		}},
		{"ui", []field{
			{"idle_timeout", formatDuration(old.UI.IdleTimeout), formatDuration(s.UI.IdleTimeout)},
		}},
		{"logs", []field{
			{"keep_successful", old.Logs.KeepSuccessful, s.Logs.KeepSuccessful},
			{"keep_errors_days", old.Logs.KeepErrorsDays, s.Logs.KeepErrorsDays},
			{"max_errors_size_mb", old.Logs.MaxErrorsSizeMB, s.Logs.MaxErrorsSizeMB},
		}},
	} {
		if !slices.ContainsFunc(section.fields, func(f field) bool { return !reflect.DeepEqual(f.old, f.new) }) {
			continue
		}
		n, err := e.sectionNode(section.key)
		if err != nil {
			return err
		}
		for _, f := range section.fields {
			if err := setKey(n, f.key, f.old, f.new); err != nil {
				return err
			}
		}
	}
	e.settings = s
	return nil
}

// formatDuration writes durations as people do ("72h", not "72h0m0s"); nil gives "".
func formatDuration(d *time.Duration) string {
	if d == nil {
		return ""
	}
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// sectionNode returns a top-level mapping, creating it if it is missing or null.
func (e *Editor) sectionNode(key string) (*yaml.Node, error) {
	i := keyIndex(e.root, key)
	if i < 0 {
		i = insertIndex(e.root, key)
		e.root.Content = slices.Insert(e.root.Content, i,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			&yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
	}
	n := e.root.Content[i+1]
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		n.Kind, n.Tag, n.Value = yaml.MappingNode, "!!map", ""
	}
	if n.Kind != yaml.MappingNode {
		return nil, ErrNotEditable
	}
	if len(n.Content) == 0 {
		n.Style = 0 // "{}" becomes a block mapping
	}
	return n, nil
}

func (e *Editor) index(name string) int {
	for i := range e.jobs {
		if e.jobs[i].Name == name {
			return i
		}
	}
	return -1
}

// jobsNode returns the "jobs" sequence, creating it if it is missing or null.
func (e *Editor) jobsNode() (*yaml.Node, error) {
	i := keyIndex(e.root, "jobs")
	if i < 0 {
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "jobs"}
		e.root.Content = append(e.root.Content, key, &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"})
		return e.root.Content[len(e.root.Content)-1], nil
	}
	n := e.root.Content[i+1]
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		*n = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", HeadComment: n.HeadComment, LineComment: n.LineComment, FootComment: n.FootComment}
	}
	if n.Kind != yaml.SequenceNode || len(n.Content) != len(e.jobs) {
		return nil, ErrNotEditable
	}
	return n, nil
}

// writeJob updates the keys of n that differ between old and j.
func writeJob(n *yaml.Node, old, j Job) error {
	for _, f := range []struct {
		key      string
		old, new any
	}{
		{"name", old.Name, j.Name},
		{"label", old.Label, j.Label},
		{"enabled", old.Enabled, j.Enabled},
		{"store", old.Store, j.Store},
		{"paths", old.Paths, j.Paths},
		{"ignore", old.Ignore, j.Ignore},
		{"ignore_file", old.IgnoreFile, j.IgnoreFile},
		{"tags", old.Tags, j.Tags},
		{"schedule", old.Schedule, j.Schedule},
		{"catch_up", old.CatchUp, j.CatchUp},
		{"check", old.Check, j.Check},
	} {
		if err := setKey(n, f.key, f.old, f.new); err != nil {
			return err
		}
	}

	i := keyIndex(n, "retention")
	if j.Retention == nil || old.Retention == nil || i < 0 {
		return setKey(n, "retention", old.Retention, j.Retention)
	}
	r := n.Content[i+1]
	if r.Kind != yaml.MappingNode {
		return ErrNotEditable
	}
	if err := setKey(r, "policy", old.Retention.Policy, j.Retention.Policy); err != nil {
		return err
	}
	return setKey(r, "schedule", old.Retention.Schedule, j.Retention.Schedule)
}

// setKey sets a key of a mapping, or removes it if the new value is empty. Unchanged
// values are left as they are written.
func setKey(m *yaml.Node, key string, old, val any) error {
	if reflect.DeepEqual(old, val) {
		return nil
	}
	i := keyIndex(m, key)
	if _, isBool := val.(bool); isEmpty(val) && !(isBool && i >= 0) {
		if i >= 0 {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
		}
		return nil
	}
	n := &yaml.Node{}
	if err := n.Encode(val); err != nil {
		return err
	}
	if i < 0 {
		at := insertIndex(m, key)
		m.Content = slices.Insert(m.Content, at, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, n)
		return nil
	}
	prev := m.Content[i+1]
	if prev.Kind == yaml.AliasNode || prev.Anchor != "" {
		return ErrNotEditable
	}
	n.HeadComment, n.LineComment, n.FootComment = prev.HeadComment, prev.LineComment, prev.FootComment
	if n.Kind == prev.Kind && n.Kind == yaml.SequenceNode {
		n.Style = prev.Style
		// Reuse the items that are still there: they may carry comments.
		for k, item := range n.Content {
			for _, p := range prev.Content {
				if p.Kind == yaml.ScalarNode && p.Value == item.Value {
					n.Content[k] = p
					break
				}
			}
		}
	}
	m.Content[i+1] = n
	return nil
}

// jobKeys is the order in which the keys of a job are written.
var jobKeys = []string{"name", "label", "enabled", "store", "paths", "ignore", "ignore_file", "tags", "schedule", "catch_up", "check", "retention"}

// rootKeys is the order of the top-level keys.
var rootKeys = []string{"version", "plakar", "conditions", "notifications", "ui", "logs", "jobs"}

// insertIndex returns where to add a key: before the first key that follows it in
// jobKeys or rootKeys, or at the end.
func insertIndex(m *yaml.Node, key string) int {
	order := jobKeys
	if slices.Contains(rootKeys, key) {
		order = rootKeys
	}
	if rank := slices.Index(order, key); rank >= 0 {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if slices.Index(order, m.Content[i].Value) > rank {
				return i
			}
		}
	}
	return len(m.Content)
}

func isEmpty(v any) bool {
	rv := reflect.ValueOf(v)
	return rv.IsZero() || rv.Kind() == reflect.Slice && rv.Len() == 0
}

// keyIndex returns the position of a key in the content of a mapping, or -1.
func keyIndex(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// blankMarker stands for a blank line while the document is a node tree: yaml.v3 keeps
// comments but drops blank lines.
const blankMarker = "#plakar-desktop:blank-line"

// edit applies fn to a document and checks that the result means what was asked.
func edit(data []byte, keepBlank bool, fn func(*Editor) error) ([]byte, error) {
	cfg, err := decodeRaw(data)
	if err != nil {
		return nil, err
	}
	src := data
	if keepBlank {
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		for i, l := range lines {
			if strings.TrimSpace(l) == "" {
				lines[i] = blankMarker
			}
		}
		src = []byte(strings.Join(lines, "\n") + "\n")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, ErrNotEditable
	}
	if doc.Kind == 0 || len(doc.Content) == 0 || doc.Content[0].Tag == "!!null" {
		root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if err := setKey(root, "version", 0, CurrentVersion); err != nil {
			return nil, err
		}
		if doc.Kind == 0 {
			// A file with only comments has no node to hold them.
			root.HeadComment = strings.TrimSpace(string(src))
		} else if len(doc.Content) > 0 {
			root.HeadComment = doc.Content[0].HeadComment
		}
		doc.Kind, doc.Content = yaml.DocumentNode, []*yaml.Node{root}
		cfg.Version = CurrentVersion
	}
	if doc.Content[0].Kind != yaml.MappingNode {
		return nil, ErrNotEditable
	}

	e := &Editor{root: doc.Content[0], settings: cfg.Settings, jobs: cfg.Jobs}
	if err := fn(e); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, ErrNotEditable
	}
	if err := enc.Close(); err != nil {
		return nil, ErrNotEditable
	}
	out := buf.Bytes()
	if keepBlank {
		out = restoreBlankLines(out)
		if bytes.Contains(out, []byte(blankMarker)) {
			return nil, ErrNotEditable
		}
	}

	// Anchors, merge keys and the like can make a node change something else than the
	// edited job, or not have the intended effect: compare the meaning of the result.
	got, err := decodeRaw(out)
	if err != nil {
		return nil, ErrNotEditable
	}
	cfg.Settings, cfg.Jobs = e.settings, e.jobs
	if !sameConfig(got, cfg) {
		return nil, ErrNotEditable
	}
	return out, nil
}

// restoreBlankLines turns markers back into blank lines; the encoder adds its own blank
// lines around comments, which are dropped.
func restoreBlankLines(b []byte) []byte {
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		switch strings.TrimSpace(l) {
		case "":
		case blankMarker:
			out = append(out, "")
		default:
			out = append(out, l)
		}
	}
	return []byte(strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n")
}

func sameConfig(a, b *Config) bool {
	x, errX := yaml.Marshal(a)
	y, errY := yaml.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// decodeRaw decodes a single document, rejecting unknown fields, without validation.
func decodeRaw(data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); errors.Is(err, io.EOF) {
		return &cfg, nil
	} else if err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, ErrNotEditable // several documents
	}
	return &cfg, nil
}

// Revision identifies a content of the configuration file.
func Revision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// writeFileAtomic replaces a file, keeping its permissions and following symbolic links
// (configuration files are often links into a dotfiles repository).
func writeFileAtomic(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		mode = fi.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s is a broken symbolic link", strconv.Quote(path))
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*.yml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
