// Package agents reads the house's ready-made agents: Claude Code subagent
// files (a model, instructions, skills, tools and MCP servers) and Agent
// Skills folders (skills/<name>/SKILL.md), alone or in a Claude Code plugin
// or .claude folder (tech-specs/house-agents.md).
//
// It only reads files. What an agent may reach is recorded when a person
// adds it, at a terminal; a file can narrow that later but never widen it.
package agents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Tool rounds per answer: the default, and the most a file can ask for.
const (
	DefaultMaxTurns = 4
	MaxMaxTurns     = 8
)

// HouseTools are the tools Jaggery itself offers an agent: the shares'
// read-only tools and use_skill, which the agent's machine answers.
var HouseTools = []string{"list_shares", "list_dir", "read_file", "search", "use_skill"}

// WriteFile is the shares' tool that writes a file. An agent gets it only
// when its tools name it (Write or Edit in Claude Code's names), for the
// files and folders its shares name, in a share a person made writable.
// Never by default, and delete_file never.
const WriteFile = "write_file"

// AskAgent is the tool that asks another agent in the house to do a task
// (Agent, or Task, in Claude Code's names). An agent gets it only when its
// tools name it. The agent asked runs with what it may reach itself, and
// can't ask agents in turn.
const AskAgent = "ask_agent"

// Agent is one agent file, read.
type Agent struct {
	Name        string
	Description string
	// Model is a model on ai.local or an allowed hosted model; empty means
	// the house's default.
	Model        string
	Instructions string
	Skills       []string
	// Servers are the MCP servers named in the file, which a person adds
	// at a terminal. Inline are servers written out in full, which are not
	// used: a person adds each at a terminal.
	Servers []string
	Inline  []InlineServer
	// Tools narrows what is on offer; nil means everything the agent may
	// reach. Disallowed removes from it. Both use Jaggery's names.
	Tools      []string
	Disallowed []string
	// Shares are the house's shared folders it may read, by name; nil
	// means the file names none (see Current.Shares).
	Shares []string
	// Agents are the agents it may ask, when its tools name some
	// (Agent(kitchen, household)); nil means every agent in the house.
	// Only used when Tools has AskAgent.
	Agents   []string
	MaxTurns int
	// Path is the agent file.
	Path string
	// Unused lists fields Jaggery doesn't read; Notes says what else was
	// changed or left out, for jag agent add to show.
	Unused []string
	Notes  []string
}

// InlineServer is an MCP server written out in an agent file or a plugin's
// .mcp.json.
type InlineServer struct {
	Name    string
	URL     string // empty for a local (stdio) server
	Command string // set for a local server, which Jaggery doesn't run
}

// AddCommand is the command that adds the server, or "" for a local server.
func (s InlineServer) AddCommand() string {
	if s.URL == "" {
		return ""
	}
	return "jag mcp add " + s.Name + " " + s.URL
}

// Skill is an Agent Skills folder: SKILL.md's name, description and body.
type Skill struct {
	Name        string
	Description string
	Body        string
	Dir         string
}

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// The fields Jaggery reads in an agent file.
var agentFields = map[string]bool{
	"name": true, "description": true, "model": true, "skills": true,
	"mcpServers": true, "tools": true, "disallowedTools": true, "maxTurns": true,
	"shares": true,
}

// Claude's own model names mean nothing in a house.
var claudeAliases = map[string]bool{"sonnet": true, "opus": true, "haiku": true}

// Claude Code's tools that have a Jaggery equivalent.
var claudeTools = map[string][]string{
	"Read":      {"read_file"},
	"Grep":      {"search"},
	"Glob":      {"list_dir"},
	"LS":        {"list_dir"},
	"Write":     {WriteFile},
	"Edit":      {WriteFile},
	"MultiEdit": {WriteFile},
	"Agent":     {AskAgent},
	"Task":      {AskAgent},
}

// FileError is a problem in one file, with the line when there is one.
type FileError struct {
	Path string
	Line int
	Msg  string
}

func (e *FileError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s, line %d: %s", e.Path, e.Line, e.Msg)
	}
	return fmt.Sprintf("%s: %s", e.Path, e.Msg)
}

func fileErr(path string, err error) error {
	var le *lineError
	if errors.As(err, &le) {
		return &FileError{Path: path, Line: le.line, Msg: le.msg}
	}
	return &FileError{Path: path, Msg: err.Error()}
}

// ParseAgent reads an agent file.
func ParseAgent(path string, data []byte) (Agent, error) {
	fm, body, first, ok := splitFrontMatter(data)
	if !ok {
		return Agent{}, &FileError{Path: path, Msg: "no front matter: an agent file starts with a block between two \"---\" lines giving at least name and description"}
	}
	root, err := parseFrontMatter(fm, first)
	if err != nil {
		return Agent{}, fileErr(path, err)
	}
	a := Agent{Path: path, Instructions: strings.TrimSpace(body), MaxTurns: DefaultMaxTurns}
	for _, k := range root.keys {
		if !agentFields[k] {
			a.Unused = append(a.Unused, k)
		}
	}
	sort.Strings(a.Unused)
	get := func(key string) (string, error) {
		s, err := root.vals[key].scalar()
		if err != nil {
			return "", fileErr(path, err)
		}
		return strings.TrimSpace(s), nil
	}

	if a.Name, err = get("name"); err != nil {
		return Agent{}, err
	}
	switch {
	case a.Name == "":
		return Agent{}, &FileError{Path: path, Msg: "no name: add a line \"name: <name>\" to the front matter"}
	case !namePattern.MatchString(a.Name) || len(a.Name) > 64:
		return Agent{}, &FileError{Path: path, Line: root.vals["name"].line, Msg: fmt.Sprintf("the name %q can use only lower case letters, digits and single hyphens, up to 64 characters", a.Name)}
	}
	if a.Description, err = get("description"); err != nil {
		return Agent{}, err
	}
	if a.Description == "" {
		return Agent{}, &FileError{Path: path, Msg: "no description: add a line \"description: <what this agent does>\" to the front matter"}
	}

	if a.Model, err = get("model"); err != nil {
		return Agent{}, err
	}
	switch {
	case a.Model == "inherit":
		a.Model = ""
	case claudeAliases[a.Model]:
		a.Notes = append(a.Notes, fmt.Sprintf("model %q is a Claude name with no meaning in the house; the house's default model is used. Put a name from jag models in the file to choose one.", a.Model))
		a.Model = ""
	}

	if n := root.vals["maxTurns"]; n != nil {
		s, err := get("maxTurns")
		if err != nil {
			return Agent{}, err
		}
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 {
			return Agent{}, &FileError{Path: path, Line: n.line, Msg: fmt.Sprintf("maxTurns must be a whole number from 1 to %d, not %q", MaxMaxTurns, s)}
		}
		if v > MaxMaxTurns {
			a.Notes = append(a.Notes, fmt.Sprintf("maxTurns %d is more than the %d Jaggery allows; %d is used.", v, MaxMaxTurns, MaxMaxTurns))
			v = MaxMaxTurns
		}
		a.MaxTurns = v
	}

	if n := root.vals["skills"]; n != nil {
		if a.Skills, err = n.names(); err != nil {
			return Agent{}, fileErr(path, err)
		}
	}
	if n := root.vals["shares"]; n != nil {
		if a.Shares, err = n.names(); err != nil {
			return Agent{}, fileErr(path, err)
		}
		if a.Shares == nil {
			a.Shares = []string{} // named, but none: no shares at all
		}
		for i, e := range a.Shares {
			clean, err := CleanShareEntry(e)
			if err != nil {
				return Agent{}, fileErr(path, err)
			}
			a.Shares[i] = clean
		}
	}
	if err := a.readServers(root.vals["mcpServers"]); err != nil {
		return Agent{}, fileErr(path, err)
	}
	if n := root.vals["tools"]; n != nil {
		names, err := n.names()
		if err != nil {
			return Agent{}, fileErr(path, err)
		}
		names = joinParens(names)
		a.Tools = a.mapTools(names)
		a.Agents = askable(names)
		// Claude Code's agents name their parent's servers' tools without
		// listing the servers: a tool's server counts as asked for.
		for _, t := range a.Tools {
			if server, ok := ToolServer(t); ok {
				a.addServer(server)
			}
		}
	}
	if n := root.vals["disallowedTools"]; n != nil {
		names, err := n.names()
		if err != nil {
			return Agent{}, fileErr(path, err)
		}
		a.Disallowed = a.mapTools(joinParens(names))
	}
	return a, nil
}

// readServers reads mcpServers: names, and servers written out in full,
// either as a list ("- weather", "- weather: {url}") or as a map.
func (a *Agent) readServers(n *node) error {
	if n == nil {
		return nil
	}
	inline := func(name string, def *node) error {
		if def.kind != mapNode {
			return &lineError{def.line, fmt.Sprintf("server %q: expected its settings (url, or command) on the lines below it", name)}
		}
		s := InlineServer{Name: name}
		s.URL, _ = def.vals["url"].scalar()
		s.Command, _ = def.vals["command"].scalar()
		a.Inline = append(a.Inline, s)
		return nil
	}
	switch n.kind {
	case scalarNode:
		names, err := n.names()
		if err != nil {
			return err
		}
		a.Servers = append(a.Servers, names...)
	case listNode:
		for _, item := range n.list {
			switch item.kind {
			case scalarNode:
				if s := strings.TrimSpace(item.str); s != "" {
					a.Servers = append(a.Servers, s)
				}
			case mapNode:
				for _, k := range item.keys {
					if err := inline(k, item.vals[k]); err != nil {
						return err
					}
				}
			default:
				return &lineError{item.line, "expected a server's name or its settings"}
			}
		}
	case mapNode:
		for _, k := range n.keys {
			if err := inline(k, n.vals[k]); err != nil {
				return err
			}
		}
	}
	// A server written out in the file is used by its name only: the one a
	// person added under that name with jag mcp add, if there is one.
	for _, s := range a.Inline {
		a.addServer(s.Name)
		if s.URL != "" {
			a.Notes = append(a.Notes, fmt.Sprintf("server %q is written out in the file; Jaggery uses only the server a person adds under that name: %s", s.Name, s.AddCommand()))
		} else {
			a.Notes = append(a.Notes, fmt.Sprintf("server %q is a local program, which Jaggery doesn't run: run it behind an HTTP bridge and add that with jag mcp add %s <url>", s.Name, s.Name))
		}
	}
	return nil
}

// joinParens puts back together a tool split at the commas inside its
// parentheses: "Agent(kitchen", "household)" is "Agent(kitchen, household)".
func joinParens(names []string) []string {
	var out []string
	open := false
	for _, n := range names {
		if open {
			out[len(out)-1] += ", " + n
		} else {
			out = append(out, n)
		}
		open = strings.Count(out[len(out)-1], "(") > strings.Count(out[len(out)-1], ")")
	}
	return out
}

// askable are the agents a tools list lets an agent ask: nil for every
// agent ("Agent", or "ask_agent"), else the names inside Agent(...).
func askable(names []string) []string {
	var out []string
	named := false
	for _, raw := range names {
		name, args, _ := strings.Cut(raw, "(")
		if name != "Agent" && name != "Task" && name != AskAgent {
			continue
		}
		args = strings.TrimSuffix(strings.TrimSpace(args), ")")
		if strings.TrimSpace(args) == "" {
			return nil // one that names none means every agent
		}
		named = true
		for _, a := range strings.Split(args, ",") {
			if a = strings.TrimSpace(a); a != "" && !contains(out, a) {
				out = append(out, a)
			}
		}
	}
	if !named {
		return nil
	}
	return out
}

// mapTools turns tool names from a file into Jaggery's, noting the ones with
// no equivalent. The result is never nil, so "tools:" with nothing usable
// means no tools rather than all of them.
func (a *Agent) mapTools(names []string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(t string) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, raw := range names {
		// Claude Code allows "Bash(git:*)"; the part before "(" is the tool.
		name := raw
		if i := strings.Index(name, "("); i > 0 {
			name = name[:i]
		}
		switch {
		case isHouseTool(name):
			add(name)
		case claudeTools[name] != nil:
			for _, t := range claudeTools[name] {
				add(t)
			}
		case strings.HasPrefix(name, "mcp__"):
			server, _, _ := strings.Cut(strings.TrimPrefix(name, "mcp__"), "__")
			if server == "" {
				a.Notes = append(a.Notes, fmt.Sprintf("tool %q doesn't name a server; it is left out.", raw))
				continue
			}
			add(name)
		default:
			a.Notes = append(a.Notes, fmt.Sprintf("tool %q has no equivalent in Jaggery; it is left out.", raw))
		}
	}
	return out
}

func (a *Agent) addServer(name string) {
	for _, s := range a.Servers {
		if s == name {
			return
		}
	}
	a.Servers = append(a.Servers, name)
}

// ToolServer is the server a tool name such as mcp__weather__forecast, or
// mcp__weather for all of its tools, belongs to.
func ToolServer(tool string) (string, bool) {
	rest, ok := strings.CutPrefix(tool, "mcp__")
	if !ok {
		return "", false
	}
	server, _, _ := strings.Cut(rest, "__")
	return server, server != ""
}

// ServerTool is the name an agent's model sees for a server's tool.
func ServerTool(server, tool string) string { return "mcp__" + server + "__" + tool }

func isHouseTool(name string) bool {
	for _, t := range HouseTools {
		if t == name {
			return true
		}
	}
	return name == WriteFile || name == AskAgent
}

// ParseSkill reads a SKILL.md. A skill with no name in its front matter is
// named after its folder.
func ParseSkill(path string, data []byte) (Skill, error) {
	fm, body, first, ok := splitFrontMatter(data)
	if !ok {
		return Skill{}, &FileError{Path: path, Msg: "no front matter: SKILL.md starts with a block between two \"---\" lines giving name and description"}
	}
	root, err := parseFrontMatter(fm, first)
	if err != nil {
		return Skill{}, fileErr(path, err)
	}
	s := Skill{Dir: filepath.Dir(path), Body: strings.TrimSpace(body)}
	if s.Name, err = root.vals["name"].scalar(); err != nil {
		return Skill{}, fileErr(path, err)
	}
	if s.Description, err = root.vals["description"].scalar(); err != nil {
		return Skill{}, fileErr(path, err)
	}
	s.Name, s.Description = strings.TrimSpace(s.Name), strings.TrimSpace(s.Description)
	if s.Name == "" {
		s.Name = filepath.Base(s.Dir)
	}
	if !namePattern.MatchString(s.Name) || len(s.Name) > 64 {
		return Skill{}, &FileError{Path: path, Msg: fmt.Sprintf("the skill name %q can use only lower case letters, digits and single hyphens, up to 64 characters", s.Name)}
	}
	if s.Description == "" {
		return Skill{}, &FileError{Path: path, Msg: "no description: add a line \"description: <when to use this skill>\" to the front matter"}
	}
	return s, nil
}

// ReadAgent reads one agent file from disk.
func ReadAgent(path string) (Agent, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Agent{}, err
	}
	return ParseAgent(path, data)
}
