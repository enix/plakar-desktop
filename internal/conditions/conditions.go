// Package conditions tells whether the computer runs on battery or uses a metered
// connection. What cannot be determined is reported as neither, so that backups run.
package conditions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	powerSupplyDir = "/sys/class/power_supply"
	cacheFor       = 5 * time.Second
	callTimeout    = 2 * time.Second
)

// State is the state of the computer.
type State struct {
	OnBattery bool
	Metered   bool
}

// Checker reads the state, at most once every few seconds. It is safe for concurrent use.
type Checker struct {
	mu   sync.Mutex
	at   time.Time
	last State
}

// Get returns the current state.
func (c *Checker) Get() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || time.Since(c.at) > cacheFor {
		c.last = State{OnBattery: onBattery(powerSupplyDir), Metered: metered()}
		c.at = time.Now()
	}
	return c.last
}

// onBattery reports whether a battery of the computer discharges while no charger is
// connected.
func onBattery(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	discharging := false
	for _, e := range entries {
		read := func(name string) string {
			b, _ := os.ReadFile(filepath.Join(dir, e.Name(), name))
			return strings.TrimSpace(string(b))
		}
		if read("scope") == "Device" { // battery of a mouse, a headset…
			continue
		}
		switch read("type") {
		case "Battery":
			discharging = discharging || read("status") == "Discharging"
		case "Mains", "USB", "Wireless":
			if online := read("online"); online != "" && online != "0" {
				return false
			}
		}
	}
	return discharging
}

// metered asks NetworkManager whether the main connection is metered, either because the
// user said so or because it looks like one (e.g. a phone sharing its connection).
func metered() bool {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return false
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	const name = "org.freedesktop.NetworkManager"
	var v dbus.Variant
	err = conn.Object(name, "/org/freedesktop/NetworkManager").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, name, "Metered").Store(&v)
	if err != nil {
		return false
	}
	const yes, guessYes = 1, 3 // NMMetered
	m, _ := v.Value().(uint32)
	return m == yes || m == guessYes
}
