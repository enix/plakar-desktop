package webui

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMissingFolders(t *testing.T) {
	_, f, b := start(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := newPathChecker()
	got := c.missing([]string{"~", "~/gone", "relative", "~/file", "~/file/x"})
	if !slices.Equal(got, []string{"~/gone", "~/file/x"}) {
		t.Errorf("missing = %q", got)
	}

	writeAndLoad(t, f, strings.Replace(jobs, "[/x]", "[~/gone]", 1))
	for _, p := range []string{"/", "/jobs/edit?job=home"} {
		if _, body := b.get(p); !strings.Contains(body, "Not found: ~/gone") {
			t.Errorf("%s: no warning", p)
		}
	}
	// It does not prevent saving.
	_, page := b.get("/jobs/edit?job=home")
	if code, body := b.form("/jobs/edit", b.base, submitted(page)); code != 200 || !strings.Contains(body, "Job saved") {
		t.Errorf("save: %d", code)
	}
	csrf := b.fields().Get("csrf")
	for paths, want := range map[string]bool{"~\n~/nope": true, "~": false, "": false} {
		if code, body := b.form("/folders/check", b.base, url.Values{"csrf": {csrf}, "paths": {paths}}); code != 200 || (body != "") != want {
			t.Errorf("check %q: %d %q", paths, code, body)
		}
	}
}

func TestSlowFileSystem(t *testing.T) {
	c := newPathChecker()
	release := make(chan struct{})
	calls := make(chan string, 10)
	c.stat = func(p string) (os.FileInfo, error) {
		calls <- p
		if p == "/slow" {
			<-release
		}
		return nil, os.ErrNotExist
	}
	begin := time.Now()
	for range 3 {
		if got := c.missing([]string{"/gone", "/slow"}); !slices.Equal(got, []string{"/gone"}) {
			t.Errorf("missing = %q", got)
		}
	}
	if d := time.Since(begin); d > 2*pathWait {
		t.Errorf("waited %v", d)
	}
	close(release)
	slow := 0
	for len(calls) > 0 {
		if <-calls == "/slow" {
			slow++
		}
	}
	if slow != 1 {
		t.Errorf("%d checks of a path that does not answer", slow)
	}
}
