package autostart

import (
	"os"
	"strings"
	"testing"
)

func TestAutostart(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	check := func(want bool) string {
		t.Helper()
		on, command, err := Status()
		if err != nil || on != want {
			t.Fatalf("enabled = %v, %v, want %v", on, err, want)
		}
		return command
	}
	check(false)
	if err := Disable(); err != nil {
		t.Errorf("disable without an entry: %v", err)
	}
	path, err := Enable("/etc/my config.yml")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := Command("/etc/my config.yml")
	if got := check(true); got != want || !strings.HasSuffix(got, ` -config "/etc/my config.yml" run`) {
		t.Errorf("command = %q, want %q", got, want)
	}
	data, _ := os.ReadFile(path)
	for _, off := range []string{"Hidden=true\n", "X-GNOME-Autostart-enabled=false\n"} {
		if err := os.WriteFile(path, append(data[:len(data):len(data)], off...), 0o644); err != nil {
			t.Fatal(err)
		}
		check(false)
	}
	if err := Disable(); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestLineBreakRefused(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, err := Enable("/x\nHidden=true"); err == nil {
		t.Error("a path with a line break was written")
	}
}
