package agents

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A Claude Code agent file as people write them, with fields Jaggery doesn't
// read and tools it has no equivalent for.
const claudeAgent = `---
name: kitchen
description: Plans meals and answers cooking questions from the house's recipes.
model: sonnet
color: green
permissionMode: default
tools: Read, Grep, Glob, Bash(git:*), WebFetch, mcp__weather__forecast
skills:
  - meal-plan
mcpServers:
  - weather
  - notes:
      type: http
      url: http://nas.local:9000/mcp
  - git:
      command: uvx
hooks:
  PreToolUse:
    - matcher: Bash
maxTurns: 12
---
You help the household plan meals.

Use the recipes in the house share.
`

func TestParseAgentFromClaudeCode(t *testing.T) {
	a, err := ParseAgent("agents/kitchen.md", []byte(claudeAgent))
	if err != nil {
		t.Fatal(err)
	}
	check := func(field string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", field, got, want)
		}
	}
	check("Name", a.Name, "kitchen")
	check("Description", a.Description, "Plans meals and answers cooking questions from the house's recipes.")
	check("Model", a.Model, "")
	check("Instructions", a.Instructions, "You help the household plan meals.\n\nUse the recipes in the house share.")
	check("Skills", a.Skills, []string{"meal-plan"})
	check("Servers", a.Servers, []string{"weather", "notes", "git"})
	check("Inline", a.Inline, []InlineServer{{Name: "notes", URL: "http://nas.local:9000/mcp"}, {Name: "git", Command: "uvx"}})
	check("Tools", a.Tools, []string{"read_file", "search", "list_dir", "mcp__weather__forecast"})
	check("Disallowed", a.Disallowed, []string(nil))
	check("MaxTurns", a.MaxTurns, MaxMaxTurns)
	check("Unused", a.Unused, []string{"color", "hooks", "permissionMode"})

	notes := strings.Join(a.Notes, "\n")
	for _, want := range []string{
		`model "sonnet"`,
		"maxTurns 12",
		`tool "Bash(git:*)"`,
		`tool "WebFetch"`,
		`server "notes" is written out in the file; Jaggery uses only the server a person adds under that name: jag mcp add notes http://nas.local:9000/mcp`,
		`server "git" is a local program`,
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes don't mention %q:\n%s", want, notes)
		}
	}
}

func TestParseAgent(t *testing.T) {
	cases := []struct {
		name  string
		front string
		check func(t *testing.T, a Agent)
	}{
		{"defaults", "name: a\ndescription: d", func(t *testing.T, a Agent) {
			if a.Model != "" || a.Tools != nil || a.MaxTurns != DefaultMaxTurns || len(a.Notes) != 0 {
				t.Errorf("got %+v", a)
			}
		}},
		{"house model kept", "name: a\ndescription: d\nmodel: qwen3:8b", func(t *testing.T, a Agent) {
			if a.Model != "qwen3:8b" {
				t.Errorf("model = %q", a.Model)
			}
		}},
		{"inherit is the default", "name: a\ndescription: d\nmodel: inherit", func(t *testing.T, a Agent) {
			if a.Model != "" || len(a.Notes) != 0 {
				t.Errorf("model = %q, notes %q", a.Model, a.Notes)
			}
		}},
		{"no usable tools means none, not all", "name: a\ndescription: d\ntools: Bash", func(t *testing.T, a Agent) {
			if a.Tools == nil || len(a.Tools) != 0 {
				t.Errorf("tools = %#v, want empty and not nil", a.Tools)
			}
		}},
		{"house tool names", "name: a\ndescription: d\ntools: [read_file, use_skill, read_file]", func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a.Tools, []string{"read_file", "use_skill"}) {
				t.Errorf("tools = %#v", a.Tools)
			}
		}},
		{"disallowed", "name: a\ndescription: d\ndisallowedTools: Grep", func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a.Disallowed, []string{"search"}) {
				t.Errorf("disallowed = %#v", a.Disallowed)
			}
		}},
		{"a tool's server counts as asked for", "name: a\ndescription: d\nmcpServers: notes\ntools: mcp__weather__forecast, mcp__notes, Read", func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a.Servers, []string{"notes", "weather"}) {
				t.Errorf("servers = %#v", a.Servers)
			}
		}},
		{"servers as one line", "name: a\ndescription: d\nmcpServers: weather, notes", func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a.Servers, []string{"weather", "notes"}) {
				t.Errorf("servers = %#v", a.Servers)
			}
		}},
		{"servers as a map", "name: a\ndescription: d\nmcpServers:\n  weather:\n    url: https://mcp.example.com/w", func(t *testing.T, a Agent) {
			if !reflect.DeepEqual(a.Servers, []string{"weather"}) || len(a.Inline) != 1 || a.Inline[0].AddCommand() != "jag mcp add weather https://mcp.example.com/w" {
				t.Errorf("servers %#v inline %#v", a.Servers, a.Inline)
			}
		}},
		{"server tool without a server", "name: a\ndescription: d\ntools: mcp__", func(t *testing.T, a Agent) {
			if len(a.Tools) != 0 || len(a.Notes) != 1 {
				t.Errorf("tools %#v notes %q", a.Tools, a.Notes)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, err := ParseAgent("a.md", []byte("---\n"+c.front+"\n---\nInstructions.\n"))
			if err != nil {
				t.Fatal(err)
			}
			c.check(t, a)
		})
	}
}

func TestParseAgentRefuses(t *testing.T) {
	cases := []struct {
		name, file string
		line       int
		msg        string
	}{
		{"no front matter", "# Kitchen\n", 0, "no front matter"},
		{"no name", "---\ndescription: d\n---\n", 0, "no name"},
		{"bad name", "---\nname: Kitchen Helper\ndescription: d\n---\n", 2, "lower case"},
		{"no description", "---\nname: a\n---\n", 0, "no description"},
		{"maxTurns not a number", "---\nname: a\ndescription: d\nmaxTurns: lots\n---\n", 4, "whole number"},
		{"maxTurns zero", "---\nname: a\ndescription: d\nmaxTurns: 0\n---\n", 4, "whole number"},
		{"name is a list", "---\nname: [a, b]\ndescription: d\n---\n", 2, "one value"},
		{"front matter error has its line", "---\nname: a\ndescription: d\nhooks: {x: y}\n---\n", 4, "not supported"},
		{"inline server without settings", "---\nname: a\ndescription: d\nmcpServers:\n  weather: yes\n---\n", 5, "settings"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseAgent("agents/a.md", []byte(c.file))
			fe, ok := err.(*FileError)
			if !ok {
				t.Fatalf("err = %v, want a FileError", err)
			}
			if fe.Line != c.line || !strings.Contains(fe.Msg, c.msg) || fe.Path != "agents/a.md" {
				t.Errorf("got %v, want line %d containing %q", fe, c.line, c.msg)
			}
		})
	}
}

func TestParseSkill(t *testing.T) {
	s, err := ParseSkill("skills/meal-plan/SKILL.md", []byte("---\nname: meal-plan\ndescription: Use when someone asks what to cook this week.\n---\n# Meal plan\n\nPick five dinners.\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "meal-plan" || s.Dir != filepath.FromSlash("skills/meal-plan") || s.Body != "# Meal plan\n\nPick five dinners." {
		t.Errorf("got %+v", s)
	}
	s, err = ParseSkill("skills/grocery/SKILL.md", []byte("---\ndescription: Keeps the shopping list.\n---\nBody"))
	if err != nil || s.Name != "grocery" {
		t.Errorf("a skill with no name should take its folder's: %+v, %v", s, err)
	}
	for _, bad := range []string{
		"no front matter",
		"---\nname: grocery\n---\n",
		"---\nname: Grocery List\ndescription: d\n---\n",
	} {
		if _, err := ParseSkill("skills/grocery/SKILL.md", []byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// write puts files under dir, creating folders.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	kitchenFile = "---\nname: kitchen\ndescription: Plans meals.\nskills: meal-plan\n---\nHelp.\n"
	helperFile  = "---\nname: homework\ndescription: Helps with homework.\n---\nHelp.\n"
	mealPlan    = "---\nname: meal-plan\ndescription: Plans the week.\n---\nPick five.\n"
)

func TestLoadLayouts(t *testing.T) {
	cases := []struct {
		name   string
		files  map[string]string
		path   string // relative to the temporary folder
		root   string
		plugin string
		agents []string
	}{
		{"folder with agents and skills", map[string]string{
			"agents/kitchen.md":         kitchenFile,
			"agents/homework.md":        helperFile,
			"agents/notes.txt":          "not an agent",
			"skills/meal-plan/SKILL.md": mealPlan,
		}, ".", ".", "", []string{"homework", "kitchen"}},
		{"Claude Code plugin", map[string]string{
			".claude-plugin/plugin.json": `{"name": "meal-helpers", "version": "1.0.0"}`,
			"agents/kitchen.md":          kitchenFile,
			"skills/meal-plan/SKILL.md":  mealPlan,
			".mcp.json":                  `{"mcpServers": {"weather": {"type": "http", "url": "https://mcp.example.com/weather"}, "files": {"command": "npx"}}}`,
		}, ".", ".", "meal-helpers", []string{"kitchen"}},
		{"project with a .claude folder", map[string]string{
			".claude/agents/kitchen.md":         kitchenFile,
			".claude/skills/meal-plan/SKILL.md": mealPlan,
		}, ".", ".claude", "", []string{"kitchen"}},
		{".claude folder given directly", map[string]string{
			".claude/agents/kitchen.md":         kitchenFile,
			".claude/skills/meal-plan/SKILL.md": mealPlan,
		}, ".claude", ".claude", "", []string{"kitchen"}},
		{"one agent file finds its skills", map[string]string{
			"agents/kitchen.md":         kitchenFile,
			"agents/homework.md":        helperFile,
			"skills/meal-plan/SKILL.md": mealPlan,
		}, "agents/kitchen.md", ".", "", []string{"kitchen"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.files)
			p, err := Load(filepath.Join(dir, c.path))
			if err != nil {
				t.Fatal(err)
			}
			if p.Root != filepath.Join(dir, c.root) || p.Name != c.plugin {
				t.Errorf("root %q name %q, want %q %q", p.Root, p.Name, filepath.Join(dir, c.root), c.plugin)
			}
			var names []string
			for _, a := range p.Agents {
				names = append(names, a.Name)
			}
			if !reflect.DeepEqual(names, c.agents) {
				t.Errorf("agents %v, want %v", names, c.agents)
			}
			if _, ok := p.Skills["meal-plan"]; !ok {
				t.Errorf("skills %v, want meal-plan", p.Skills)
			}
		})
	}
}

func TestLoadReadsMCPJSON(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"agents/kitchen.md":         kitchenFile,
		"skills/meal-plan/SKILL.md": mealPlan,
		".mcp.json":                 `{"mcpServers": {"weather": {"type": "http", "url": "https://mcp.example.com/weather"}, "files": {"command": "npx"}}}`,
	})
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []InlineServer{{Name: "files", Command: "npx"}, {Name: "weather", URL: "https://mcp.example.com/weather"}}
	if !reflect.DeepEqual(p.Servers, want) {
		t.Errorf("servers %#v, want %#v", p.Servers, want)
	}
}

func TestLoadRefuses(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		msg   string
	}{
		{"no agents", map[string]string{"README.md": "hi"}, "no agents in"},
		{"empty agents folder", map[string]string{"agents/README.txt": "hi"}, "no agents in"},
		{"missing skill", map[string]string{"agents/kitchen.md": kitchenFile}, `the skill "meal-plan"`},
		{"two agents with one name", map[string]string{
			"agents/a.md": helperFile, "agents/b.md": helperFile,
		}, `two agents are named "homework"`},
		{"bad agent file", map[string]string{"agents/a.md": "---\nname: a\n---\n"}, "no description"},
		{"bad skill", map[string]string{
			"agents/a.md": helperFile, "skills/x/SKILL.md": "---\nname: x\n---\n",
		}, "no description"},
		{"bad plugin.json", map[string]string{
			"agents/a.md": helperFile, ".claude-plugin/plugin.json": "{",
		}, "isn't valid JSON"},
		{"bad .mcp.json", map[string]string{"agents/a.md": helperFile, ".mcp.json": "["}, "isn't valid JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.files)
			_, err := Load(dir)
			if err == nil || !strings.Contains(err.Error(), c.msg) {
				t.Errorf("err = %v, want one containing %q", err, c.msg)
			}
		})
	}
}

func TestLoadRefusesHugeFile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"agents/a.md": helperFile + strings.Repeat("x", maxFileSize)})
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "the most Jaggery reads") {
		t.Errorf("err = %v", err)
	}
}

func TestLoadMissingPath(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nothing")); err == nil || !strings.Contains(err.Error(), "can't read") {
		t.Errorf("err = %v", err)
	}
}
