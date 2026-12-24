// Package webui serves the job configuration UI on the loopback interface.
//
// The server is reachable by every program and user of the machine, and by any web page
// open in the browser: see checkHost, session and checkForm for how requests are filtered.
package webui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/enix/plakar-desktop/internal/config"
	"github.com/enix/plakar-desktop/internal/plakarcli"
	"github.com/enix/plakar-desktop/internal/state"
	"github.com/enix/plakar-desktop/internal/status"
	"github.com/enix/plakar-desktop/internal/tray"
)

const (
	// tokenTTL leaves time for a browser to start.
	tokenTTL = 5 * time.Minute
	// sessionIdle ends a session this long after its last request.
	sessionIdle = 12 * time.Hour
)

// Backend is implemented by the application.
type Backend interface {
	Summary() status.Summary
	Datastores() []tray.Datastore
	LaunchUI(target string)
	// Stores returns the stores a job can use ("@name") and the default one, if any.
	Stores() (names []string, def string)
	// Policies returns the plakar retention policies, and the missing ones used by jobs.
	Policies() ([]Policy, error)
	// ChooseFolders shows the native folder chooser; no path means it was cancelled.
	ChooseFolders(ctx context.Context) ([]string, error)
	BackupNow(job string)
	// Runs returns the runs of a job ("" for all), newest first. Runs in progress come
	// first and have no end.
	Runs(job string) []state.Run
	// LogSettings returns how long logs are kept.
	LogSettings() config.Logs
	// Autostart returns whether the application starts with the session, and the command
	// that is started if it is not this program with this configuration.
	Autostart() (enabled bool, other string, err error)
	SetAutostart(enabled bool) error
	// ConfigPath is the file shown to the user.
	ConfigPath() string
	// ReadConfig returns the jobs as written in the configuration file.
	ReadConfig() (*config.Snapshot, error)
	// ConfigState returns the revision in use and the error of the last load, if any.
	ConfigState() (revision string, err error)
	// EditConfig changes the file (see config.Edit) and applies it.
	EditConfig(revision string, fn func(*config.Editor) error) error
	// ReloadConfig applies the file as it is on disk.
	ReloadConfig() error
}

// Policy is a retention policy and the jobs using it.
type Policy struct {
	plakarcli.Policy
	Jobs    []string
	Missing bool // used by a job but not defined in plakar
}

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server is the web UI. It starts listening when URL is first called.
type Server struct {
	backend Backend
	log     *slog.Logger
	tmpl    *template.Template
	now     func() time.Time
	peerUID func(net.Conn) (int, error)

	mu       sync.Mutex
	srv      *http.Server
	addr     string           // host:port
	tokens   map[string]login // single-use
	sessions map[string]*session

	paths    *pathChecker
	choosing sync.Mutex // held while the folder chooser is open
}

type login struct {
	expires time.Time
	page    string // where to go
}

type session struct {
	csrf string
	used time.Time
}

// New creates a server; nothing listens until URL is called.
func New(b Backend, log *slog.Logger) *Server {
	return &Server{
		backend:  b,
		log:      log,
		tmpl:     template.Must(template.ParseFS(templateFS, "templates/*.html")),
		now:      time.Now,
		peerUID:  peerUID,
		tokens:   map[string]login{},
		sessions: map[string]*session{},
		paths:    newPathChecker(),
	}
}

// URL starts the server if needed and returns an address that opens a session
// once and leads to a page, e.g. "/".
func (s *Server) URL(page string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv == nil {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		s.addr = ln.Addr().String()
		ln = &ownerListener{Listener: ln, uid: os.Getuid(), peerUID: s.peerUID, log: s.log}
		s.srv = &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
		srv := s.srv
		go func() {
			if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("configuration UI stopped", "err", err)
			}
		}()
		s.log.Info("configuration UI listening", "addr", s.addr)
	}
	now := s.now()
	for t, l := range s.tokens {
		if now.After(l.expires) {
			delete(s.tokens, t)
		}
	}
	token := rand.Text()
	s.tokens[token] = login{now.Add(tokenTTL), page}
	return "http://" + s.addr + "/login?token=" + token, nil
}

// Close stops the server.
func (s *Server) Close() {
	s.mu.Lock()
	srv := s.srv
	s.mu.Unlock()
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if srv.Shutdown(ctx) != nil {
		_ = srv.Close()
	}
}

// Handler returns the HTTP handler, including all security checks.
func (s *Server) Handler() http.Handler {
	pages := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	pages.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	pages.HandleFunc("GET /static/logo.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write(tray.LogoSVG())
	})
	pages.HandleFunc("GET /{$}", s.listJobs)
	pages.HandleFunc("GET /jobs/new", s.newJob)
	pages.HandleFunc("POST /jobs/new", s.saveJob(true))
	pages.HandleFunc("GET /jobs/edit", s.editJob)
	pages.HandleFunc("POST /jobs/edit", s.saveJob(false))
	pages.HandleFunc("GET /schedule/preview", s.previewSchedule)
	pages.HandleFunc("POST /folders/check", s.checkFolders)
	pages.HandleFunc("POST /folders/choose", s.chooseFolders)
	pages.HandleFunc("GET /jobs/delete", s.confirmDelete)
	pages.HandleFunc("POST /jobs/delete", s.deleteJob)
	pages.HandleFunc("POST /jobs/enable", s.enableJob)
	pages.HandleFunc("POST /jobs/backup", s.backupJob)
	pages.HandleFunc("POST /datastores/open", s.openDatastore)
	pages.HandleFunc("GET /preferences", s.showPreferences)
	pages.HandleFunc("POST /preferences", s.savePreferences)
	pages.HandleFunc("GET /runs", s.listRuns)
	pages.HandleFunc("GET /runs/log", s.showLog)
	pages.HandleFunc("GET /runs/raw", s.rawLog)
	pages.HandleFunc("POST /reload", s.reload)

	root := http.NewServeMux()
	root.HandleFunc("GET /login", s.login)
	root.Handle("/", s.authenticated(pages))
	return s.checkHost(root)
}

// ---- security ----

// checkHost refuses requests made through another name (DNS rebinding) and sets the
// security headers.
func (s *Server) checkHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		// Not "no-referrer", which makes browsers send "Origin: null" with forms.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if r.Host != s.address() {
			http.Error(w, "unexpected Host header", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) address() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// cookieName includes the port: cookies are shared by all the ports of a host.
func (s *Server) cookieName() string {
	_, port, _ := net.SplitHostPort(s.address())
	return "plakar-desktop-" + port
}

// login exchanges a single-use token for a session cookie.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet { // the pattern also matches HEAD
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	name, token := s.cookieName(), r.URL.Query().Get("token")
	s.mu.Lock()
	now := s.now()
	page := "/"
	l, ok := s.tokens[token]
	delete(s.tokens, token)
	id := ""
	if ok && !now.After(l.expires) {
		page = l.page
		for k, v := range s.sessions {
			if now.Sub(v.used) > sessionIdle {
				delete(s.sessions, k)
			}
		}
		id = rand.Text()
		s.sessions[id] = &session{csrf: rand.Text(), used: now}
	}
	s.mu.Unlock()
	if id != "" {
		http.SetCookie(w, &http.Cookie{Name: name, Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	} else if s.session(r) == nil { // e.g. the login page reloaded from the history
		s.signedOut(w)
		return
	}
	http.Redirect(w, r, page, http.StatusSeeOther)
}

func (s *Server) session(r *http.Request) *session {
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	se, ok := s.sessions[c.Value]
	if !ok || s.now().Sub(se.used) > sessionIdle {
		return nil
	}
	se.used = s.now()
	return se
}

type csrfKey struct{}

// authenticated requires a session and, for requests that change something, a form sent
// by our own pages.
func (s *Server) authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		se := s.session(r)
		if se == nil {
			s.signedOut(w)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "invalid form", http.StatusBadRequest)
				return
			}
			if r.Header.Get("Origin") != "http://"+s.address() ||
				subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(se.csrf)) != 1 {
				http.Error(w, "request refused: it does not come from this application", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), csrfKey{}, se.csrf)))
	})
}

func (s *Server) signedOut(w http.ResponseWriter) {
	s.render(w, http.StatusUnauthorized, "signedout.html", nil)
}

// ---- pages ----

type jobRow struct {
	config.Job
	Status  *status.Job // nil if the job is not loaded
	State   string      // CSS class
	Text    string
	Last    string
	Next    string
	Message string
	Missing string // warning about folders
}

type listPage struct {
	CSRF       string
	Revision   string
	ConfigPath string
	Notice     string
	Error      string
	LoadError  string // the file on disk is invalid
	Changed    bool   // the file on disk is not the one in use
	Paused     bool
	Hold       string
	Jobs       []jobRow
	Datastores []tray.Datastore
	Policies   []Policy
	PolicyErr  string
}

// notices are selected by the "ok" query parameter after a redirect.
var notices = map[string]string{
	"backup":      "Backup requested.",
	"created":     "Job created. Its first backup runs at the next scheduled time, or with “Back up now”.",
	"saved":       "Job saved.",
	"preferences": "Preferences saved.",
	"enabled":     "Job enabled.",
	"disabled":    "Job disabled: it is no longer scheduled.",
	"deleted":     "Job deleted. Its snapshots are still in the datastore.",
	"reloaded":    "Configuration reloaded.",
	"opening":     "Opening Plakar UI in a new tab, this can take a moment…",
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	s.renderList(w, r, http.StatusOK, nil)
}

func (s *Server) renderList(w http.ResponseWriter, r *http.Request, code int, failure error) {
	p := listPage{
		CSRF:       csrfOf(r),
		ConfigPath: s.backend.ConfigPath(),
		Notice:     notices[r.URL.Query().Get("ok")],
		Datastores: s.backend.Datastores(),
	}
	if failure != nil {
		p.Error, p.Notice = failure.Error(), ""
	}
	policies, err := s.backend.Policies()
	if err != nil {
		p.PolicyErr = err.Error()
	}
	p.Policies = policies
	sum := s.backend.Summary()
	p.Paused, p.Hold = sum.Paused, sum.Hold
	loaded, loadErr := s.backend.ConfigState()
	snap, err := s.backend.ReadConfig()
	switch {
	case err != nil:
		p.LoadError = err.Error()
	default:
		p.Revision = snap.Revision
		p.Changed = snap.Revision != loaded
		if !p.Changed && loadErr != nil {
			p.LoadError = loadErr.Error()
		}
		for _, j := range snap.Config.Jobs {
			row := newRow(j, sum)
			row.Missing = s.paths.missingText(j.Paths)
			p.Jobs = append(p.Jobs, row)
		}
	}
	s.render(w, code, "jobs.html", p)
}

func newRow(j config.Job, sum status.Summary) jobRow {
	j.Store = config.NormalizeStore(j.Store)
	row := jobRow{Job: j, State: "unknown", Text: "Not loaded", Last: "-", Next: "-"}
	for i := range sum.Jobs {
		if sum.Jobs[i].Name == j.Name {
			row.Status = &sum.Jobs[i]
		}
	}
	st := row.Status
	if st == nil {
		return row
	}
	row.State = st.Level.String()
	row.Text = map[status.Level]string{
		status.OK:      "OK",
		status.Warning: "Completed with errors",
		status.Stale:   "Overdue",
		status.Failure: "Failed",
	}[st.Level]
	if row.Text == "" {
		row.Text = "No backup yet"
	}
	if st.LastRun != nil && (st.Level == status.Failure || st.Level == status.Warning) {
		row.Message = st.LastRun.Message
	}
	if st.Disabled {
		row.State, row.Text = "disabled", "Disabled"
	}
	if st.Running {
		row.State, row.Text = "running", "Running…"
	}
	row.Last = status.Ago(st.LastSuccess, sum.At)
	if !st.Next.IsZero() {
		row.Next = status.When(st.Next, sum.At)
		if sum.Paused {
			row.Next = "Paused"
		}
	}
	return row
}

func (s *Server) confirmDelete(w http.ResponseWriter, r *http.Request) {
	snap, err := s.backend.ReadConfig()
	if err != nil {
		s.renderList(w, r, http.StatusInternalServerError, err)
		return
	}
	for _, j := range snap.Config.Jobs {
		if j.Name == r.URL.Query().Get("job") {
			j.Store = config.NormalizeStore(j.Store)
			s.render(w, http.StatusOK, "delete.html", struct {
				CSRF, Revision string
				Job            config.Job
			}{csrfOf(r), snap.Revision, j})
			return
		}
	}
	s.renderList(w, r, http.StatusNotFound, config.ErrJobNotFound)
}

func (s *Server) deleteJob(w http.ResponseWriter, r *http.Request) {
	name := r.PostForm.Get("job")
	s.finish(w, r, "deleted", s.backend.EditConfig(r.PostForm.Get("revision"), func(e *config.Editor) error {
		return e.DeleteJob(name)
	}))
}

func (s *Server) enableJob(w http.ResponseWriter, r *http.Request) {
	name, enabled := r.PostForm.Get("job"), r.PostForm.Get("enabled") == "true"
	done := "disabled"
	if enabled {
		done = "enabled"
	}
	s.finish(w, r, done, s.backend.EditConfig(r.PostForm.Get("revision"), func(e *config.Editor) error {
		j, ok := e.Job(name)
		if !ok {
			return config.ErrJobNotFound
		}
		j.Enabled = &enabled
		return e.UpdateJob(j)
	}))
}

func (s *Server) backupJob(w http.ResponseWriter, r *http.Request) {
	name := r.PostForm.Get("job")
	for _, j := range s.backend.Summary().Jobs {
		if j.Name == name { // never "", which means all jobs
			s.backend.BackupNow(name)
			s.finish(w, r, "backup", nil)
			return
		}
	}
	s.finish(w, r, "", config.ErrJobNotFound)
}

func (s *Server) openDatastore(w http.ResponseWriter, r *http.Request) {
	target := r.PostForm.Get("target")
	for _, d := range s.backend.Datastores() {
		if d.Target == target {
			s.backend.LaunchUI(target)
			s.finish(w, r, "opening", nil)
			return
		}
	}
	s.finish(w, r, "", errors.New("unknown datastore"))
}

func (s *Server) reload(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.ReloadConfig(); err != nil {
		s.renderList(w, r, http.StatusOK, nil) // the page shows the load error
		return
	}
	s.finish(w, r, "reloaded", nil)
}

// finish redirects to the list after a form, or shows it with the error.
func (s *Server) finish(w http.ResponseWriter, r *http.Request, done string, err error) {
	if err == nil {
		http.Redirect(w, r, "/?ok="+url.QueryEscape(done), http.StatusSeeOther)
		return
	}
	code := http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, config.ErrConflict):
		code = http.StatusConflict
	case errors.Is(err, config.ErrJobNotFound):
		code = http.StatusNotFound
	}
	s.renderList(w, r, code, err)
}

func csrfOf(r *http.Request) string {
	v, _ := r.Context().Value(csrfKey{}).(string)
	return v
}

func (s *Server) render(w http.ResponseWriter, code int, name string, data any) {
	var b bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&b, name, data); err != nil {
		s.log.Error("render page", "page", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(b.Bytes())
}

// PathList formats the folders of a job.
func (r jobRow) PathList() string { return strings.Join(r.Paths, ", ") }
