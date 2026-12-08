package chat

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// Folder is the chat folder's name in the state directory. It holds the
// house's notes, as plain files a person can open and share with
// `jag share add`: memory.md and the saved chats.
const Folder = "chat"

const (
	MemoryFile = "memory.md"
	SavedDir   = "saved"
	// MaxFact is the longest fact the page adds, in characters.
	MaxFact = 500
)

const memoryHeader = "# The house chat's memory: one fact per line. Every request to the chat's model includes these.\n# Lines starting with # are ignored. Everyone on the home network can read this.\n\n"

// FolderPath is the chat folder in stateDir.
func FolderPath(stateDir string) string { return filepath.Join(stateDir, Folder) }

// ReadMemory reads the facts: one per line, ignoring empty lines and lines
// starting with #, and dropping a leading "- " or "* ". No file is no facts.
// The file may have been edited by hand or through a share, so it is read
// leniently.
func ReadMemory(folder string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(folder, MemoryFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var facts []string
	for _, line := range strings.Split(string(raw), "\n") {
		if f, ok := fact(line); ok {
			facts = append(facts, f)
		}
	}
	return facts, nil
}

func fact(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", false
	}
	for _, bullet := range []string{"- ", "* "} {
		line = strings.TrimSpace(strings.TrimPrefix(line, bullet))
	}
	return line, line != ""
}

// CleanFact makes text one fact: one line, trimmed, at most MaxFact
// characters.
func CleanFact(text string) (string, error) {
	f := strings.Join(strings.Fields(text), " ")
	if f == "" {
		return "", errors.New("the fact is empty")
	}
	if len([]rune(f)) > MaxFact {
		return "", fmt.Errorf("the fact is %d characters: keep it to %d", len([]rune(f)), MaxFact)
	}
	return f, nil
}

// AddFact appends a fact to memory.md, creating the folder and file.
func AddFact(folder, text string) (string, error) {
	f, err := CleanFact(text)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(folder, MemoryFile)
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	s := string(raw)
	if s == "" {
		s = memoryHeader
	} else if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return f, writeAtomic(path, []byte(s+"- "+f+"\n"))
}

// DeleteFact removes every line that reads as fact, keeping the rest of the
// file as it was. It is by text, not position, because the file may change
// between reading and deleting.
func DeleteFact(folder, f string) error {
	path := filepath.Join(folder, MemoryFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("memory has no fact %q", f)
		}
		return err
	}
	lines := strings.Split(string(raw), "\n")
	kept := lines[:0]
	found := false
	for _, line := range lines {
		if got, ok := fact(line); ok && got == f {
			found = true
			continue
		}
		kept = append(kept, line)
	}
	if !found {
		return fmt.Errorf("memory has no fact %q (it may have just changed: reload the page)", f)
	}
	return writeAtomic(path, []byte(strings.Join(kept, "\n")))
}

// ClearMemory deletes memory.md.
func ClearMemory(folder string) error {
	err := os.Remove(filepath.Join(folder, MemoryFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// SaveChat writes the turns to saved/<date> <time> <first words>.md and
// returns the file's path relative to the folder.
func SaveChat(folder string, turns []Turn, now time.Time) (string, error) {
	if len(turns) == 0 {
		return "", errors.New("there is nothing to save yet")
	}
	dir := filepath.Join(folder, SavedDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	base := now.Format("2006-01-02 1504")
	if w := firstWords(turns[0].Content, 6); w != "" {
		base += " " + w
	}
	name := base + ".md"
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("%s %d.md", base, i)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# House chat, %s\n", now.Format("2 January 2006 15:04"))
	for _, t := range turns {
		switch t.Role {
		case "user":
			b.WriteString("\n**Asked:**\n\n")
		default:
			fmt.Fprintf(&b, "\n**Answered by %s:**\n\n", orDefault(t.Model, "the model"))
		}
		b.WriteString(strings.TrimSpace(t.Content))
		if t.Stopped {
			b.WriteString(" _(stopped)_")
		}
		b.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o600); err != nil {
		return "", err
	}
	return filepath.Join(SavedDir, name), nil
}

// firstWords is up to n words of s with letters and digits only, for a file
// name every system accepts.
func firstWords(s string, n int) string {
	words := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) > n {
		words = words[:n]
	}
	out := strings.ToLower(strings.Join(words, " "))
	if len(out) > 60 {
		out = strings.TrimSpace(out[:60])
	}
	return strings.ToValidUTF8(out, "")
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
