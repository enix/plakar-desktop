package plakarcli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParser(t *testing.T) {
	var p Parser
	for _, line := range []string{
		"Welcome to plakar !",
		"ff66d448: OK ✓ /tmp/data",
		"ff66d448: KO ✘ /tmp/data/secret: open /tmp/data/secret: permission denied",
		"ff66d448: KO ✗ /tmp/data/other: boom",
		"plakar: something went wrong",
		"ff66d448: backup completed with 2 errors in 114.887645ms (in: 0 B, out: 1.8 MiB)",
	} {
		p.Line(line)
	}
	if p.PathErrors != 2 {
		t.Errorf("PathErrors = %d", p.PathErrors)
	}
	if p.LastError != "something went wrong" {
		t.Errorf("LastError = %q", p.LastError)
	}
	s := p.Summary
	if s == nil || s.SnapshotID != "ff66d448" || s.Command != "backup" || s.Errors != 2 || s.In != "0 B" || s.Out != "1.8 MiB" || s.Duration != "114.887645ms" {
		t.Errorf("Summary = %+v", s)
	}

	var q Parser
	q.Line("9cd2e238: check completed without errors in 6.686299ms (in: 4.0 KiB, out: 0 B)")
	if q.Summary == nil || q.Summary.Command != "check" || q.Summary.Errors != 0 {
		t.Errorf("Summary = %+v", q.Summary)
	}
}

func TestParseLs(t *testing.T) {
	out := "Welcome\n2026-12-22T13:08:53Z   441d2381      12 B        0s /tmp/data dir\n" +
		"2026-12-22T13:04:53Z 441d2381646c86dba4b8903517683ffd19a3c5f3e5f218a31c281d058f6f4b8f   2.6 MiB     1m2s /home\n"
	snaps := ParseLs(out)
	if len(snaps) != 2 {
		t.Fatalf("got %d snapshots", len(snaps))
	}
	if snaps[0].ID != "441d2381" || snaps[0].Size != "12 B" || snaps[0].Path != "/tmp/data dir" {
		t.Errorf("snap0 = %+v", snaps[0])
	}
	if snaps[1].Size != "2.6 MiB" || snaps[1].Path != "/home" || len(snaps[1].ID) != 64 {
		t.Errorf("snap1 = %+v", snaps[1])
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		v, min string
		want   bool
	}{
		{"v1.1.8", "v1.1.8", true},
		{"v1.1.9-rc.1", "v1.1.8", true},
		{"v1.2.0-devel", "v1.1.8", true},
		{"v1.1.7", "v1.1.8", false},
		{"v1.0.12", "v1.1.8", false},
		{"v2.0.0", "v1.1.8", true},
	}
	for _, c := range cases {
		if got := VersionAtLeast(c.v, c.min); got != c.want {
			t.Errorf("VersionAtLeast(%s, %s) = %v", c.v, c.min, got)
		}
	}
}

func TestStoreNames(t *testing.T) {
	dir := t.TempDir()
	names, err := StoreNames(dir)
	if err != nil || names != nil {
		t.Fatalf("missing file: %v %v", names, err)
	}
	doc := "version: v1.0.0\ndefault: b\nstores:\n  b:\n    location: fs:///x\n    passphrase: secret\n  a:\n    location: s3://h/b\n"
	if err := os.WriteFile(filepath.Join(dir, "stores.yml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	names, err = StoreNames(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "@a,@b" {
		t.Errorf("names = %v", names)
	}
	if def, err := DefaultStore(dir); err != nil || def != "@b" {
		t.Errorf("DefaultStore = %q, %v", def, err)
	}
}

func TestHasImplicitStore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PLAKAR_REPOSITORY", "")
	if HasImplicitStore(dir) {
		t.Error("no default store expected")
	}
	t.Setenv("PLAKAR_REPOSITORY", "fs:///x")
	if !HasImplicitStore(dir) {
		t.Error("PLAKAR_REPOSITORY ignored")
	}
	t.Setenv("PLAKAR_REPOSITORY", "")
	_ = os.WriteFile(filepath.Join(dir, "stores.yml"), []byte("default: a\nstores:\n  a: {location: fs:///x}\n"), 0o600)
	if !HasImplicitStore(dir) {
		t.Error("default store ignored")
	}
}

func TestExitMessage(t *testing.T) {
	r := Result{ExitCode: 77, LastError: "failed to unlock repository"}
	if r.Message() != "Missing or wrong passphrase: failed to unlock repository" {
		t.Errorf("Message = %q", r.Message())
	}
	r = Result{ExitCode: 0, PathErrors: 3}
	if r.Message() != "Completed with 3 error(s)" {
		t.Errorf("Message = %q", r.Message())
	}
}

// fakePlakar writes a shell script standing in for plakar.
func fakePlakar(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "plakar")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunExitCodeAndOutput(t *testing.T) {
	bin := fakePlakar(t, `echo "abcd1234: OK ✓ /x"; echo "plakar: failed to unlock repository" >&2; exit 77`)
	c := &Client{Binary: bin}
	var out strings.Builder
	res, err := c.Run(context.Background(), c.Args("@s", "ls"), &out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 77 || res.LastError != "failed to unlock repository" {
		t.Errorf("res = %+v", res)
	}
	if !strings.Contains(out.String(), "OK ✓ /x") {
		t.Errorf("output not captured: %q", out.String())
	}
}

func TestRunNoTTY(t *testing.T) {
	// stdin must not be readable and there must be no controlling terminal.
	bin := fakePlakar(t, `if read x; then exit 3; fi; if (exec </dev/tty) 2>/dev/null; then exit 4; fi; exit 0`)
	c := &Client{Binary: bin}
	res, err := c.Run(context.Background(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		t.Errorf("exit code = %d (3: stdin readable, 4: tty available)", res.ExitCode)
	}
}

func TestRunCancel(t *testing.T) {
	bin := fakePlakar(t, `trap 'echo interrupted; exit 130' INT; sleep 30 & wait`)
	c := &Client{Binary: bin, CancelGrace: 2 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	start := time.Now()
	res, err := c.Run(ctx, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("cancellation took too long")
	}
	if res.OK() || res.LastError != "cancelled" {
		t.Errorf("res = %+v", res)
	}
}

func TestRunMissingBinary(t *testing.T) {
	c := &Client{Binary: "/nonexistent/plakar"}
	res, err := c.Run(context.Background(), nil, nil, nil)
	if err == nil || res.ExitCode != -1 {
		t.Errorf("res = %+v err = %v", res, err)
	}
}

// TestIntegration runs the real plakar binary against a throwaway local store.
func TestIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	bin, err := exec.LookPath("plakar")
	if err != nil {
		t.Skip("plakar not installed")
	}
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	data := filepath.Join(dir, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLAKAR_PASSPHRASE", "integration-test")
	c := &Client{Binary: bin, ExtraArgs: []string{"-cachedir", filepath.Join(dir, "cache")}}
	ctx := context.Background()

	v, err := c.Version(ctx)
	if err != nil || !VersionAtLeast(v, MinVersion) {
		t.Fatalf("version %q err %v", v, err)
	}
	if res, _ := c.Run(ctx, c.Args(store, "create"), nil, nil); !res.OK() {
		t.Fatalf("create: %+v", res)
	}
	res, err := c.Run(ctx, c.Args(store, "backup", "-no-progress", "-job", "it", data), nil, nil)
	if err != nil || !res.OK() || res.Summary == nil || res.Summary.SnapshotID == "" {
		t.Fatalf("backup: %+v %v", res, err)
	}
	snap, err := c.LatestSnapshot(ctx, store, "it")
	if err != nil || snap == nil || snap.ID != res.Summary.SnapshotID[:len(snap.ID)] {
		t.Fatalf("latest: %+v %v (backup %s)", snap, err, res.Summary.SnapshotID)
	}
	if snap, _ := c.LatestSnapshot(ctx, store, "other"); snap != nil {
		t.Errorf("job filter ignored: %+v", snap)
	}

	t.Setenv("PLAKAR_PASSPHRASE", "")
	os.Unsetenv("PLAKAR_PASSPHRASE")
	res, _ = c.Run(ctx, c.Args(store, "ls"), nil, nil)
	if res.ExitCode != ExitNoPermission {
		t.Errorf("no passphrase: exit %d, want 77", res.ExitCode)
	}
	res, _ = c.Run(ctx, c.Args(filepath.Join(dir, "nope"), "ls"), nil, nil)
	if res.ExitCode != ExitNoInput {
		t.Errorf("missing store: exit %d, want 66", res.ExitCode)
	}
}

// TestPdeathsigHelper is the "parent" of TestPdeathsig: it starts a plakar child and
// exits abruptly once the child is running.
func TestPdeathsigHelper(t *testing.T) {
	bin, pidfile := os.Getenv("PDEATH_BIN"), os.Getenv("PDEATH_PIDFILE")
	if bin == "" {
		t.Skip("helper process only")
	}
	c := &Client{Binary: bin}
	go func() { _, _ = c.Run(context.Background(), nil, nil, nil) }()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(pidfile); err == nil {
			os.Exit(0) // no cleanup: simulates a crash
		}
		time.Sleep(20 * time.Millisecond)
	}
	os.Exit(2)
}

func TestPdeathsig(t *testing.T) {
	dir := t.TempDir()
	pidfile := filepath.Join(dir, "pid")
	bin := fakePlakar(t, `echo $$ > `+pidfile+`.tmp; mv `+pidfile+`.tmp `+pidfile+`; exec sleep 30`)
	helper := exec.Command(os.Args[0], "-test.run=^TestPdeathsigHelper$")
	helper.Env = append(os.Environ(), "PDEATH_BIN="+bin, "PDEATH_PIDFILE="+pidfile)
	if out, err := helper.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	data, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 150; i++ {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child %d survived its parent", pid)
}

func TestBackupSummaryKeptWithCheck(t *testing.T) {
	p := &Parser{}
	p.Line("9cd2e238: backup completed without errors in 74ms (in: 0 B, out: 2.6 MiB)")
	p.Line("9cd2e238: check completed with 1 error in 6ms (in: 4.0 KiB, out: 0 B)")
	if s := p.Summary; s == nil || s.Command != "backup" || s.Out != "2.6 MiB" || s.Errors != 1 {
		t.Errorf("Summary = %+v", s)
	}
}

func TestRunSucceedsWithProcessLeftBehind(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "plakar")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 3 &\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Client{Binary: bin, CancelGrace: 200 * time.Millisecond}
	if res, err := c.Run(t.Context(), nil, nil, nil); err != nil || !res.OK() {
		t.Errorf("res = %+v, %v", res, err)
	}
}

func TestCancelInterruptsChildren(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "plakar")
	// The child keeps the output open: Run only returns quickly if it is interrupted too.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho ready\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Client{Binary: bin, CancelGrace: 8 * time.Second}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	begin := time.Now()
	res, _ := c.Run(ctx, nil, nil, func(string) { time.AfterFunc(200*time.Millisecond, cancel) })
	if d := time.Since(begin); d > 4*time.Second || res.OK() {
		t.Errorf("returned after %v: %+v", d, res)
	}
}
