package webui

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/plakarcli"
	"github.com/enix/plakar-desktop/internal/state"
	"github.com/enix/plakar-desktop/internal/status"
	"github.com/enix/plakar-desktop/internal/tray"
)

type fakeBackend struct {
	path         string
	revision     string
	loadErr      error
	backups      []string
	opened       []string
	runs         []state.Run
	autostart    bool
	autostartErr error
	policies     []Policy
	policyErr    error
}

func (f *fakeBackend) Summary() status.Summary {
	s := status.Summary{At: time.Now()}
	if cfg, err := config.Load(f.path); err == nil {
		for _, j := range cfg.Jobs {
			s.Jobs = append(s.Jobs, status.Job{Name: j.Name, Label: j.Label, Store: j.Store, Disabled: !j.IsEnabled()})
		}
	}
	return s
}
func (f *fakeBackend) Datastores() []tray.Datastore {
	return []tray.Datastore{{Target: "@nas", Label: "@nas"}}
}
func (f *fakeBackend) Stores() ([]string, string)  { return []string{"@nas", "@s3"}, "" }
func (f *fakeBackend) Policies() ([]Policy, error) { return f.policies, f.policyErr }
func (f *fakeBackend) ChooseFolders(context.Context) ([]string, error) {
	home, _ := os.UserHomeDir()
	return []string{home + "/Music", "/srv"}, nil
}
func (f *fakeBackend) LogSettings() config.Logs { n := 7; return config.Logs{KeepSuccessful: &n} }
func (f *fakeBackend) Runs(job string) []state.Run {
	var out []state.Run
	for _, r := range f.runs {
		if job == "" || r.Job == job {
			out = append(out, r)
		}
	}
	return out
}
func (f *fakeBackend) Autostart() (bool, string, error) { return f.autostart, "", nil }
func (f *fakeBackend) SetAutostart(on bool) error {
	if f.autostartErr == nil {
		f.autostart = on
	}
	return f.autostartErr
}
func (f *fakeBackend) LaunchUI(t string)                     { f.opened = append(f.opened, t) }
func (f *fakeBackend) BackupNow(j string)                    { f.backups = append(f.backups, j) }
func (f *fakeBackend) ConfigPath() string                    { return f.path }
func (f *fakeBackend) ReadConfig() (*config.Snapshot, error) { return config.Read(f.path) }
func (f *fakeBackend) ConfigState() (string, error)          { return f.revision, f.loadErr }
func (f *fakeBackend) ReloadConfig() error {
	data, _ := os.ReadFile(f.path)
	f.revision = config.Revision(data)
	_, f.loadErr = config.Parse(data)
	return f.loadErr
}
func (f *fakeBackend) EditConfig(rev string, fn func(*config.Editor) error) error {
	if _, err := config.Edit(f.path, rev, fn); err != nil {
		return err
	}
	return f.ReloadConfig()
}

const jobs = `# mine
jobs:
  - name: home
    label: <b>Home</b>
    store: nas
    paths: [/x]
    schedule: "@daily"
`

type browser struct {
	t    *testing.T
	base string
	http *http.Client
}

func start(t *testing.T) (*Server, *fakeBackend, *browser) {
	t.Helper()
	f := &fakeBackend{path: filepath.Join(t.TempDir(), "config.yml"), policies: []Policy{{Policy: plakarcli.Policy{Name: "weekly"}}}}
	if err := os.WriteFile(f.path, []byte(jobs), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.ReloadConfig(); err != nil {
		t.Fatal(err)
	}
	s := New(f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(s.Close)
	u, err := s.URL("/")
	if err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, base: "http://" + s.addr, http: &http.Client{Jar: jar}}
	if code, body := b.get(strings.TrimPrefix(u, b.base)); code != 200 || !strings.Contains(body, "Backup jobs") {
		t.Fatalf("login: %d\n%s", code, body)
	}
	return s, f, b
}

func (b *browser) do(r *http.Request) (int, string) {
	b.t.Helper()
	resp, err := b.http.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (b *browser) get(path string) (int, string) {
	b.t.Helper()
	r, _ := http.NewRequest("GET", b.base+path, nil)
	return b.do(r)
}

func (b *browser) form(path, origin string, v url.Values) (int, string) {
	b.t.Helper()
	r, _ := http.NewRequest("POST", b.base+path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	return b.do(r)
}

var hidden = regexp.MustCompile(`name="(csrf|revision)" value="([^"]*)"`)

// fields returns the hidden fields of the job list, plus the given ones.
func (b *browser) fields(kv ...string) url.Values {
	_, body := b.get("/")
	v := url.Values{}
	for _, m := range hidden.FindAllStringSubmatch(body, -1) {
		v.Set(m[1], m[2])
	}
	for i := 0; i < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func TestAccessControl(t *testing.T) {
	s, f, b := start(t)

	stranger := &browser{t: t, base: b.base, http: &http.Client{}}
	for _, p := range []string{"/", "/static/app.js", "/login", "/login?token=x", "/jobs/delete?job=home"} {
		if code, body := stranger.get(p); code != 401 || strings.Contains(body, "home") {
			t.Errorf("GET %s without session: %d", p, code)
		}
	}

	u, _ := s.URL("/")
	path := strings.TrimPrefix(u, b.base)
	other, _ := cookiejar.New(nil)
	if code, _ := (&browser{t: t, base: b.base, http: &http.Client{Jar: other}}).get(path); code != 200 {
		t.Errorf("first use of a token: %d", code)
	}
	if code, _ := stranger.get(path); code != 401 {
		t.Errorf("second use of a token: %d", code)
	}

	u, _ = s.URL("/")
	s.now = func() time.Time { return time.Now().Add(tokenTTL + time.Minute) }
	if code, _ := stranger.get(strings.TrimPrefix(u, b.base)); code != 401 {
		t.Errorf("expired token: %d", code)
	}
	s.now = time.Now

	r, _ := http.NewRequest("GET", b.base+"/", nil)
	r.Host = "evil.example"
	if code, _ := b.do(r); code != http.StatusMisdirectedRequest {
		t.Errorf("foreign Host: %d", code)
	}

	good := b.fields("job", "home")
	noCSRF := url.Values{"job": {"home"}}
	for name, c := range map[string]struct {
		origin string
		v      url.Values
	}{
		"no origin":      {"", good},
		"foreign origin": {"http://evil.example", good},
		"no csrf token":  {b.base, noCSRF},
	} {
		if code, _ := b.form("/jobs/backup", c.origin, c.v); code != 403 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if len(f.backups) != 0 {
		t.Errorf("refused requests ran backups: %v", f.backups)
	}

	s.now = func() time.Time { return time.Now().Add(sessionIdle + time.Minute) }
	if code, _ := b.get("/"); code != 401 {
		t.Errorf("idle session: %d", code)
	}
}

func TestListEscapes(t *testing.T) {
	_, _, b := start(t)
	_, body := b.get("/")
	if strings.Contains(body, "<b>Home") || !strings.Contains(body, "&lt;b&gt;Home") {
		t.Errorf("label not escaped:\n%s", body)
	}
}

func TestActions(t *testing.T) {
	_, f, b := start(t)
	job := func() *config.Job {
		cfg, err := config.Load(f.path)
		if err != nil {
			t.Fatal(err)
		}
		j, _ := cfg.Job("home")
		return j
	}

	if code, _ := b.form("/jobs/backup", b.base, b.fields("job", "home")); code != 200 || len(f.backups) != 1 {
		t.Errorf("backup: %d %v", code, f.backups)
	}
	if code, _ := b.form("/jobs/backup", b.base, b.fields("job", "")); code != 404 || len(f.backups) != 1 {
		t.Errorf("backup without a job: %d %v", code, f.backups)
	}
	if code, _ := b.form("/datastores/open", b.base, b.fields("target", "@nas")); code != 200 || len(f.opened) != 1 {
		t.Errorf("open datastore: %d %v", code, f.opened)
	}
	if code, _ := b.form("/datastores/open", b.base, b.fields("target", "/etc")); code == 200 || len(f.opened) != 1 {
		t.Errorf("open unknown datastore: %d %v", code, f.opened)
	}

	old := b.fields("job", "home")
	if code, body := b.form("/jobs/enable", b.base, b.fields("job", "home", "enabled", "false")); code != 200 || !strings.Contains(body, "Disabled") || job().IsEnabled() {
		t.Errorf("disable: %d\n%s", code, body)
	}
	if code, _ := b.form("/jobs/delete", b.base, old); code != 409 || job() == nil {
		t.Errorf("delete with an old revision: %d", code)
	}
	if code, _ := b.form("/jobs/enable", b.base, b.fields("job", "home", "enabled", "true")); code != 200 || !job().IsEnabled() {
		t.Errorf("enable: %d", code)
	}
	if code, body := b.get("/jobs/delete?job=home"); code != 200 || !strings.Contains(body, "snapshots stay in @nas") || job() == nil {
		t.Errorf("confirmation: %d\n%s", code, body)
	}
	if code, body := b.form("/jobs/delete", b.base, b.fields("job", "home")); code != 200 || !strings.Contains(body, "No backup job yet") || job() != nil {
		t.Errorf("delete: %d\n%s", code, body)
	}
}

func TestFileChangedOnDisk(t *testing.T) {
	_, f, b := start(t)
	write := func(s string) {
		if err := os.WriteFile(f.path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(jobs + "  - {name: new, store: nas, paths: [/y], schedule: nope}\n")
	if _, body := b.get("/"); !strings.Contains(body, "not in use yet") {
		t.Errorf("change not reported:\n%s", body)
	}
	if code, body := b.form("/reload", b.base, b.fields()); code != 200 || !strings.Contains(body, "invalid schedule") {
		t.Errorf("invalid file not reported: %d\n%s", code, body)
	}
	write(jobs)
	if _, body := b.form("/reload", b.base, b.fields()); !strings.Contains(body, "Configuration reloaded") || strings.Contains(body, "not in use") {
		t.Errorf("reload:\n%s", body)
	}
}

func TestThemeSwitch(t *testing.T) {
	_, _, b := start(t)
	for _, p := range []string{"/", "/runs", "/preferences", "/jobs/new", "/jobs/edit?job=home", "/jobs/delete?job=home"} {
		_, body := b.get(p)
		script := strings.Index(body, `<script src="/static/theme.js"></script>`)
		if script < 0 || script > strings.Index(body, "<body>") || !strings.Contains(body, `id="theme"`) {
			t.Errorf("%s: no theme switch", p)
		}
	}
	if code, body := b.get("/static/theme.js"); code != 200 || !strings.Contains(body, "data") {
		t.Errorf("theme.js: %d", code)
	}
}

func TestPolicies(t *testing.T) {
	_, f, b := start(t)
	f.policies = []Policy{
		{Policy: plakarcli.Policy{Name: "std", Keeps: "last 7 days", Filters: "tags <a>"}, Jobs: []string{"Home", "Work"}},
		{Policy: plakarcli.Policy{Name: "gone"}, Missing: true, Jobs: []string{"Old"}},
	}
	_, body := b.get("/")
	for _, want := range []string{"<h2>std</h2>", "Keeps: last 7 days", "Filters: tags &lt;a&gt;", "Used by Home, Work", "<h2>gone</h2>", "does not exist in plakar"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}
	if _, body := b.get("/jobs/edit?job=home"); !strings.Contains(body, "Apply policy std") || strings.Contains(body, "Apply policy gone") {
		t.Errorf("a missing policy must not be offered:\n%s", body)
	}

	f.policies = nil
	if _, body := b.get("/"); !strings.Contains(body, "No retention policy yet") {
		t.Errorf("no policy:\n%s", body)
	}
	f.policyErr = os.ErrPermission
	if code, body := b.get("/"); code != 200 || !strings.Contains(body, "Cannot read the plakar policies") || strings.Contains(body, "No retention policy yet") {
		t.Errorf("unreadable policies: %d\n%s", code, body)
	}
}
