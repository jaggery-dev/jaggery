package chat

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Skills that keep a file (the Goofy format) change it through three tools
// the chat answers itself: add a line, finish an item, and undo the last
// change. The file is always the skill's own, in the skill's own share, so
// a model can't write anywhere else.

// KeepingTools are the tools for skills that keep a file.
var KeepingTools = []Tool{
	{Type: "function", Function: ToolFunction{
		Name:        "add_entry",
		Description: "Add an entry to the file a skill keeps, in the skill's own format.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"skill": map[string]any{"type": "string", "description": "the skill's name"},
				"text":  map[string]any{"type": "string", "description": "only the entry itself, such as \"milk\" or \"Baby woke up\""},
				"time":  map[string]any{"type": "string", "description": "HH:MM, when the person said when it happened; leave out for now"},
			},
			"required": []string{"skill", "text"},
		},
	}},
	{Type: "function", Function: ToolFunction{
		Name:        "finish_item",
		Description: "Mark an item in a skill's file as finished: ticks it or removes it, as the skill says.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"skill": map[string]any{"type": "string", "description": "the skill's name"},
				"item":  map[string]any{"type": "string", "description": "words from the item, such as \"milk\""},
			},
			"required": []string{"skill", "item"},
		},
	}},
	{Type: "function", Function: ToolFunction{
		Name:        "undo_last_change",
		Description: "Undo the last change the chat made to a file.",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
	}},
}

// IsKeepingTool reports a tool from KeepingTools.
func IsKeepingTool(name string) bool {
	for _, t := range KeepingTools {
		if t.Function.Name == name {
			return true
		}
	}
	return false
}

// EntryTime is when an entry happened: now, or today at hhmm. A time more
// than an hour ahead of now was last night ("woke up at 23:30", said at
// 00:10).
func EntryTime(now time.Time, hhmm string) (time.Time, error) {
	hhmm = strings.TrimSpace(hhmm)
	if hhmm == "" {
		return now, nil
	}
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		return now, fmt.Errorf("time %q: use HH:MM, such as 00:30", hhmm)
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
	if at.Sub(now) > time.Hour {
		at = at.AddDate(0, 0, -1)
	}
	return at, nil
}

// RenderLine fills a skill's line: {text}, and for diaries {date} (24-Nov),
// {time} (00:30), {day} (Mon) and {year} (2026).
func RenderLine(tpl, text string, at time.Time) string {
	if strings.TrimSpace(tpl) == "" {
		tpl = "- {text}"
	}
	return strings.NewReplacer(
		"{text}", strings.Join(strings.Fields(text), " "),
		"{date}", at.Format("02-Jan"),
		"{time}", at.Format("15:04"),
		"{day}", at.Format("Mon"),
		"{year}", at.Format("2006"),
	).Replace(tpl)
}

// AddEntry adds a line to a file's content: first (after any "# " title
// lines) for add: top, last otherwise.
func AddEntry(content string, s Skill, text string, at time.Time) (string, string, error) {
	if strings.TrimSpace(text) == "" {
		return "", "", errors.New("there is nothing to add")
	}
	line := RenderLine(s.Line, text, at)
	lines := splitLines(content)
	if s.Add == "top" {
		i := 0
		for i < len(lines) && (strings.HasPrefix(lines[i], "# ") || strings.TrimSpace(lines[i]) == "") {
			i++
		}
		lines = append(lines[:i], append([]string{line}, lines[i:]...)...)
	} else {
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n") + "\n", line, nil
}

// FinishItem ticks ("check") or removes ("remove") the first open item whose
// text contains item, ignoring case.
func FinishItem(content string, s Skill, item string) (string, string, error) {
	want := strings.ToLower(strings.TrimSpace(item))
	if want == "" {
		return "", "", errors.New("say which item")
	}
	switch s.Done {
	case "check", "remove":
	default:
		return "", "", fmt.Errorf("the %s skill doesn't say how to finish an item", s.Name)
	}
	lines := splitLines(content)
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if !strings.Contains(strings.ToLower(t), want) || strings.HasPrefix(t, "#") || strings.HasPrefix(strings.ToLower(t), "- [x]") {
			continue
		}
		if s.Done == "remove" {
			lines = append(lines[:i], lines[i+1:]...)
			return strings.Join(lines, "\n") + "\n", t, nil
		}
		if !strings.Contains(l, "[ ]") {
			continue
		}
		lines[i] = strings.Replace(l, "[ ]", "[x]", 1)
		return strings.Join(lines, "\n") + "\n", strings.TrimSpace(lines[i]), nil
	}
	return "", "", fmt.Errorf("there is no open item with %q in %s", item, s.File)
}

func splitLines(content string) []string {
	content = strings.TrimRight(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if content == "" {
		return nil
	}
	return strings.Split(content, "\n")
}
