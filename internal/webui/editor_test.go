package webui

import (
	"html"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/enix/plakar-desktop/internal/config"
)

const commented = `# mine
jobs:
  - name: home
    store: nas # no @
    paths:
      - ~/Documents # important
    ignore:
      - "*.log"
      - "!keep.log"
    schedule: "@daily" # midnight
    catch_up: true
    check: false
    retention: {policy: gone, schedule: "@weekly"}
`

var (
	inputRe  = regexp.MustCompile(`<input ([^>]*)>`)
	areaRe   = regexp.MustCompile(`(?s)<textarea [^>]*name="([^"]*)"[^>]*>(.*?)</textarea>`)
	selectRe = regexp.MustCompile(`(?s)<select [^>]*name="([^"]*)"[^>]*>(.*?)</select>`)
	optionRe = regexp.MustCompile(`<option value="([^"]*)"( selected)?>`)
	attrRe   = regexp.MustCompile(`(name|value|type)="([^"]*)"`)
)

// submitted returns what a browser would send for the form of a page.
func submitted(page string) url.Values {
	v := url.Values{}
	for _, m := range inputRe.FindAllStringSubmatch(page, -1) {
		a := map[string]string{}
		for _, x := range attrRe.FindAllStringSubmatch(m[1], -1) {
			a[x[1]] = html.UnescapeString(x[2])
		}
		if a["type"] != "checkbox" || strings.HasSuffix(m[1], " checked") {
			v.Set(a["name"], a["value"])
		}
	}
	for _, m := range areaRe.FindAllStringSubmatch(page, -1) {
		v.Set(m[1], strings.ReplaceAll(html.UnescapeString(m[2]), "\n", "\r\n"))
	}
	for _, m := range selectRe.FindAllStringSubmatch(page, -1) {
		for i, o := range optionRe.FindAllStringSubmatch(m[2], -1) {
			if i == 0 || o[2] != "" {
				v.Set(m[1], html.UnescapeString(o[1]))
			}
		}
	}
	return v
}

func writeAndLoad(t *testing.T, f *fakeBackend, doc string) {
	t.Helper()
	if err := os.WriteFile(f.path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = f.ReloadConfig()
}

func file(t *testing.T, f *fakeBackend) string {
	t.Helper()
	b, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSaveUnchangedFormKeepsFile(t *testing.T) {
	_, f, b := start(t)
	writeAndLoad(t, f, commented)
	_, page := b.get("/jobs/edit?job=home")
	if !strings.Contains(page, "gone (not found)") {
		t.Error("missing policy not flagged")
	}
	if code, body := b.form("/jobs/edit", b.base, submitted(page)); code != 200 || !strings.Contains(body, "Job saved") {
		t.Fatalf("save: %d\n%s", code, body)
	}
	if got := file(t, f); got != commented {
		t.Errorf("file changed:\n%s", got)
	}
}

func TestEditJob(t *testing.T) {
	_, f, b := start(t)
	writeAndLoad(t, f, commented)
	_, page := b.get("/jobs/edit?job=home")
	v := submitted(page)
	v.Set("label", "Home folder")
	v.Set("store", "@s3")
	v.Set("paths", "~/Documents\r\n/srv\r\n")
	v.Set("schedule.kind", "weekly")
	v.Set("schedule.weekday", "5")
	v.Set("schedule.time", "18:05")
	v.Set("policy", "")
	v.Del("catch_up")
	if code, body := b.form("/jobs/edit", b.base, v); code != 200 {
		t.Fatalf("save: %d\n%s", code, body)
	}
	want := `# mine
jobs:
  - name: home
    label: Home folder
    store: '@s3' # no @
    paths:
      - ~/Documents # important
      - /srv
    ignore:
      - "*.log"
      - "!keep.log"
    schedule: 5 18 * * 5 # midnight
    catch_up: false
    check: false
`
	if got := strings.ReplaceAll(file(t, f), `"@s3"`, `'@s3'`); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestCreateJob(t *testing.T) {
	_, f, b := start(t)
	create := func(change func(url.Values)) (int, string) {
		_, page := b.get("/jobs/new")
		v := submitted(page)
		v.Set("label", "Données perso")
		v.Set("store", "@nas")
		v.Set("paths", "~/Documents")
		change(v)
		return b.form("/jobs/new", b.base, v)
	}
	for range 2 { // the second one gets another name
		if code, body := create(func(v url.Values) { v.Set("policy", "weekly") }); code != 200 || !strings.Contains(body, "Job created") {
			t.Fatalf("create: %d\n%s", code, body)
		}
	}
	cfg, err := config.Load(f.path)
	if err != nil {
		t.Fatal(err)
	}
	j, ok := cfg.Job("donnees-perso")
	if _, second := cfg.Job("donnees-perso-2"); !ok || !second {
		t.Fatalf("jobs: %+v", cfg.Jobs)
	}
	if j.Schedule != "0 12 * * *" || j.Retention == nil || j.Retention.Schedule != "30 12 * * 0" || !j.CatchUpEnabled() || !j.IsEnabled() {
		t.Errorf("defaults: %+v", j)
	}

	before := file(t, f)
	code, body := create(func(v url.Values) {
		v.Set("name", "home")
		v.Set("paths", "relative")
		v.Set("schedule.kind", "custom")
		v.Set("schedule.expr", "every day")
	})
	if code != 422 || strings.Count(body, "field-error") != 3 {
		t.Errorf("invalid form: %d\n%s", code, body)
	}
	if !strings.Contains(body, ">relative</textarea>") || !strings.Contains(body, `value="every day"`) {
		t.Error("input lost")
	}
	if file(t, f) != before {
		t.Error("invalid job written")
	}
}

func TestDuplicateJob(t *testing.T) {
	_, f, b := start(t)
	writeAndLoad(t, f, commented)
	_, page := b.get("/jobs/new?from=home")
	if code, body := b.form("/jobs/new", b.base, submitted(page)); code != 200 {
		t.Fatalf("duplicate: %d\n%s", code, body)
	}
	cfg, _ := config.Load(f.path)
	src, _ := cfg.Job("home")
	dup, ok := cfg.Job("home-copy")
	if !ok || dup.Schedule != "@daily" && dup.Schedule != "0 0 * * *" || dup.Store != src.Store || len(dup.Ignore) != 2 || dup.Ignore[1] != "!keep.log" {
		t.Errorf("copy: %+v", dup)
	}
}

func TestConflictKeepsInput(t *testing.T) {
	_, f, b := start(t)
	_, page := b.get("/jobs/edit?job=home")
	v := submitted(page)
	v.Set("label", "Mine")
	changed := jobs + "# by hand\n"
	writeAndLoad(t, f, changed)
	code, body := b.form("/jobs/edit", b.base, v)
	if code != 409 || !strings.Contains(body, `value="Mine"`) || file(t, f) != changed {
		t.Fatalf("conflict: %d\n%s", code, body)
	}
	if code, _ := b.form("/jobs/edit", b.base, submitted(body)); code != 200 || !strings.Contains(file(t, f), "label: Mine") || !strings.Contains(file(t, f), "# by hand") {
		t.Errorf("second save: %d\n%s", code, file(t, f))
	}
}

func TestInvalidJobs(t *testing.T) {
	_, f, b := start(t)
	doc := "jobs:\n  - {name: a, store: nas, paths: [/x], schedule: nope}\n  - {name: b, store: nas, paths: [/x], schedule: '@daily'}\n"
	writeAndLoad(t, f, doc)
	if _, page := b.get("/jobs/edit?job=a"); !strings.Contains(page, "field-error") {
		t.Error("errors of the job not shown")
	}
	// Another job prevents saving: the error is not one of this form's fields.
	_, page := b.get("/jobs/edit?job=b")
	code, body := b.form("/jobs/edit", b.base, submitted(page))
	if code != 422 || !strings.Contains(body, "job #1 (a)") || strings.Contains(body, "field-error") {
		t.Errorf("%d\n%s", code, body)
	}
}

func TestLoginLeadsToPage(t *testing.T) {
	s, _, b := start(t)
	u, _ := s.URL("/jobs/new")
	if _, body := b.get(strings.TrimPrefix(u, b.base)); !strings.Contains(body, "Create job") {
		t.Errorf("unexpected page:\n%s", body)
	}
}

func TestChooseFoldersAndPreview(t *testing.T) {
	_, _, b := start(t)
	if code, body := b.form("/folders/choose", b.base, b.fields()); code != 200 || strings.TrimSpace(body) != `["~/Music","/srv"]` {
		t.Errorf("choose: %d %s", code, body)
	}
	if _, body := b.get("/schedule/preview?kind=hourly&minute=5"); strings.Count(body, ":05") != 3 {
		t.Errorf("preview: %s", body)
	}
	if _, body := b.get("/schedule/preview?kind=custom&expr=0+0+30+2+*"); !strings.Contains(body, "never runs") {
		t.Errorf("preview: %s", body)
	}
}

func TestScheduleForm(t *testing.T) {
	for expr, want := range map[string]struct{ kind, cron string }{
		"@hourly":     {"hourly", "0 * * * *"},
		"15 * * * *":  {"hourly", "15 * * * *"},
		"@daily":      {"daily", "0 0 * * *"},
		"5 9 * * *":   {"daily", "5 9 * * *"},
		"30 12 * * 0": {"weekly", "30 12 * * 0"},
		"0 * * * 1":   {"custom", "0 * * * 1"},
		"*/5 * * * *": {"custom", "*/5 * * * *"},
		"0 9 * * 1-5": {"custom", "0 9 * * 1-5"},
		"@every 2h":   {"custom", "@every 2h"},
		"0 9 1 * *":   {"custom", "0 9 1 * *"},
		"75 * * * *":  {"custom", ""},
		"":            {"custom", ""},
	} {
		f := newScheduleForm(expr)
		if got, _ := f.cron(); f.Kind != want.kind || got != want.cron {
			t.Errorf("%q: kind %s, cron %q", expr, f.Kind, got)
		}
	}
}
