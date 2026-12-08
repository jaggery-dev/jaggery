package mcpservers

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Retention is how long calls stay in the log.
const Retention = 30 * 24 * time.Hour

const (
	logDir    = "agent-log"
	dayLayout = "2006-01-02"
)

// Call is one call an agent made to a server's tool, for jag agent log. Not
// its arguments or result: they can be anything, and are often personal.
type Call struct {
	At     time.Time `json:"at"`
	Agent  string    `json:"agent"`
	App    string    `json:"app,omitempty"`
	Server string    `json:"server"`
	Tool   string    `json:"tool"`
	Sent   int       `json:"sent_bytes"`
	Got    int       `json:"got_bytes"`
	MS     int64     `json:"duration_ms"`
	Failed bool      `json:"failed,omitempty"`
}

// Log appends calls to a file per day.
type Log struct {
	dir string
	mu  sync.Mutex
}

// OpenLog opens the log in the state directory.
func OpenLog(stateDir string) (*Log, error) {
	dir := filepath.Join(stateDir, logDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Log{dir: dir}, nil
}

func (l *Log) path(day time.Time) string {
	return filepath.Join(l.dir, day.Local().Format(dayLayout)+".jsonl")
}

// Append records a call in its day's file.
func (l *Log) Append(c Call) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.path(c.At), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

// Day returns the calls logged on day (local time), oldest first.
func (l *Log) Day(day time.Time) ([]Call, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path(day))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Call
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var c Call
		if json.Unmarshal(sc.Bytes(), &c) == nil {
			out = append(out, c)
		}
	}
	return out, sc.Err()
}

// Prune deletes days older than Retention.
func (l *Log) Prune(now time.Time) {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-Retention)
	for _, e := range entries {
		day, err := time.ParseInLocation(dayLayout, strings.TrimSuffix(e.Name(), ".jsonl"), time.Local)
		if err == nil && day.Before(cutoff) {
			_ = os.Remove(filepath.Join(l.dir, e.Name()))
		}
	}
}
