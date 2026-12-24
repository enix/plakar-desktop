// Package autostart manages the entry that starts plakar-desktop at session login
// (XDG autostart).
package autostart

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/enix/plakar-desktop/internal/config"
)

const fileName = "plakar-desktop.desktop"

// Path returns the location of the entry.
func Path() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "autostart", fileName), nil
}

// Command returns the command line (Exec key) that starts this program with a
// configuration file.
func Command(configPath string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", err
	}
	if strings.ContainsFunc(exe+configPath, unicode.IsControl) { // e.g. a line break would add keys
		return "", errors.New("the path of the program or of its configuration contains a control character")
	}
	line := quoteExec(exe)
	if def, _ := config.DefaultPath(); configPath != def {
		line += " -config " + quoteExec(configPath)
	}
	return line + " run", nil
}

// Status returns whether the entry is active, and the command it starts.
func Status() (enabled bool, command string, err error) {
	path, err := Path()
	if err != nil {
		return false, "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	enabled = true
	inEntry := false
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inEntry = line == "[Desktop Entry]"
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || !inEntry {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "Exec":
			command = value
		case "Hidden": // how desktops disable an entry
			enabled = enabled && value != "true"
		case "X-GNOME-Autostart-enabled":
			enabled = enabled && value != "false"
		}
	}
	return enabled && command != "", command, nil
}

// Enable writes the entry and returns its path.
func Enable(configPath string) (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	command, err := Command(configPath)
	if err != nil {
		return "", err
	}
	content := strings.Join([]string{
		"[Desktop Entry]",
		"Type=Application",
		"Name=plakar-desktop",
		"Comment=Scheduled plakar backups with tray status",
		"Exec=" + command,
		"Icon=drive-harddisk",
		"Terminal=false",
		"X-GNOME-Autostart-enabled=true",
		"X-GNOME-Autostart-Delay=10",
		"",
	}, "\n")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, []byte(content), 0o644)
}

// Disable removes the entry.
func Disable() error {
	path, err := Path()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// quoteExec quotes an argument for a desktop entry Exec key.
func quoteExec(s string) string {
	s = strings.ReplaceAll(s, "%", "%%") // field codes
	if !strings.ContainsAny(s, " \t\"'\\$`") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`)
	return `"` + r.Replace(s) + `"`
}
