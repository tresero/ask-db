// Package costlog keeps one line per question: who asked what, which model, the tokens and the cost. One file per
// month (2026-12.jsonl); months past the retention period are deleted, because questions can hold personal data.
package costlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Entry is one question.
type Entry struct {
	Time      time.Time `json:"time"`
	App       string    `json:"app"`
	User      string    `json:"user"`
	Question  string    `json:"question"`
	Model     string    `json:"model"`
	Queries   int       `json:"queries"`
	InTokens  int       `json:"in_tokens"`
	OutTokens int       `json:"out_tokens"`
	Cost      float64   `json:"cost"`
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
}

// Log writes entries to Dir, keeping Months months (the current one included). An empty Dir logs nothing.
type Log struct {
	Dir    string
	Months int
	Now    func() time.Time

	mu    sync.Mutex
	month string
}

func (l *Log) now() time.Time {
	if l.Now != nil {
		return l.Now().UTC()
	}
	return time.Now().UTC()
}

// Write appends the entry to this month's file.
func (l *Log) Write(e Entry) error {
	if l == nil || l.Dir == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if e.Time.IsZero() {
		e.Time = now
	}
	month := now.Format("2006-01")
	if month != l.month {
		l.month = month
		if err := l.prune(now); err != nil {
			return err
		}
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(l.Dir, month+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	if _, err = f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// prune deletes month files older than the retention period.
func (l *Log) prune(now time.Time) error {
	if l.Months < 1 {
		return nil
	}
	cutoff := time.Date(now.Year(), now.Month()-time.Month(l.Months-1), 1, 0, 0, 0, 0, time.UTC).Format("2006-01")
	files, err := os.ReadDir(l.Dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		month, ok := strings.CutSuffix(f.Name(), ".jsonl")
		if !ok {
			continue
		}
		if _, err := time.Parse("2006-01", month); err != nil || month >= cutoff {
			continue
		}
		if err := os.Remove(filepath.Join(l.Dir, f.Name())); err != nil {
			return err
		}
	}
	return nil
}
