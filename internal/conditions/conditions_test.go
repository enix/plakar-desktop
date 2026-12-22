package conditions

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

func TestOnBattery(t *testing.T) {
	type supply map[string]string
	bat := func(status string) supply { return supply{"type": "Battery", "status": status} }
	ac := func(online string) supply { return supply{"type": "Mains", "online": online} }
	for name, c := range map[string]struct {
		supplies map[string]supply
		want     bool
	}{
		"desktop":           {nil, false},
		"unplugged":         {map[string]supply{"BAT0": bat("Discharging"), "AC": ac("0")}, true},
		"plugged":           {map[string]supply{"BAT0": bat("Charging"), "AC": ac("1")}, false},
		"full":              {map[string]supply{"BAT0": bat("Full"), "AC": ac("1")}, false},
		"weak charger":      {map[string]supply{"BAT0": bat("Discharging"), "ucsi": {"type": "USB", "online": "1"}}, false},
		"two batteries":     {map[string]supply{"BAT0": bat("Not charging"), "BAT1": bat("Discharging"), "AC": ac("0")}, true},
		"wireless mouse":    {map[string]supply{"hid": {"type": "Battery", "status": "Discharging", "scope": "Device"}}, false},
		"no charger listed": {map[string]supply{"BAT0": bat("Discharging")}, true},
	} {
		dir := t.TempDir()
		for s, files := range c.supplies {
			if err := os.Mkdir(filepath.Join(dir, s), 0o700); err != nil {
				t.Fatal(err)
			}
			for f, v := range files {
				if err := os.WriteFile(filepath.Join(dir, s, f), []byte(v+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if got := onBattery(dir); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if onBattery("/nonexistent") {
		t.Error("no information: must not be on battery")
	}
}

func TestMetered(t *testing.T) {
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "disabled:")
	if metered() {
		t.Error("no bus: must not be metered")
	}
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon not installed")
	}
	cmd := exec.Command(bin, "--session", "--nofork", "--print-address", "--address=unix:dir="+t.TempDir())
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", strings.TrimSpace(addr))
	if metered() {
		t.Error("no NetworkManager: must not be metered")
	}

	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	const name = "org.freedesktop.NetworkManager"
	props, err := prop.Export(conn, "/org/freedesktop/NetworkManager", prop.Map{name: {"Metered": {Value: uint32(0)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.RequestName(name, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	for value, want := range []bool{false, true, false, true, false} { // unknown, yes, no, guess yes, guess no
		props.SetMust(name, "Metered", uint32(value))
		if got := metered(); got != want {
			t.Errorf("Metered = %d: %v", value, got)
		}
	}
}
