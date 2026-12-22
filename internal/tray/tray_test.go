package tray

import (
	"testing"

	"github.com/enix/plakar-desktop/internal/status"
)

func TestDatastoreTitle(t *testing.T) {
	cases := map[string]Datastore{
		"@nas":                               {Target: "@nas", Label: "@nas"},
		"@s3 (default) — jobs: home, photos": {Target: "@s3", Label: "@s3", Default: true, Jobs: []string{"home", "photos"}},
		"Default store — jobs: docs":         {Label: "Default store", Jobs: []string{"docs"}},
	}
	for want, d := range cases {
		if got := d.Title(); got != want {
			t.Errorf("Title() = %q, want %q", got, want)
		}
	}
}

func TestIconsRender(t *testing.T) {
	for _, running := range []bool{false, true} {
		for _, l := range []status.Level{status.Unknown, status.OK, status.Paused, status.Warning, status.Stale, status.Failure} {
			if b := Icon(l, running); len(b) < 8 || string(b[1:4]) != "PNG" {
				t.Errorf("icon %v/%v is not a PNG", l, running)
			}
		}
	}
	img := Render(BadgeFailure, 100)
	// Center of the logo is the black disc or the white glyph: opaque.
	if a := img.NRGBAAt(50, 30).A; a < 200 {
		t.Errorf("logo not drawn (alpha %d)", a)
	}
	// Badge center is red-ish (the mark may be white, so probe the badge edge).
	if p := img.NRGBAAt(75, 53); p.R < 180 || p.G > 90 || p.A < 200 {
		t.Errorf("badge color = %+v", p)
	}
	// The ring around the badge is transparent.
	if a := img.NRGBAAt(75, 47).A; a > 60 {
		t.Errorf("cut ring not transparent (alpha %d)", a)
	}
}

func TestHeaderText(t *testing.T) {
	job := []status.Job{{Name: "a"}}
	for want, s := range map[string]status.Summary{
		"Paused — No successful backup yet":                                 {Jobs: job, Level: status.Paused, Paused: true, Hold: "on battery"},
		"On hold (on battery) — No successful backup yet":                   {Jobs: job, Level: status.Paused, Hold: "on battery"},
		"Paused — Last backup failed — No successful backup yet":            {Jobs: job, Level: status.Failure, Paused: true},
		"On hold (on battery) — Backups overdue — No successful backup yet": {Jobs: job, Level: status.Stale, Hold: "on battery"},
	} {
		if got := HeaderText(s); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
