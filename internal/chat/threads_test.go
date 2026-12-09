package chat

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestThreadFiles(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 22, 15, 30, 0, 0, time.UTC)
	a := Conversation{ID: NewThreadID(at), Title: "Plan the weekend", Created: at, Updated: at,
		Model: "qwen3:4b", Turns: turns(2, 10), Summary: "s", Summarised: 1, Ratios: map[string]float64{"qwen3:4b": 2.8}}
	b := Conversation{ID: NewThreadID(at), Title: "Bins", Created: at, Updated: at.Add(time.Hour), Turns: turns(1, 3)}
	if a.ID == b.ID {
		t.Fatalf("two ids made in the same second are the same: %s", a.ID)
	}
	for _, c := range []Conversation{a, b} {
		if err := SaveThread(dir, c); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LoadThread(dir, a.ID)
	if err != nil || got.ID != a.ID || got.Model != "qwen3:4b" || len(got.Turns) != 2 || got.Summarised != 1 || got.Title != "Plan the weekend" {
		t.Fatalf("got %+v %v", got, err)
	}
	if got.Ratios != nil {
		t.Errorf("a thread kept ratios: %v", got.Ratios)
	}
	list, err := LoadThreads(dir)
	if err != nil || len(list) != 2 || list[0].ID != b.ID {
		t.Fatalf("list: %+v %v; want the most recently used first", list, err)
	}
	if err := DeleteThread(dir, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadThread(dir, a.ID); !errors.Is(err, ErrNoThread) {
		t.Errorf("a deleted thread loaded: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ThreadsDir, a.ID+".json")); !os.IsNotExist(err) {
		t.Errorf("the deleted thread's file is still there: %v", err)
	}
	if err := DeleteThread(dir, a.ID); !errors.Is(err, ErrNoThread) {
		t.Errorf("deleting it again: %v", err)
	}
}

func TestThreadIDs(t *testing.T) {
	for _, id := range []string{"", "../x", "20261122-153000-abc", "20261122-153000-abcdef/..", "20261122-153000-ABCDEF"} {
		if ValidThreadID(id) {
			t.Errorf("%q is valid", id)
		}
		if _, err := LoadThread(t.TempDir(), id); !errors.Is(err, ErrNoThread) {
			t.Errorf("loading %q: %v", id, err)
		}
		if err := SaveThread(t.TempDir(), Conversation{ID: id}); err == nil {
			t.Errorf("saved a thread called %q", id)
		}
	}
	if id := NewThreadID(time.Now()); !ValidThreadID(id) {
		t.Errorf("a new id isn't valid: %s", id)
	}
}

func TestLoadThreadsSkipsABadFile(t *testing.T) {
	dir := t.TempDir()
	good := Conversation{ID: NewThreadID(time.Now()), Title: "good"}
	if err := SaveThread(dir, good); err != nil {
		t.Fatal(err)
	}
	bad := NewThreadID(time.Now())
	if err := os.WriteFile(filepath.Join(dir, ThreadsDir, bad+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, ThreadsDir, "notes.txt"), []byte("x"), 0o600)
	list, err := LoadThreads(dir)
	if len(list) != 1 || list[0].ID != good.ID || err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("got %+v, %v; want the good one and an error naming the bad one", list, err)
	}
	if list, err := LoadThreads(t.TempDir()); list != nil || err != nil {
		t.Errorf("no threads: %v %v", list, err)
	}
}

func TestTitle(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"  What's for dinner?  ", "What's for dinner?"},
		{"first line\nsecond line", "first line"},
		{"a   lot    of\tspace", "a lot of space"},
		{strings.Repeat("word ", 30), strings.TrimSpace(strings.Repeat("word ", 16)) + "…"},
		{strings.Repeat("x", 100), strings.Repeat("x", 80) + "…"},
	} {
		if got := Title(tc.in); got != tc.want {
			t.Errorf("Title(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if _, err := CleanTitle("  "); err == nil {
		t.Error("an empty title was taken")
	}
	if _, err := CleanTitle(strings.Repeat("x", MaxTitle+1)); err == nil {
		t.Error("an over-long title was taken")
	}
	if got, err := CleanTitle(" Weekend  plans "); err != nil || got != "Weekend plans" {
		t.Errorf("got %q %v", got, err)
	}
}

func TestMatches(t *testing.T) {
	c := Conversation{Title: "Weekend", Turns: []Turn{{Role: "user", Content: "Where should we go?"}, {Role: "assistant", Content: "Try the Lake District."}}}
	for q, want := range map[string]bool{
		"":                true,
		"weekend":         true,
		"LAKE":            true,
		"lake weekend":    true,
		"lake mountains":  false,
		"district  where": true,
	} {
		if got := Matches(c, q); got != want {
			t.Errorf("Matches(%q) = %v, want %v", q, got, want)
		}
	}
}

func TestMigrate(t *testing.T) {
	dir := t.TempDir()
	first := time.Date(2026, 11, 22, 15, 30, 0, 0, time.UTC)
	old := Conversation{Model: "qwen3:4b", Summary: "s", Summarised: 1, Ratios: map[string]float64{"qwen3:4b": 2.8},
		Turns: []Turn{{Role: "user", Content: "Plan the weekend\nplease", At: first}, {Role: "assistant", Content: "Sure.", At: first.Add(time.Minute)}}}
	raw, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(dir, StateFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	now := first.Add(48 * time.Hour)
	id, err := Migrate(dir, now)
	if err != nil || id == "" {
		t.Fatalf("migrate: %q %v", id, err)
	}
	got, err := LoadThread(dir, id)
	if err != nil || got.Title != "Plan the weekend" || got.Model != "qwen3:4b" || len(got.Turns) != 2 ||
		got.Summary != "s" || got.Summarised != 1 || !got.Created.Equal(first) || !got.Updated.Equal(first.Add(time.Minute)) {
		t.Errorf("the thread: %+v %v", got, err)
	}
	if s := LoadSettings(dir); s.Model != "qwen3:4b" || s.Ratios["qwen3:4b"] != 2.8 {
		t.Errorf("settings: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(dir, StateFile)); !os.IsNotExist(err) {
		t.Errorf("the old conversation is still there: %v", err)
	}
	if id, err := Migrate(dir, now); id != "" || err != nil {
		t.Errorf("migrating again: %q %v", id, err)
	}

	// A conversation that was cleared leaves its model choice, no thread.
	dir = t.TempDir()
	raw, _ = json.Marshal(Conversation{Model: "llama3.2:3b"})
	_ = os.WriteFile(filepath.Join(dir, StateFile), raw, 0o600)
	if id, err := Migrate(dir, now); id != "" || err != nil {
		t.Errorf("an empty conversation: %q %v", id, err)
	}
	if list, _ := LoadThreads(dir); len(list) != 0 {
		t.Errorf("an empty conversation made threads: %+v", list)
	}
	if s := LoadSettings(dir); s.Model != "llama3.2:3b" {
		t.Errorf("settings: %+v", s)
	}
}
