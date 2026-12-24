package plakarcli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestPolicies(t *testing.T) {
	dir := t.TempDir()
	if p, err := Policies(dir); err != nil || len(p) != 0 {
		t.Errorf("no file: %v %v", p, err)
	}
	doc := `version: v1.0.0
policies:
    std:
        periods: {week: {keep: 4, cap: 1}, day: {keep: 7, cap: 1}, monday: {keep: 2}, year: {cap: 3}, month: {keep: 1}}
    filtered:
        filters: {tags: [a, b], since: 2026-09-24T08:55:27.095377357Z, latest: true}
    empty: {}
    odd: [1]
`
	if err := os.WriteFile(filepath.Join(dir, "policies.yml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []Policy{
		{Name: "empty"},
		{Name: "filtered", Filters: "latest, since 2026-09-24, tags a b"},
		{Name: "odd", Unknown: true},
		{Name: "std", Keeps: "last 7 days (at most 1 per day), last 4 weeks (at most 1 per week), last month, at most 3 per year, last 2 Mondays"},
	}
	if got, err := Policies(dir); err != nil || !slices.Equal(got, want) {
		t.Errorf("got  %+v (%v)\nwant %+v", got, err, want)
	}
}

// TestIntegrationPolicies reads a policy written by the real plakar.
func TestIntegrationPolicies(t *testing.T) {
	bin, err := exec.LookPath("plakar")
	if testing.Short() || err != nil {
		t.Skip("short mode or plakar not installed")
	}
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if out, err := exec.Command(bin, "policy", "add", "std", "days=7", "per-day=1", "name=x").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := []Policy{{Name: "std", Keeps: "last 7 days (at most 1 per day)", Filters: "name x"}}
	if got, err := Policies(filepath.Join(dir, "plakar")); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v (%v)", got, err)
	}
}
