package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordAndReload(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	r := s.NewRun("home", "@s", KindBackup, TriggerManual)
	r.End, r.Status = t1, StatusSuccess
	if err := s.Record(r); err != nil {
		t.Fatal(err)
	}
	f := s.NewRun("home", "@s", KindBackup, TriggerSchedule)
	f.End, f.Status = t1.Add(time.Hour), StatusFailure
	if err := s.Record(f); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMark("home/backup", t1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPausedUntil(t1.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	last, ok := s2.Last("home", KindBackup)
	if !ok || last.Status != StatusFailure {
		t.Errorf("Last = %+v", last)
	}
	if !s2.LastSuccess("home").Equal(t1) {
		t.Errorf("LastSuccess = %v", s2.LastSuccess("home"))
	}
	if !s2.Mark("home/backup").Equal(t1) || !s2.PausedUntil().Equal(t1.Add(time.Hour)) {
		t.Error("persisted marks not reloaded")
	}
	if got := s2.Runs(""); len(got) != 2 || got[0].Status != StatusFailure {
		t.Errorf("Recent = %+v", got)
	}

	s2.Seed("home", t1.Add(2*time.Hour))
	if !s2.LastSuccess("home").Equal(t1.Add(2 * time.Hour)) {
		t.Error("seeded success ignored")
	}
}

func TestCorruptedHistoryLineSkipped(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, historyFile), []byte("not json\n{\"job\":\"a\",\"kind\":\"backup\",\"status\":\"success\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Last("a", KindBackup); !ok {
		t.Error("valid line not loaded")
	}
}

const day = 24 * time.Hour

var keepTest = Retention{LogsOK: 5, ErrorAge: 365 * day, ErrorsSize: 1000}

func TestCleanLogs(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	add := func(id string, st Status, age time.Duration, size int64) string {
		at := now.Add(-age)
		p := filepath.Join(s.Dir(), logsDir, id+".log")
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Truncate(p, size) // sparse
		_ = os.Chtimes(p, at, at)
		if st != "" {
			if err := s.Record(Run{ID: id, Job: "j", Kind: KindBackup, Status: st, Start: at, End: at, LogFile: p}); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	keep := map[string]bool{}
	for i := range keepTest.LogsOK + 10 {
		keep[add(fmt.Sprint("ok", i), StatusSuccess, time.Duration(i)*time.Hour, 10)] = i < keepTest.LogsOK
	}
	other := now.Add(-100 * day) // the logs of a job do not push out those of another one
	weekly := filepath.Join(s.Dir(), logsDir, "weekly.log")
	_ = os.WriteFile(weekly, nil, 0o600)
	_ = os.Chtimes(weekly, other, other)
	_ = s.Record(Run{ID: "weekly", Job: "weekly", Status: StatusSuccess, Start: other, End: other})
	keep[weekly] = true
	keep[add("running", "", 0, 10)] = true
	keep[add("failed", StatusFailure, 300*day, 10)] = true
	keep[add("warned", StatusWarning, 300*day, 10)] = true
	keep[add("too old", StatusFailure, 400*day, 10)] = false
	check := func() {
		t.Helper()
		if err := s.Clean(now, keepTest); err != nil {
			t.Fatal(err)
		}
		for p, want := range keep {
			if _, err := os.Stat(p); (err == nil) != want {
				t.Errorf("%s kept = %v, want %v", filepath.Base(p), err == nil, want)
			}
		}
	}
	check()
	// Beyond the total size, the oldest errors go first; successful runs do not count.
	keep[add("big", StatusFailure, 200*day, keepTest.ErrorsSize-100)] = true
	keep[add("big2", StatusFailure, 250*day, 200)] = false
	for p := range keep {
		if n := filepath.Base(p); n == "failed.log" || n == "warned.log" {
			keep[p] = false
		}
	}
	check()
}

func TestHistoryKeepsErrorsLonger(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var b strings.Builder
	const n = 9000 // one per hour: a bit more than a year
	for i := range n {
		r := Run{ID: fmt.Sprint(i), Job: "j", Kind: KindBackup, Status: StatusSuccess, Start: now.Add(-time.Duration(n-i) * time.Hour)}
		if i%100 == 0 {
			r.Status = StatusFailure
		}
		line, _ := json.Marshal(r)
		b.Write(append(line, '\n'))
	}
	if err := os.WriteFile(filepath.Join(dir, historyFile), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time from the compacted file
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Clean(now, keepTest); err != nil {
			t.Fatal(err)
		}
		runs := s.Runs("j")
		failed := 0
		for i, r := range runs {
			if r.Status == StatusFailure {
				failed++
			}
			if i > 0 && !r.Start.Before(runs[i-1].Start) {
				t.Fatal("history out of order")
			}
		}
		// 90 failures, of which 0, 100 and 200 are more than a year old.
		if failed != 87 || len(runs) != historyCompact+77 {
			t.Errorf("%d runs, %d failures", len(runs), failed)
		}
	}
}

func TestTrimKeepsLastSuccessOfEachJob(t *testing.T) {
	now := time.Now()
	add := func(runs []Run, job string, n int) []Run {
		for range n {
			at := now.Add(time.Duration(len(runs)) * time.Minute)
			runs = append(runs, Run{Job: job, Kind: KindBackup, Status: StatusSuccess, Start: at, End: at})
		}
		return runs
	}
	runs := add(add(nil, "monthly", 3), "frequent", historyCompact+historySlack)
	got := trim(runs, now)
	if len(got) != historyCompact+1 || got[0] != runs[2] {
		t.Errorf("%d runs kept, first %+v", len(got), got[0])
	}
}

func TestCorruptedStateSetAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateFile)
	if err := os.WriteFile(path, nil, 0o600); err != nil { // e.g. after a power failure
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetMark("home/backup", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Error(err)
	}
}
