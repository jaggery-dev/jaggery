package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// File is the agents' file in the state directory: the agents a person
// added on this machine, and what each may reach.
const File = "agents.json"

// Record is one agent added with jag agent add. The agent file is read again
// for every request, so edits to the instructions and skills apply at once;
// Servers and Tools are what the file asked for when it was added, the most
// it can reach until it is added again.
type Record struct {
	Name string `json:"name"`
	// Path is what was added, a file or a folder; File is the agent's file.
	Path string `json:"path"`
	File string `json:"file"`
	// Servers are MCP servers the file named. Tools are the tools it named,
	// in Jaggery's names; nil means it named none, so it may have all of
	// them.
	Servers []string `json:"servers,omitempty"`
	Tools   []string `json:"tools"`
	// Shares are the shared folders it named; nil means it named none.
	Shares []string `json:"shares,omitempty"`
	// Agents are the agents it named in Agent(...); nil means every agent,
	// when its tools have ask_agent.
	Agents  []string  `json:"agents,omitempty"`
	AddedAt time.Time `json:"added_at"`
}

// Info is what the rest of the house learns about an agent: enough to list
// it and send it requests, not where its files are.
type Info struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Model       string `json:"model,omitempty"`
	// Skills, Tools and Servers are what it can use now, for the page.
	// Tools are Jaggery's own (the shares' and use_skill).
	Skills  []string     `json:"skills,omitempty"`
	Tools   []string     `json:"tools,omitempty"`
	Servers []ServerInfo `json:"servers,omitempty"`
	// Shares are the shared folders it may read, when its file names
	// them; none named means every share, for a model in the house.
	Shares []string `json:"shares,omitempty"`
	// AsksForMore is Current.AsksForMore: what its file asks for beyond
	// what was added.
	AsksForMore []string `json:"asks_for_more,omitempty"`
	// PromptChars is how long the instructions and skills it puts before an
	// app's messages are, at most, so an app can leave room for them.
	PromptChars int `json:"prompt_chars,omitempty"`
}

// ServerInfo is one MCP server an agent names, and the tools of it the
// agent is offered. Missing: no server by that name is added on the
// agent's machine.
type ServerInfo struct {
	Name    string   `json:"name"`
	Tools   []string `json:"tools,omitempty"`
	Missing bool     `json:"missing,omitempty"`
}

type file struct {
	Agents []Record `json:"agents"`
}

// ErrNotFound: no agent by that name on this machine.
var ErrNotFound = errors.New("no such agent")

// LoadRecords reads this machine's agents, sorted by name; none when the
// file is missing.
func LoadRecords(dir string) ([]Record, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("reading %s: %w", File, err)
	}
	sort.Slice(f.Agents, func(i, j int) bool { return f.Agents[i].Name < f.Agents[j].Name })
	return f.Agents, nil
}

func saveRecords(dir string, list []Record) error {
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	b, err := json.MarshalIndent(file{Agents: list}, "", "  ")
	if err != nil {
		return err
	}
	// The state folder may not exist yet: jag up makes it, but a person can
	// add this first.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, File+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, File))
}

// Add reads the agents at path and records them. Adding the same path again
// records what its files ask for now; an agent with the name of one added
// from somewhere else is refused.
func Add(dir, path string, now time.Time) (Pack, []Record, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Pack{}, nil, err
	}
	p, err := Load(abs)
	if err != nil {
		return Pack{}, nil, err
	}
	list, err := LoadRecords(dir)
	if err != nil {
		return Pack{}, nil, err
	}
	byName := map[string]int{}
	for i, r := range list {
		byName[r.Name] = i
	}
	var added []Record
	for _, a := range p.Agents {
		r := Record{Name: a.Name, Path: abs, File: a.Path, Servers: a.Servers, Tools: a.Tools, Shares: a.Shares, Agents: a.Agents, AddedAt: now.UTC()}
		if i, ok := byName[a.Name]; ok {
			if list[i].Path != abs {
				return Pack{}, nil, fmt.Errorf("an agent named %q is already added from %s: remove it first with jag agent remove %s", a.Name, list[i].Path, a.Name)
			}
			list[i] = r
		} else {
			byName[a.Name] = len(list)
			list = append(list, r)
		}
		added = append(added, r)
	}
	if err := saveRecords(dir, list); err != nil {
		return Pack{}, nil, err
	}
	return p, added, nil
}

// Remove forgets an agent. Its files are untouched.
func Remove(dir, name string) error {
	list, err := LoadRecords(dir)
	if err != nil {
		return err
	}
	for i, r := range list {
		if r.Name == name {
			return saveRecords(dir, append(list[:i], list[i+1:]...))
		}
	}
	return fmt.Errorf("%w %q on this machine (jag agent list shows them)", ErrNotFound, name)
}

// Find returns the record for name.
func Find(dir, name string) (Record, bool) {
	list, err := LoadRecords(dir)
	if err != nil {
		return Record{}, false
	}
	for _, r := range list {
		if r.Name == name {
			return r, true
		}
	}
	return Record{}, false
}

// Current is an added agent as its files are now.
type Current struct {
	Record Record
	Agent  Agent
	Skills []Skill // the skills it names, in its order
	// AsksForMore lists servers and tools the file names now that it didn't
	// when it was added; they are not used until it is added again.
	AsksForMore []string
}

// Open reads an added agent's files as they are now. The agent must still
// be in its file under the same name.
func Open(r Record) (Current, error) {
	p, err := Load(r.File)
	if err != nil {
		return Current{}, err
	}
	var a *Agent
	for i := range p.Agents {
		if p.Agents[i].Name == r.Name {
			a = &p.Agents[i]
		}
	}
	if a == nil {
		return Current{}, fmt.Errorf("%s no longer names the agent %q: put the name back, or run jag agent remove %s", r.File, r.Name, r.Name)
	}
	c := Current{Record: r, Agent: *a}
	for _, name := range a.Skills {
		c.Skills = append(c.Skills, p.Skills[name])
	}
	c.AsksForMore = moreThan(r, *a)
	return c, nil
}

// moreThan lists what a asks for beyond what r recorded.
func moreThan(r Record, a Agent) []string {
	var more []string
	for _, s := range a.Servers {
		if !contains(r.Servers, s) {
			more = append(more, "server "+s)
		}
	}
	for _, s := range a.Shares {
		if !coversShare(r.Shares, s) {
			more = append(more, "share "+s)
		}
	}
	if contains(a.Tools, AskAgent) && contains(r.Tools, AskAgent) {
		switch {
		case r.Agents != nil && a.Agents == nil:
			more = append(more, "every agent (the file no longer names the agents it asks)")
		case r.Agents != nil:
			for _, n := range a.Agents {
				if !contains(r.Agents, n) {
					more = append(more, "agent "+n)
				}
			}
		}
	}
	if r.Tools != nil {
		if a.Tools == nil {
			more = append(more, "every tool (the file no longer lists its tools)")
		}
		for _, t := range a.Tools {
			if !contains(r.Tools, t) {
				more = append(more, "tool "+t)
			}
		}
	}
	return more
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Infos is what this machine tells the house about its agents, with
// offered from mcpservers.Offered. An agent whose files can't be read now is
// left out, so the house isn't offered an agent that would fail.
func Infos(dir string, offered map[string][]string) []Info {
	list, err := LoadRecords(dir)
	if err != nil {
		return nil
	}
	var out []Info
	for _, r := range list {
		c, err := Open(r)
		if err != nil {
			continue
		}
		out = append(out, c.Info(offered))
	}
	return out
}

// Info is what the house learns about the agent. offered is, per server
// added on this machine, the tools agents may be offered.
func (c Current) Info(offered map[string][]string) Info {
	i := Info{Name: c.Agent.Name, Description: c.Agent.Description, Model: c.Agent.Model,
		Skills: c.Agent.Skills, Tools: c.Tools(), AsksForMore: c.AsksForMore,
		PromptChars: utf8.RuneCountInString(c.Instructions(true).Text)}
	if names, all := c.Shares(); !all {
		i.Shares = names
	}
	byServer := map[string][]string{}
	for _, t := range c.ServerTools(offered) {
		s, _ := ToolServer(t)
		byServer[s] = append(byServer[s], strings.TrimPrefix(t, "mcp__"+s+"__"))
	}
	for _, s := range c.Agent.Servers {
		if !contains(c.Record.Servers, s) {
			continue // in AsksForMore
		}
		_, added := offered[s]
		i.Servers = append(i.Servers, ServerInfo{Name: s, Tools: byServer[s], Missing: !added})
	}
	return i
}
