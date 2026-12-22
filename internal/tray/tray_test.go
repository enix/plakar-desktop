package tray

import "testing"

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
		for l := range levelColors {
			if b := Icon(l, running); len(b) < 8 || string(b[1:4]) != "PNG" {
				t.Errorf("icon %v/%v is not a PNG", l, running)
			}
		}
	}
}
