package webui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
)

func TestPreferences(t *testing.T) {
	_, f, b := start(t)
	before := file(t, f)
	_, page := b.get("/preferences")
	if code, body := b.form("/preferences", b.base, submitted(page)); code != 200 || !strings.Contains(body, "Preferences saved") || file(t, f) != before {
		t.Fatalf("unchanged form: %d\n%s", code, file(t, f))
	}

	v := submitted(page)
	if v.Has("disable_on_battery") || !v.Has("disable_on_metered") {
		t.Error("wrong default conditions")
	}
	v.Set("disable_on_battery", "1")
	v.Del("disable_on_metered")
	v.Set("on_success", "1")
	v.Del("on_failure")
	v.Set("stale_after", "36")
	v.Set("stale_after.unit", "hours")
	v.Set("idle_timeout", "0")
	v.Set("keep_successful", "0")
	v.Set("extra_args", "-concurrency\r\n4\r\n")
	if code, body := b.form("/preferences", b.base, v); code != 200 {
		t.Fatalf("save: %d\n%s", code, body)
	}
	cfg, err := config.Load(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if c := cfg.Conditions; !c.DisableOnBattery || c.OnMetered() {
		t.Errorf("conditions: %+v", c)
	}
	n := cfg.Notifications
	if !n.OnSuccess || n.NotifyOnFailure() || n.StaleAfter != 36*time.Hour || cfg.UI.IdleTimeoutOrDefault() != 0 ||
		cfg.Logs.Successful() != 0 || cfg.Logs.ErrorsDays() != 365 || strings.Join(cfg.Plakar.ExtraArgs, " ") != "-concurrency 4" || len(cfg.Jobs) != 1 {
		t.Errorf("saved:\n%s", file(t, f))
	}
	if _, page = b.get("/preferences"); submitted(page).Get("stale_after") != "36" {
		t.Error("saved value not shown")
	}
}

func TestPreferencesErrors(t *testing.T) {
	_, f, b := start(t)
	before := file(t, f)
	_, page := b.get("/preferences")
	v := submitted(page)
	v.Set("stale_after", "0")
	v.Set("idle_timeout", "x")
	v.Set("keep_successful", "-1")
	v.Set("keep_errors_days", "")
	v.Set("binary", "/nonexistent/plakar")
	code, body := b.form("/preferences", b.base, v)
	if code != 422 || strings.Count(body, "field-error") != 5 || !strings.Contains(body, `value="/nonexistent/plakar"`) || file(t, f) != before {
		t.Errorf("%d\n%s", code, body)
	}

	// The input survives a conflict.
	v = submitted(page)
	v.Set("keep_successful", "9")
	writeAndLoad(t, f, before+"# by hand\n")
	code, body = b.form("/preferences", b.base, v)
	if code != 409 || submitted(body).Get("keep_successful") != "9" {
		t.Fatalf("conflict: %d", code)
	}
	if code, _ = b.form("/preferences", b.base, submitted(body)); code != 200 || !strings.Contains(file(t, f), "keep_successful: 9") || !strings.Contains(file(t, f), "# by hand") {
		t.Errorf("second save: %d\n%s", code, file(t, f))
	}
}

func TestDurationForm(t *testing.T) {
	for d, want := range map[time.Duration]durationForm{
		72 * time.Hour: {"3", "days"}, 36 * time.Hour: {"36", "hours"}, 90 * time.Minute: {"90", "minutes"}, 0: {"0", "minutes"},
	} {
		if got := newDurationForm(d); got != want {
			t.Errorf("%v: %v", d, got)
		}
	}
}

func TestAutostartPreference(t *testing.T) {
	_, f, b := start(t)
	save := func(on bool) (int, string) {
		_, page := b.get("/preferences")
		v := submitted(page)
		if v.Has("autostart") != f.autostart {
			t.Errorf("box checked = %v, autostart = %v", v.Has("autostart"), f.autostart)
		}
		v.Del("autostart")
		if on {
			v.Set("autostart", "1")
		}
		return b.form("/preferences", b.base, v)
	}
	for _, on := range []bool{true, true, false} {
		if code, _ := save(on); code != 200 || f.autostart != on {
			t.Errorf("set to %v: %d, %v", on, code, f.autostart)
		}
	}
	f.autostartErr = errors.New("read-only")
	if code, body := save(true); code != 500 || !strings.Contains(body, "read-only") || !submitted(body).Has("autostart") {
		t.Errorf("failure: %d\n%s", code, body)
	}
}
