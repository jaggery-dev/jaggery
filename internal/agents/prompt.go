package agents

import (
	"strings"
)

// SkillChars caps the skills put into an agent's instructions: about 2,000
// tokens at four characters a token (tech-specs/house-agents.md). Skills go
// in whole, in the order the agent file names them, while they fit.
const SkillChars = 8000

// UseSkill is the tool an agent fetches a skill with, when the skill is too
// long to go into its instructions whole. The agent's machine answers it.
const UseSkill = "use_skill"

// Prompt is the system message an agent adds before the app's messages.
type Prompt struct {
	Text string
	// Fetched are skills listed by name and description only, for the model
	// to fetch with use_skill.
	Fetched []string
	// Left are skills that are in neither: too long, and the model can't
	// fetch them.
	Left []string
}

// Instructions is the agent's instructions, then the skills that fit whole.
// With fetch, the skills that don't fit are listed by name and description
// for use_skill; without it, they are left out.
func (c Current) Instructions(fetch bool) Prompt {
	var p Prompt
	var b strings.Builder
	b.WriteString(c.Agent.Instructions)
	used := 0
	var fit, rest []Skill
	for _, s := range c.Skills {
		n := len(s.Name) + len(s.Description) + len(s.Body) + 16
		if used+n > SkillChars {
			rest = append(rest, s)
			continue
		}
		used += n
		fit = append(fit, s)
	}
	section := func(title string) {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(title)
	}
	if len(fit) > 0 {
		section("# Skills\n\nFollow a skill when the request fits its description.")
		for _, s := range fit {
			b.WriteString("\n\n## ")
			b.WriteString(s.Name)
			b.WriteString("\n\n")
			b.WriteString(s.Description)
			if s.Body != "" {
				b.WriteString("\n\n")
				b.WriteString(s.Body)
			}
		}
	}
	if len(rest) > 0 && fetch {
		section("# More skills\n\nWhen the request fits one of these, fetch its instructions with use_skill, then follow them.\n")
		for _, s := range rest {
			b.WriteString("\n- ")
			b.WriteString(s.Name)
			b.WriteString(": ")
			b.WriteString(s.Description)
			p.Fetched = append(p.Fetched, s.Name)
		}
	} else {
		for _, s := range rest {
			p.Left = append(p.Left, s.Name)
		}
	}
	p.Text = b.String()
	return p
}

// FindSkill is one of the agent's skills, by name, ignoring case.
func (c Current) FindSkill(name string) (Skill, bool) {
	for _, s := range c.Skills {
		if strings.EqualFold(s.Name, strings.TrimSpace(name)) {
			return s, true
		}
	}
	return Skill{}, false
}

// Tools are the house tools (HouseTools) the agent may be offered now: what
// was recorded when it was added (nil: all of them), narrowed by the tools
// its file lists today, less its disallowedTools. A file can narrow what was
// recorded, never widen it.
func (c Current) Tools() []string {
	var out []string
	for _, t := range HouseTools {
		if c.Record.Tools != nil && !contains(c.Record.Tools, t) {
			continue
		}
		if c.Agent.Tools != nil && !contains(c.Agent.Tools, t) {
			continue
		}
		if contains(c.Agent.Disallowed, t) {
			continue
		}
		out = append(out, t)
	}
	if c.Writes() {
		out = append(out, WriteFile)
	}
	if _, _, ok := c.Asks(); ok {
		out = append(out, AskAgent)
	}
	return out
}

// Asks says whether the agent may ask other agents, and which: its tools
// name ask_agent (Agent in Claude Code's names) now and named it when it was
// added. all: every agent in the house; otherwise the agents its file names
// now that were named when it was added.
func (c Current) Asks() (names []string, all, ok bool) {
	if !contains(c.Record.Tools, AskAgent) || !contains(c.Agent.Tools, AskAgent) || contains(c.Agent.Disallowed, AskAgent) {
		return nil, false, false
	}
	switch {
	case c.Record.Agents == nil && c.Agent.Agents == nil:
		return nil, true, true
	case c.Record.Agents == nil:
		return c.Agent.Agents, false, true
	case c.Agent.Agents == nil:
		return c.Record.Agents, false, true // asks for more: what was added
	}
	names = []string{}
	for _, n := range c.Agent.Agents {
		if contains(c.Record.Agents, n) {
			names = append(names, n)
		}
	}
	return names, false, true
}

// Writes says whether the agent may write: its tools name write_file now
// and named it when it was added, and its file names the shares it may
// write to.
func (c Current) Writes() bool {
	if c.Record.Tools == nil || c.Agent.Tools == nil {
		return false
	}
	if !contains(c.Record.Tools, WriteFile) || !contains(c.Agent.Tools, WriteFile) || contains(c.Agent.Disallowed, WriteFile) {
		return false
	}
	names, all := c.Shares()
	return !all && len(names) > 0
}

// ServerTools are the MCP servers' tools the agent may be offered now, as
// mcp__<server>__<tool>. offered is, per server added on this machine, the
// tools jag mcp offers agents. A server counts when the file names it now
// and named it when it was added; its tools are then narrowed as Tools are.
// "mcp__weather" in a tools list stands for all of weather's tools.
func (c Current) ServerTools(offered map[string][]string) []string {
	var out []string
	for _, server := range c.Agent.Servers {
		if !contains(c.Record.Servers, server) {
			continue
		}
		for _, tool := range offered[server] {
			full := ServerTool(server, tool)
			names := func(list []string) bool { return contains(list, full) || contains(list, "mcp__"+server) }
			if c.Record.Tools != nil && !names(c.Record.Tools) {
				continue
			}
			if c.Agent.Tools != nil && !names(c.Agent.Tools) {
				continue
			}
			if names(c.Agent.Disallowed) {
				continue
			}
			out = append(out, full)
		}
	}
	return out
}

// Shares are the shared folders the agent may read, as shares entries (a
// share, or a file or folder in one). all: its file names none, so a model
// in the house may read every share, and a hosted model none. Otherwise
// they are the entries its file names now that what was added covers; a
// hosted model reads only these, as a person chose them for it.
func (c Current) Shares() (names []string, all bool) {
	if c.Agent.Shares == nil {
		return nil, true
	}
	names = []string{}
	for _, s := range c.Agent.Shares {
		if coversShare(c.Record.Shares, s) {
			names = append(names, s)
		}
	}
	return names, false
}
