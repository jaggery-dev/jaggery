package chat

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// ThreadsDir holds one file per thread, <id>.json, in the state directory.
// Like the conversation before it, a thread is the chat's working state, not
// a note for the chat folder.
const ThreadsDir = "chat-threads"

// SettingsFile keeps what isn't a thread's: the model new threads start
// with, and the characters per token learnt per model.
const SettingsFile = "chat-settings.json"

// ErrNoThread says there is no thread with that id.
var ErrNoThread = errors.New("there is no such thread: pick one from the list")

// Settings are the chat's own, shared by every thread.
type Settings struct {
	// Model is the one picked last, for new threads; empty for the default.
	Model  string             `json:"model,omitempty"`
	Ratios map[string]float64 `json:"ratios,omitempty"`
}

// LoadSettings reads the settings; none is the defaults.
func LoadSettings(stateDir string) Settings {
	var s Settings
	raw, err := os.ReadFile(filepath.Join(stateDir, SettingsFile))
	if err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

// SaveSettings writes the settings.
func SaveSettings(stateDir string, s Settings) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(stateDir, SettingsFile), raw)
}

// ThreadInfo is a thread as the list shows it.
type ThreadInfo struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Model   string    `json:"model,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	Turns   int       `json:"turns"`
}

// Info is the thread as the list shows it.
func (c Conversation) Info() ThreadInfo {
	return ThreadInfo{ID: c.ID, Title: c.Title, Model: c.Model, Created: c.Created, Updated: c.Updated, Turns: len(c.Turns)}
}

var threadID = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$`)

// ValidThreadID says whether id is one NewThreadID could have made, so it is
// safe as a file name.
func ValidThreadID(id string) bool { return threadID.MatchString(id) }

// NewThreadID is a new thread's id: when it was made, then random, so ids
// sort by age and two made in the same second differ.
func NewThreadID(now time.Time) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

func threadPath(stateDir, id string) string {
	return filepath.Join(stateDir, ThreadsDir, id+".json")
}

// LoadThread reads one thread.
func LoadThread(stateDir, id string) (Conversation, error) {
	if !ValidThreadID(id) {
		return Conversation{}, ErrNoThread
	}
	raw, err := os.ReadFile(threadPath(stateDir, id))
	if errors.Is(err, os.ErrNotExist) {
		return Conversation{}, ErrNoThread
	}
	if err != nil {
		return Conversation{}, err
	}
	return parseThread(raw, id)
}

func parseThread(raw []byte, id string) (Conversation, error) {
	var c Conversation
	if err := json.Unmarshal(raw, &c); err != nil {
		return Conversation{}, fmt.Errorf("%s/%s.json: %w", ThreadsDir, id, err)
	}
	c.ID = id
	if c.Summarised < 0 || c.Summarised > len(c.Turns) {
		c.Summarised, c.Summary = 0, ""
	}
	return c, nil
}

// SaveThread writes a thread, swapped in by rename so a reader never sees
// half a file.
func SaveThread(stateDir string, c Conversation) error {
	if !ValidThreadID(c.ID) {
		return fmt.Errorf("a thread's id isn't valid: %q", c.ID)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, ThreadsDir), 0o700); err != nil {
		return err
	}
	c.Ratios = nil // in the settings now
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeAtomic(threadPath(stateDir, c.ID), raw)
}

// DeleteThread deletes a thread from disk.
func DeleteThread(stateDir, id string) error {
	if !ValidThreadID(id) {
		return ErrNoThread
	}
	err := os.Remove(threadPath(stateDir, id))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoThread
	}
	return err
}

// LoadThreads reads every thread, most recently used first. A file that
// can't be read is left out and named in the error, so one bad file doesn't
// hide the rest.
func LoadThreads(stateDir string) ([]Conversation, error) {
	entries, err := os.ReadDir(filepath.Join(stateDir, ThreadsDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var (
		out  []Conversation
		errs []error
	)
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok || !ValidThreadID(id) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(stateDir, ThreadsDir, e.Name()))
		if err == nil {
			var c Conversation
			if c, err = parseThread(raw, id); err == nil {
				out = append(out, c)
				continue
			}
		}
		errs = append(errs, err)
	}
	SortThreads(out)
	return out, errors.Join(errs...)
}

// SortThreads puts the most recently used first.
func SortThreads(list []Conversation) {
	sort.SliceStable(list, func(i, j int) bool { return newer(list[i].Info(), list[j].Info()) })
}

// SortInfos puts the most recently used first.
func SortInfos(list []ThreadInfo) {
	sort.SliceStable(list, func(i, j int) bool { return newer(list[i], list[j]) })
}

func newer(a, b ThreadInfo) bool {
	if !a.Updated.Equal(b.Updated) {
		return a.Updated.After(b.Updated)
	}
	return a.ID > b.ID
}

// MaxTitle is the most characters a thread's title has.
const MaxTitle = 80

// Title is a thread's title from its first message: its first line, cut at
// a word near MaxTitle characters.
func Title(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.Join(strings.Fields(line), " ")
	r := []rune(line)
	if len(r) <= MaxTitle {
		return line
	}
	cut := string(r[:MaxTitle])
	if i := strings.LastIndexFunc(cut, unicode.IsSpace); i > MaxTitle/2 {
		cut = cut[:i]
	}
	return strings.TrimRightFunc(cut, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) }) + "…"
}

// CleanTitle is a title a person typed, or an error saying what's wrong.
func CleanTitle(text string) (string, error) {
	t := strings.Join(strings.Fields(text), " ")
	if t == "" {
		return "", errors.New("the title is empty: type one")
	}
	if len([]rune(t)) > MaxTitle {
		return "", fmt.Errorf("the title is longer than %d characters: shorten it", MaxTitle)
	}
	return t, nil
}

// Matches says whether every word of q is in the thread's title or turns,
// ignoring case.
func Matches(c Conversation, q string) bool {
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 {
		return true
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(c.Title))
	for _, t := range c.Turns {
		b.WriteByte('\n')
		b.WriteString(strings.ToLower(t.Content))
	}
	all := b.String()
	for _, w := range words {
		if !strings.Contains(all, w) {
			return false
		}
	}
	return true
}

// Migrate turns the one conversation from before threads into the first
// thread, and its model and ratios into the settings, then deletes it. It
// reports the thread made, if one was.
func Migrate(stateDir string, now time.Time) (string, error) {
	legacy := filepath.Join(stateDir, StateFile)
	c, err := LoadConversation(stateDir)
	if err != nil {
		return "", err
	}
	if _, statErr := os.Stat(legacy); errors.Is(statErr, os.ErrNotExist) {
		return "", nil
	}
	s := LoadSettings(stateDir)
	if s.Model == "" {
		s.Model = c.Model
	}
	if len(s.Ratios) == 0 {
		s.Ratios = c.Ratios
	}
	if err := SaveSettings(stateDir, s); err != nil {
		return "", err
	}
	id := ""
	if len(c.Turns) > 0 {
		t := FromConversation(c, now)
		if err := SaveThread(stateDir, t); err != nil {
			return "", err
		}
		id = t.ID
	}
	return id, os.Remove(legacy)
}

// FromConversation makes a thread of a conversation from before threads:
// named after its first message, dated by its first and last turns.
func FromConversation(c Conversation, now time.Time) Conversation {
	t := c
	t.Ratios = nil
	t.Created, t.Updated = now, now
	if len(c.Turns) > 0 {
		if at := c.Turns[0].At; !at.IsZero() {
			t.Created = at
		}
		if at := c.Turns[len(c.Turns)-1].At; !at.IsZero() {
			t.Updated = at
		}
	}
	t.ID = NewThreadID(t.Created)
	for _, turn := range c.Turns {
		if turn.Role == "user" {
			t.Title = Title(turn.Content)
			break
		}
	}
	if t.Title == "" {
		t.Title = "Conversation"
	}
	return t
}
