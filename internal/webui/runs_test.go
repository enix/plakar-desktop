package webui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enix/plakar-desktop/internal/state"
)

func writeLog(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const sampleLog = "$ plakar at @nas backup /x\nab12: OK ✓ /x/<script>\nab12: KO ✘ /x/secret: permission denied\nab12: backup completed with 1 error\n# exit code 0\n"

func TestRunPages(t *testing.T) {
	_, f, b := start(t)
	at := time.Now().Add(-time.Hour)
	f.runs = []state.Run{
		{ID: "live", Job: "home", Kind: state.KindBackup, Start: at, LogFile: writeLog(t, "working\n")},
		{ID: "warn", Job: "home", Kind: state.KindBackup, Start: at, End: at.Add(83 * time.Second), Status: state.StatusWarning, Message: "1 error", LogFile: writeLog(t, sampleLog)},
		{ID: "gone", Job: "removed", Kind: state.KindRetention, Trigger: state.TriggerCatchUp, Start: at, End: at, Status: state.StatusFailure, Message: "Store unreachable", LogFile: "/nonexistent"},
	}

	_, body := b.get("/runs?job=home")
	for _, want := range []string{"Runs of &lt;b&gt;Home", "Running…", "Completed with errors", "1m23s", "/runs/log?id=warn"} {
		if !strings.Contains(body, want) {
			t.Errorf("history: %q missing in\n%s", want, body)
		}
	}
	if strings.Contains(body, "id=gone") {
		t.Error("run of another job listed")
	}
	if _, body = b.get("/runs"); !strings.Contains(body, "id=gone") || !strings.Contains(body, "Store unreachable") || !strings.Contains(body, "Catch-up") {
		t.Errorf("all runs:\n%s", body)
	}

	_, body = b.get("/runs/log?id=warn")
	if !strings.Contains(body, "OK ✓ /x/&lt;script&gt;") || !strings.Contains(body, "permission denied") || strings.Contains(body, "data-refresh") {
		t.Errorf("log:\n%s", body)
	}
	_, body = b.get("/runs/log?id=warn&hide=ok")
	if strings.Contains(body, "OK ✓") || !strings.Contains(body, "permission denied") || !strings.Contains(body, "1 lines") {
		t.Errorf("filtered log:\n%s", body)
	}
	if _, body = b.get("/runs/raw?id=warn"); body != sampleLog {
		t.Errorf("raw log: %q", body)
	}
	if _, body = b.get("/runs/log?id=live"); !strings.Contains(body, "data-refresh") || !strings.Contains(body, "working") {
		t.Errorf("run in progress:\n%s", body)
	}
	// What app.js relies on to refresh the page, then to stop when the run ends.
	if strings.Count(body, "data-live data-refresh") != 2 || !strings.Contains(body, "data-follow") || strings.Contains(body, "<dd>-</dd>") {
		t.Errorf("run in progress is not refreshed:\n%s", body)
	}
	f.runs[0].End, f.runs[0].Status = time.Now(), state.StatusSuccess
	if _, body = b.get("/runs/log?id=live"); strings.Count(body, "data-live") != 2 || strings.Contains(body, "data-refresh") || strings.Contains(body, "data-follow") {
		t.Errorf("finished run is still refreshed:\n%s", body)
	}
	if code, body := b.get("/runs/log?id=gone"); code != 200 || !strings.Contains(body, "not available") || !strings.Contains(body, "last 7 successful") {
		t.Errorf("deleted log: %d\n%s", code, body)
	}
	for _, p := range []string{"/runs/raw?id=gone", "/runs/log?id=nope", "/runs/log", "/runs/raw?id=../../etc/passwd"} {
		if code, _ := b.get(p); code != 404 {
			t.Errorf("%s: %d", p, code)
		}
	}
}

func TestRunPagination(t *testing.T) {
	_, f, b := start(t)
	for i := range 120 {
		f.runs = append(f.runs, state.Run{ID: fmt.Sprint("r", i), Job: "home", Start: time.Now(), End: time.Now(), Status: state.StatusSuccess})
	}
	for page, want := range map[string]struct {
		rows         int
		newer, older bool
	}{"": {50, false, true}, "2": {50, true, true}, "3": {20, true, false}, "99": {20, true, false}, "-1": {50, false, true}, "x": {50, false, true}} {
		_, body := b.get("/runs?job=home&page=" + page)
		if n := strings.Count(body, ">View log<"); n != want.rows || strings.Contains(body, ">Newer<") != want.newer || strings.Contains(body, ">Older<") != want.older {
			t.Errorf("page %q: %d rows", page, n)
		}
	}
}

func TestReadLogIsBounded(t *testing.T) {
	var all, bad strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&all, "ab12: OK ✓ /file/%d\n", i)
		line := fmt.Sprintf("ab12: KO ✘ /file/%d: denied\n", i)
		all.WriteString(line)
		bad.WriteString(line)
	}
	path := writeLog(t, all.String())
	const limit = 1000
	for hide, full := range map[bool]string{false: all.String(), true: bad.String()} {
		got, err := readLog(path, hide, limit)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Cut || len(got.Text) > limit || len(got.Text) < limit-100 || !strings.HasSuffix(full, "\n"+got.Text) {
			t.Errorf("hide=%v: cut=%v, %d bytes:\n%s", hide, got.Cut, len(got.Text), got.Text)
		}
		if whole, _ := readLog(path, hide, len(full)); whole.Cut || whole.Text != full {
			t.Errorf("hide=%v: log cut although it fits", hide)
		}
	}
}
