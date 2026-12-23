// Package plakarcli runs the plakar binary and interprets its output.
//
// plakar is always started without a controlling terminal: stdin is /dev/null and the
// process runs in its own session, so a missing passphrase makes plakar fail with exit
// code 77 instead of waiting on a prompt. Without a terminal plakar prints text (its
// -json renderer is only used on a TTY), so the exit code is authoritative and output
// parsing is informational only.
package plakarcli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

// Exit codes documented in plakar(1).
const (
	ExitOK           = 0
	ExitGeneral      = 1
	ExitUsage        = 64
	ExitData         = 65
	ExitNoInput      = 66
	ExitNoPermission = 77
	ExitConfig       = 78
)

// ExitMessage returns a user-facing message for a plakar exit code.
func ExitMessage(code int) string {
	switch code {
	case ExitOK:
		return "Succeeded"
	case ExitUsage:
		return "Invalid job configuration"
	case ExitData:
		return "Integrity check failed"
	case ExitNoInput:
		return "Store unreachable"
	case ExitNoPermission:
		return "Missing or wrong passphrase"
	case ExitConfig:
		return "Store version incompatible with this plakar"
	case -1:
		return "plakar could not be started"
	default:
		return "plakar failed"
	}
}

// Client runs plakar commands.
type Client struct {
	// Binary is a path or a name looked up in PATH.
	Binary string
	// ExtraArgs are global options inserted before "at".
	ExtraArgs []string
	// CancelGrace is how long plakar may take to exit after SIGINT before it is killed.
	CancelGrace time.Duration
}

// Args builds the full argument list for a command on a store.
func (c *Client) Args(store string, args ...string) []string {
	out := append([]string{}, c.ExtraArgs...)
	if store != "" {
		out = append(out, "at", store)
	}
	return append(out, args...)
}

// Result describes a finished plakar command.
type Result struct {
	ExitCode   int
	Summary    *Summary
	PathErrors int
	// LastError is the last "plakar: ..." error line, if any.
	LastError string
	Duration  time.Duration
}

// OK reports whether plakar exited with status 0.
func (r Result) OK() bool { return r.ExitCode == ExitOK }

// Message returns the best user-facing description of the result.
func (r Result) Message() string {
	if r.OK() {
		if r.PathErrors > 0 {
			return fmt.Sprintf("Completed with %d error(s)", r.PathErrors)
		}
		return ExitMessage(r.ExitCode)
	}
	msg := ExitMessage(r.ExitCode)
	if r.LastError != "" {
		return msg + ": " + r.LastError
	}
	return msg
}

// Run executes plakar with the given arguments (as built by Args). Every output line
// (stdout and stderr) is written to out if it is not nil, and passed to onLine if it is
// not nil. Cancelling ctx sends SIGINT, then SIGKILL after CancelGrace.
func (c *Client) Run(ctx context.Context, args []string, out io.Writer, onLine func(string)) (Result, error) {
	// Pdeathsig fires when the OS thread that started the child exits: keep this
	// goroutine on its thread until the child is gone (see ProcAttr).
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	start := time.Now()
	cmd := exec.CommandContext(ctx, c.binary(), args...)
	cmd.Stdin = nil // /dev/null
	cmd.SysProcAttr = ProcAttr()
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = c.grace()

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	var res Result
	done := make(chan struct{})
	go func() {
		defer close(done)
		p := &Parser{}
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if out != nil {
				fmt.Fprintln(out, line)
			}
			p.Line(line)
			if onLine != nil {
				onLine(line)
			}
		}
		_, _ = io.Copy(io.Discard, pr)
		res.Summary, res.PathErrors, res.LastError = p.Summary, p.PathErrors, p.LastError
	}()

	err := cmd.Start()
	if err != nil {
		pw.Close()
		<-done
		res.ExitCode = -1
		res.LastError = err.Error()
		return res, fmt.Errorf("start plakar: %w", err)
	}
	waitErr := cmd.Wait()
	pw.Close()
	<-done
	res.Duration = time.Since(start)

	var exitErr *exec.ExitError
	switch {
	case waitErr == nil:
		res.ExitCode = 0
	case errors.Is(waitErr, exec.ErrWaitDelay) && ctx.Err() == nil:
		// plakar succeeded, but a process it left behind (e.g. an agent started by
		// passphrase_cmd) still held its output.
		res.ExitCode = 0
	case errors.As(waitErr, &exitErr):
		res.ExitCode = exitErr.ExitCode()
		if res.ExitCode == -1 { // killed by a signal
			res.ExitCode = ExitGeneral
			if res.LastError == "" {
				res.LastError = exitErr.String()
			}
		}
	default:
		res.ExitCode = ExitGeneral
		if res.LastError == "" {
			res.LastError = waitErr.Error()
		}
	}
	if ctx.Err() != nil {
		res.LastError = "cancelled"
		if res.ExitCode == 0 {
			res.ExitCode = ExitGeneral
		}
	}
	return res, nil
}

// ProcAttr returns the process attributes for plakar children: a new session (no
// controlling terminal, so plakar never prompts) and SIGTERM when the parent dies, so
// that no plakar process outlives plakar-desktop, even after a crash or SIGKILL.
//
// Linux delivers the parent-death signal when the OS thread that forked the child
// exits, not the whole process: callers must start and wait for the child from the same
// goroutine, locked to its thread with runtime.LockOSThread for the child's lifetime.
func ProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGTERM}
}

// Output runs a short command and returns its combined output.
func (c *Client) Output(ctx context.Context, args []string) (string, Result, error) {
	var b strings.Builder
	res, err := c.Run(ctx, args, &b, nil)
	return b.String(), res, err
}

// BinaryPath returns the plakar binary name or path.
func (c *Client) BinaryPath() string { return c.binary() }

func (c *Client) binary() string {
	if c.Binary == "" {
		return "plakar"
	}
	return c.Binary
}

func (c *Client) grace() time.Duration {
	if c.CancelGrace == 0 {
		return 30 * time.Second
	}
	return c.CancelGrace
}

// Summary is the final "<id>: <command> completed ..." line of backup/check/restore.
type Summary struct {
	SnapshotID string
	Command    string
	Errors     int
	Duration   string
	In         string
	Out        string
}

var (
	summaryRe = regexp.MustCompile(`^([0-9a-f]{8,64}): (\w+) completed (?:without errors|with (\d+) errors?) in (\S+) \(in: ([^,]+), out: ([^)]+)\)`)
	koRe      = regexp.MustCompile(`^[0-9a-f]{8,64}: KO [✘✗]`)
)

// Parser extracts information from plakar text output, line by line. Unknown lines
// (welcome messages, progress, ...) are ignored.
type Parser struct {
	Summary    *Summary
	PathErrors int
	LastError  string
}

// Line feeds one output line to the parser.
func (p *Parser) Line(line string) {
	line = strings.TrimRight(line, "\r")
	switch {
	case koRe.MatchString(line):
		p.PathErrors++
	case strings.HasPrefix(line, "plakar: "):
		p.LastError = strings.TrimPrefix(line, "plakar: ")
	default:
		if m := summaryRe.FindStringSubmatch(line); m != nil {
			s := &Summary{SnapshotID: m[1], Command: m[2], Duration: m[4], In: strings.TrimSpace(m[5]), Out: strings.TrimSpace(m[6])}
			if m[3] != "" {
				s.Errors, _ = strconv.Atoi(m[3])
			}
			if s.Command == "check" && p.Summary != nil && p.Summary.Command == "backup" {
				// backup -check: keep the volumes of the backup.
				p.Summary.Errors += s.Errors
				return
			}
			p.Summary = s
		}
	}
}

// Snapshot is one line of `plakar ls`.
type Snapshot struct {
	Time time.Time
	ID   string
	Size string
	Path string
}

var lsRe = regexp.MustCompile(`^(\d{4}-\d\d-\d\dT\S+)\s+([0-9a-f]{8,64})\s+(\S+ \S+)\s+\S+\s+(.*)$`)

// ParseLs parses `plakar ls` output. Lines that do not look like snapshots are skipped.
func ParseLs(output string) []Snapshot {
	var snaps []Snapshot
	for _, line := range strings.Split(output, "\n") {
		m := lsRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		t, err := time.Parse(time.RFC3339, m[1])
		if err != nil {
			continue
		}
		snaps = append(snaps, Snapshot{Time: t, ID: m[2], Size: m[3], Path: m[4]})
	}
	return snaps
}

// LatestSnapshot returns the most recent snapshot of a job on a store, or nil.
func (c *Client) LatestSnapshot(ctx context.Context, store, job string) (*Snapshot, error) {
	args := c.Args(store, "ls", "-latest")
	if job != "" {
		args = append(args, "-job", job)
	}
	out, res, err := c.Output(ctx, args)
	if err != nil {
		return nil, err
	}
	if !res.OK() {
		return nil, fmt.Errorf("plakar ls: %s", res.Message())
	}
	snaps := ParseLs(out)
	if len(snaps) == 0 {
		return nil, nil
	}
	return &snaps[0], nil
}

// Version returns the plakar version string, e.g. "v1.1.8".
func (c *Client) Version(ctx context.Context) (string, error) {
	out, res, err := c.Output(ctx, []string{"version"})
	if err != nil {
		return "", err
	}
	if !res.OK() {
		return "", fmt.Errorf("plakar version: %s", res.Message())
	}
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "plakar/"); ok {
			return v, nil
		}
	}
	return "", errors.New("plakar version: unexpected output")
}

// MinVersion is the oldest supported plakar release.
const MinVersion = "v1.1.8"

// VersionAtLeast compares two "vMAJOR.MINOR.PATCH[-suffix]" versions.
func VersionAtLeast(v, min string) bool {
	a, b := parseVersion(v), parseVersion(min)
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return true
}

func parseVersion(v string) [3]int {
	var out [3]int
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	for i, part := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(part)
	}
	return out
}

// ConfigDir returns plakar's default configuration directory.
func ConfigDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "plakar"), nil
}

// storesFile is the subset of plakar's stores.yml read by the app. Store options (which
// may hold credentials) are never decoded.
type storesFile struct {
	Default string               `yaml:"default"`
	Stores  map[string]yaml.Node `yaml:"stores"`
}

func readStores(configDir string) (*storesFile, error) {
	data, err := os.ReadFile(filepath.Join(configDir, "stores.yml"))
	if errors.Is(err, os.ErrNotExist) {
		return &storesFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	var doc storesFile
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse stores.yml: %w", err)
	}
	return &doc, nil
}

// StoreNames lists the stores defined in plakar's stores.yml (read-only), with a
// leading "@".
func StoreNames(configDir string) ([]string, error) {
	doc, err := readStores(configDir)
	if err != nil {
		return nil, err
	}
	if len(doc.Stores) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(doc.Stores))
	for name := range doc.Stores {
		names = append(names, "@"+name)
	}
	slices.Sort(names)
	return names, nil
}

// PolicyNames lists the retention policies defined in plakar's policies.yml (read-only).
func PolicyNames(configDir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(configDir, "policies.yml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Policies map[string]yaml.Node `yaml:"policies"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse policies.yml: %w", err)
	}
	return slices.Sorted(maps.Keys(doc.Policies)), nil
}

// DefaultStore returns the default store of plakar's stores.yml ("@name"), or "".
func DefaultStore(configDir string) (string, error) {
	doc, err := readStores(configDir)
	if err != nil || doc.Default == "" {
		return "", err
	}
	return "@" + doc.Default, nil
}

// HasImplicitStore reports whether plakar resolves a store when "at" is omitted:
// PLAKAR_REPOSITORY is set, stores.yml has a default store, or ~/.plakar exists.
func HasImplicitStore(configDir string) bool {
	if os.Getenv("PLAKAR_REPOSITORY") != "" {
		return true
	}
	if def, _ := DefaultStore(configDir); def != "" {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(home, ".plakar"))
	return err == nil
}
