package chat

import (
	"fmt"
	"path"
	"strings"
)

// Skill is a set of instructions the house wrote for the chat, from a file
// in a shared folder whose name contains "skills" (tech-specs/house-chat.md).
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"-"`
	// Source is where it came from, "share/path"; Writable says agents can
	// change that file through the share.
	Source   string `json:"source"`
	Writable bool   `json:"writable,omitempty"`
	// Share is the share the Skills file is in, where File is too.
	Share string `json:"-"`

	// A skill that keeps a file, in the Goofy format: "- file:", "- add:",
	// "- line:" and "- done:" lines under its heading (and "- say:" as its
	// description). File is relative to the share.
	File string `json:"file,omitempty"`
	Add  string `json:"add,omitempty"`  // "top" or "bottom" (default)
	Line string `json:"line,omitempty"` // "{date} {time} - {text}"; default "- {text}"
	Done string `json:"done,omitempty"` // "check" or "remove"; empty: items can't be finished
}

// Keeps reports a skill that adds to a file.
func (s Skill) Keeps() bool { return s.File != "" }

// MaxSkillsFile is the most of a Skills file that is read.
const MaxSkillsFile = 64 << 10

// IsSkillsFile reports whether a file's name makes it a Skills file: its
// name contains "skills" in any case, and it is Markdown or plain text.
func IsSkillsFile(p string) bool {
	base := strings.ToLower(path.Base(p))
	ext := path.Ext(base)
	return strings.Contains(strings.TrimSuffix(base, ext), "skills") && (ext == ".md" || ext == ".txt" || ext == ".markdown")
}

// ParseSkills reads a Skills file: each "## Name" heading starts a skill,
// the first line after it is its description, and the rest its
// instructions. Text before the first heading is ignored. A file without
// any "## " heading is one skill, named after the file.
func ParseSkills(text, source string, writable bool) []Skill {
	share, _, _ := strings.Cut(source, "/")
	var out []Skill
	var cur *Skill
	var body []string
	flush := func() {
		if cur == nil {
			return
		}
		var rest []string
		for _, l := range body {
			if k, v, ok := skillKey(l); ok {
				switch k {
				case "say":
					cur.Description = v
				case "file":
					cur.File = strings.TrimPrefix(v, "/")
				case "add":
					cur.Add = strings.ToLower(v)
				case "line":
					cur.Line = strings.Trim(v, "`")
				case "done":
					cur.Done = strings.ToLower(v)
				}
				continue
			}
			rest = append(rest, l)
		}
		lines := trimBlank(rest)
		if cur.Description == "" && len(lines) > 0 {
			cur.Description, lines = strings.TrimSpace(lines[0]), lines[1:]
		}
		cur.Body = strings.TrimSpace(strings.Join(lines, "\n"))
		cur.Share = share
		if cur.Name != "" && (cur.Description != "" || cur.Body != "") {
			out = append(out, *cur)
		}
		cur, body = nil, nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if name, ok := strings.CutPrefix(line, "## "); ok {
			flush()
			cur = &Skill{Name: strings.TrimSpace(name), Source: source, Writable: writable}
			continue
		}
		if cur != nil {
			body = append(body, line)
		}
	}
	flush()
	if len(out) == 0 && !strings.Contains("\n"+text, "\n## ") {
		lines := trimBlank(strings.Split(text, "\n"))
		for len(lines) > 0 && strings.HasPrefix(lines[0], "#") {
			lines = trimBlank(lines[1:]) // a "# Title" line isn't the description
		}
		if len(lines) > 0 {
			name := strings.TrimSuffix(path.Base(source), path.Ext(source))
			out = append(out, Skill{Name: name, Description: strings.TrimSpace(lines[0]),
				Body: strings.TrimSpace(strings.Join(lines[1:], "\n")), Source: source, Writable: writable, Share: share})
		}
	}
	return out
}

// skillKey reads a "- key: value" line of a Goofy-style skill.
func skillKey(line string) (key, value string, ok bool) {
	l := strings.TrimSpace(line)
	l, ok = strings.CutPrefix(l, "- ")
	if !ok {
		return "", "", false
	}
	k, v, ok := strings.Cut(l, ":")
	k = strings.ToLower(strings.Trim(strings.TrimSpace(k), "*"))
	switch k {
	case "say", "file", "add", "line", "done":
		return k, strings.TrimSpace(v), ok
	}
	return "", "", false
}

func trimBlank(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// FindSkill finds a skill by name, ignoring case.
func FindSkill(skills []Skill, name string) (Skill, bool) {
	for _, s := range skills {
		if strings.EqualFold(strings.TrimSpace(name), s.Name) {
			return s, true
		}
	}
	return Skill{}, false
}

// SkillsText is how skills go into a request, within limit tokens. When
// every skill fits in full, they all go in: the most reliable way for a
// small model. Otherwise only names and descriptions go in, and a model that
// can call tools fetches one with use_skill; one that can't gets none.
// inline says which happened.
func SkillsText(skills []Skill, limit int, ratio float64, canCall bool) (text string, inline bool) {
	if len(skills) == 0 {
		return "", false
	}
	var full strings.Builder
	full.WriteString("Skills the house set up. When a message fits one, follow its instructions:")
	for _, s := range skills {
		fmt.Fprintf(&full, "\n\n### %s\n%s", s.Name, s.Description)
		if s.Keeps() && canCall {
			fmt.Fprintf(&full, "\nKeeps %s: call add_entry with skill %q and the text to add", s.File, s.Name)
			if s.Done != "" {
				full.WriteString("; when an item is finished, call finish_item")
			}
			full.WriteString(".")
		}
		if s.Body != "" {
			full.WriteString("\n" + s.Body)
		}
	}
	if HasKeeping(skills) && canCall {
		full.WriteString("\n\n" + keepingNote)
	}
	if Tokens(full.String(), ratio) <= limit {
		return full.String(), true
	}
	if !canCall {
		return "", false
	}
	var list strings.Builder
	list.WriteString("Skills the house set up. When a message fits one, call use_skill with its name first, then follow what it says:")
	for i, s := range skills {
		line := fmt.Sprintf("\n- %s: %s", s.Name, s.Description)
		if s.Keeps() {
			line += fmt.Sprintf(" (keeps %s: add_entry)", s.File)
		}
		if Tokens(list.String()+line, ratio) > limit {
			fmt.Fprintf(&list, "\n- and %d more", len(skills)-i)
			break
		}
		list.WriteString(line)
	}
	if HasKeeping(skills) {
		list.WriteString("\n" + keepingNote)
	}
	return list.String(), false
}

// keepingNote says how to use the file-keeping tools.
const keepingNote = "Skills that keep a file: add with add_entry (only the item itself as text, such as \"milk\" or \"Baby woke up\"; " +
	"pass time as HH:MM when the person says when it happened). When someone finished an item, call finish_item. " +
	"When someone says undo that, call undo_last_change. Say what you changed."

// HasKeeping reports whether any skill keeps a file.
func HasKeeping(skills []Skill) bool {
	for _, s := range skills {
		if s.Keeps() {
			return true
		}
	}
	return false
}

// UseSkillTool is the tool that fetches a skill's instructions.
var UseSkillTool = Tool{Type: "function", Function: ToolFunction{
	Name:        "use_skill",
	Description: "Get the full instructions of one of the house's skills, by its name.",
	Parameters: map[string]any{
		"type":       "object",
		"properties": map[string]any{"name": map[string]any{"type": "string", "description": "the skill's name, as listed"}},
		"required":   []string{"name"},
	},
}}
