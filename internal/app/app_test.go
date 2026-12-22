package app

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestApp(t *testing.T, storesYML, configYML string) *App {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("PLAKAR_REPOSITORY", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "disabled:")
	plakarDir := filepath.Join(root, "config", "plakar")
	if err := os.MkdirAll(plakarDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if storesYML != "" {
		if err := os.WriteFile(filepath.Join(plakarDir, "stores.yml"), []byte(storesYML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath := filepath.Join(root, "config", "plakar-desktop", "config.yml")
	_ = os.MkdirAll(filepath.Dir(cfgPath), 0o700)
	if err := os.WriteFile(cfgPath, []byte(configYML), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{ConfigPath: cfgPath, StateDir: filepath.Join(root, "state"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.notifier.Close)
	return a
}

func titles(a *App) string {
	var out []string
	for _, d := range a.Datastores() {
		out = append(out, d.Target+"="+d.Title())
	}
	return strings.Join(out, " | ")
}

func TestDatastores(t *testing.T) {
	a := newTestApp(t,
		"version: v1.0.0\ndefault: s3\nstores:\n  s3: {location: s3://x/y}\n  nas: {location: fs:///mnt}\n",
		"jobs:\n  - {name: home, store: s3, paths: [/x], schedule: '@hourly'}\n  - {name: photos, store: '@s3', paths: [/y], schedule: '@daily'}\n  - {name: old, store: gone, paths: [/z], schedule: '@daily'}\n")
	want := "@nas=@nas | @s3=@s3 (default) — jobs: home, photos | @gone=@gone — jobs: old"
	if got := titles(a); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestDatastoresImplicitDefault(t *testing.T) {
	a := newTestApp(t, "", "jobs: []\n")
	if got := titles(a); got != "" {
		t.Errorf("expected no datastore, got %s", got)
	}
	_ = os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".plakar"), 0o700)
	if got := titles(a); got != "=Default store" {
		t.Errorf("expected implicit default store, got %s", got)
	}
}
