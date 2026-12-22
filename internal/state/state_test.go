package state

import (
	"os"
	"path/filepath"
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
	if got := s2.Recent(5); len(got) != 2 || got[0].Status != StatusFailure {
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

func TestRotateLogs(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(s.Dir(), logsDir)
	now := time.Now()
	for i := 0; i < 5; i++ {
		p := filepath.Join(logs, string(rune('a'+i))+".log")
		_ = os.WriteFile(p, nil, 0o600)
		_ = os.Chtimes(p, now.Add(-time.Duration(i)*time.Hour), now.Add(-time.Duration(i)*time.Hour))
	}
	old := filepath.Join(logs, "old.log")
	_ = os.WriteFile(old, nil, 0o600)
	_ = os.Chtimes(old, now.Add(-40*24*time.Hour), now.Add(-40*24*time.Hour))

	if err := s.RotateLogs(3, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(logs)
	if len(entries) != 3 {
		t.Errorf("kept %d logs, want 3", len(entries))
	}
}
