package costlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteAndPrune(t *testing.T) {
	dir := t.TempDir()
	for _, m := range []string{"2025-11", "2025-12", "2026-01", "notes"} {
		if err := os.WriteFile(filepath.Join(dir, m+".jsonl"), []byte("{}\n"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	l := &Log{Dir: dir, Months: 12, Now: func() time.Time { return time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC) }}
	if err := l.Write(Entry{App: "books", Question: "q", Cost: 0.02, OK: true}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"2025-11.jsonl": false, "2025-12.jsonl": false, "2026-01.jsonl": true,
		"notes.jsonl": true, "2026-12.jsonl": true} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s: exists %v", name, err == nil)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "2026-12.jsonl"))
	var e Entry
	if err := json.Unmarshal(b, &e); err != nil || e.App != "books" || e.Time.IsZero() {
		t.Errorf("entry %s %v", b, err)
	}
}

func TestNoDirLogsNothing(t *testing.T) {
	var l *Log
	if err := l.Write(Entry{}); err != nil {
		t.Fatal(err)
	}
	if err := (&Log{}).Write(Entry{}); err != nil {
		t.Fatal(err)
	}
}
