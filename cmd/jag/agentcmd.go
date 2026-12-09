package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/identity"
	"github.com/jaggery-dev/jaggery/internal/mcpservers"
	"github.com/jaggery-dev/jaggery/internal/router"
	"github.com/jaggery-dev/jaggery/internal/shares"
)

const agentHelp = `usage: jag agent                  agents on ai.local, house-wide
       jag agent add <path>       offer the agents in a file or folder on this machine
       jag agent remove <name>    stop offering an agent (its files are untouched)
       jag agent log [day]        this machine's agents' calls to MCP servers

An agent is a model with instructions and skills, written as a Claude Code
agent file (agents/<name>.md) with Agent Skills folders
(skills/<name>/SKILL.md). The path is one agent file, a folder holding agents/
and skills/ (a Claude Code plugin), or a folder holding .claude/.

Apps use an agent as the model agent/<name> on http://ai.local/v1, from any
machine in the house. Its files are read for every request, so edits apply at
once. An agent can read the house's shared folders, and fetch a skill too long
to go in whole, with a model that can call tools. The tools it may use are
fixed by jag agent add: an edit can narrow them, not add to them. It uses MCP
servers added on this machine with jag mcp add, when its file names them.

jag agent log [day] shows this machine's agents' calls to MCP servers.

Agents are added and removed only on the machine that holds their files.
`

func agentCmd(args []string) error {
	if len(args) == 0 || args[0] == "list" || args[0] == "ls" {
		if len(args) > 1 {
			return usagef("usage: jag agent list")
		}
		return listAgents()
	}
	if isHelpFlag(args[0]) {
		fmt.Print(agentHelp)
		return nil
	}
	if args[0] == "log" {
		return agentLog(args[1:])
	}
	if jsonOutput {
		return errJSONNotHere("jag agent " + args[0])
	}
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	switch args[0] {
	case "add":
		if len(args) != 2 {
			return usagef("usage: jag agent add <path>")
		}
		p, recs, err := agents.Add(dir, args[1], time.Now())
		if err != nil {
			return err
		}
		snap := loadHouse()
		for i, a := range p.Agents {
			if i > 0 {
				fmt.Println()
			}
			printAdded(dir, snap, p, a, recs[i])
		}
		for _, s := range p.Servers {
			if cmd := s.AddCommand(); cmd != "" {
				fmt.Printf("\nthe folder's .mcp.json names the server %q; Jaggery uses only servers a person adds: %s\n", s.Name, cmd)
			} else {
				fmt.Printf("\nthe folder's .mcp.json names the server %q, a local program, which Jaggery doesn't run\n", s.Name)
			}
		}
		return nil
	case "remove", "rm":
		if len(args) != 2 {
			return usagef("usage: jag agent remove <name>")
		}
		if err := agents.Remove(dir, args[1]); err != nil {
			return err
		}
		fmt.Printf("stopped offering agent/%s; its files are untouched\n", args[1])
		return nil
	}
	return usagef("unknown agent command %q\n\n%s", args[0], agentHelp)
}

// printAdded says what an added agent is and what it will use.
func printAdded(dir string, snap house.Snapshot, p agents.Pack, a agents.Agent, r agents.Record) {
	fmt.Printf("added agent/%s from %s\n", a.Name, a.Path)
	fmt.Printf("  %s\n", a.Description)
	if a.Model == "" {
		fmt.Println("  model      the house's default")
	} else {
		fmt.Printf("  model      %s\n", a.Model)
		// With no house seen yet (jag up hasn't run), there's nothing to check.
		if snap.Self.MachineID != "" && !houseHasModel(snap, a.Model) {
			fmt.Printf("             no machine in the house offers %s now; requests fail until one does\n", a.Model)
		}
	}
	if len(a.Skills) > 0 {
		fmt.Printf("  skills     %s\n", strings.Join(a.Skills, ", "))
		cur := agents.Current{Record: r, Agent: a}
		for _, s := range a.Skills {
			cur.Skills = append(cur.Skills, p.Skills[s])
		}
		pr := cur.Instructions(slices.Contains(cur.Tools(), agents.UseSkill))
		if len(pr.Fetched) > 0 {
			fmt.Printf("             too long to go in whole, so the model fetches them with use_skill: %s\n", strings.Join(pr.Fetched, ", "))
			fmt.Printf("             (a model that can't call tools goes without them)\n")
		}
		if len(pr.Left) > 0 {
			fmt.Printf("             too long to fit with the rest, so left out: %s\n", strings.Join(pr.Left, ", "))
		}
	}
	cur := agents.Current{Record: r, Agent: a}
	provider, hosted := hostedProvider(a.Model)
	shareNames, allShares := cur.Shares()
	t := slices.DeleteFunc(cur.Tools(), func(n string) bool { return n == agents.UseSkill || n == agents.WriteFile || n == agents.AskAgent })
	switch {
	case len(t) == 0 && len(shareNames) > 0:
		fmt.Printf("  shares     %s, but its tools don't include Read or Grep, so it can't read them\n", strings.Join(shareNames, ", "))
	case len(t) == 0:
	case allShares && hosted:
		fmt.Printf("  shares     none: %s is a hosted model, so it reads only shares its file names (shares: recipes)\n", a.Model)
	case allShares:
		fmt.Printf("  tools      %s, on the house's shared folders, read-only\n", strings.Join(t, ", "))
		fmt.Printf("             (for models in the house that can call tools, with at least an 8k context)\n")
	case len(shareNames) == 0:
		fmt.Println("  shares     none (its file says shares: with no names)")
	default:
		fmt.Printf("  shares     %s, read-only, with %s\n", strings.Join(shareNames, ", "), strings.Join(t, ", "))
		if hosted {
			fmt.Printf("             files it reads from these go to %s, outside the house; jag outbound shows each request\n", provider)
		}
		if snap.Self.MachineID != "" {
			have := map[string]bool{}
			for _, h := range houseShares(dir, snap) {
				have[h.Name] = true
			}
			for _, e := range shareNames {
				if s, _ := agents.SplitShare(e); !have[s] {
					fmt.Printf("             no share named %s in the house yet: share it with jag share add <folder> --name %s\n", s, s)
				}
			}
		}
	}
	if cur.Writes() {
		fmt.Printf("  writes     %s, with write_file (Write and Edit); never deletes\n", strings.Join(shareNames, ", "))
		fmt.Println("             old versions are kept 30 days: jag files versions <share> <path>, and jag files restore to undo")
		writable := map[string]bool{}
		for _, h := range houseShares(dir, snap) {
			writable[h.Name] = h.Writable
		}
		seen := map[string]bool{}
		for _, e := range shareNames {
			s, _ := agents.SplitShare(e)
			if w, known := writable[s]; known && !w && !seen[s] {
				seen[s] = true
				fmt.Printf("             %s is read-only, so its writes are refused; a person can lend it again with --writable\n", s)
			}
		}
	}
	if names, all, ok := cur.Asks(); ok {
		switch {
		case all && hosted:
			fmt.Printf("  agents     none: %s is a hosted model, so it asks only agents its file names (tools: Agent(kitchen))\n", a.Model)
		case all:
			fmt.Println("  agents     may ask any agent in the house, with ask_agent (Agent); each runs with only what it may reach itself")
		default:
			fmt.Printf("  agents     may ask %s, with ask_agent (Agent); each runs with only what it may reach itself\n", strings.Join(names, ", "))
			if hosted {
				fmt.Printf("             what they answer goes to %s, outside the house; jag outbound shows each request\n", provider)
			}
		}
	}
	for _, s := range cur.Info(mcpservers.Offered(dir)).Servers {
		switch {
		case s.Missing:
			fmt.Printf("  server     %s isn't added on this machine: add it with jag mcp add %s <url>\n", s.Name, s.Name)
		case len(s.Tools) == 0:
			fmt.Printf("  server     %s: none of its tools offered (jag mcp shows them)\n", s.Name)
		default:
			fmt.Printf("  server     %s: %s\n", s.Name, strings.Join(s.Tools, ", "))
		}
	}
	if len(a.Unused) > 0 {
		fmt.Printf("  not read here: %s\n", strings.Join(a.Unused, ", "))
	}
	for _, n := range a.Notes {
		fmt.Printf("  note: %s\n", n)
	}
	if s, ok := writableShareHolding(dir, a.Path); ok {
		fmt.Printf("  warning: %s is in the writable share %q, so models and agents can change these instructions. Share it read-only if only people should.\n", filepath.Base(a.Path), s)
	}
	fmt.Printf("apps reach it as the model agent/%s on http://ai.local/v1\n", a.Name)
}

// agentInfos is what this machine tells the house about its agents.
func agentInfos(dir string) []agents.Info {
	var out []agents.Info
	for _, i := range agents.Infos(dir, mcpservers.Offered(dir)) {
		out = append(out, readsShares(i))
	}
	return out
}

// readsShares drops the shares' tools from what an agent can use when it
// can read no share: its file names none and its model is hosted, or its
// file says shares: with no names.
func readsShares(i agents.Info) agents.Info {
	_, hosted := hostedProvider(i.Model)
	if (i.Shares == nil && hosted) || (i.Shares != nil && len(i.Shares) == 0) {
		i.Tools = slices.DeleteFunc(slices.Clone(i.Tools), func(t string) bool { return t != agents.UseSkill })
	}
	return i
}

// houseHasModel says whether a model on ai.local, or an allowed hosted
// model, has the name.
func houseHasModel(snap house.Snapshot, model string) bool {
	if _, ok := hostedProvider(model); ok {
		return true
	}
	for _, m := range append(router.MergedModels(snap.All()), hostedModels()...) {
		if m.ID == model {
			return true
		}
	}
	return false
}

// writableShareHolding names the writable share a file is in, if any.
func writableShareHolding(dir, file string) (string, bool) {
	list, err := shares.Load(dir)
	if err != nil {
		return "", false
	}
	for _, s := range list {
		if !s.Writable {
			continue
		}
		if rel, err := filepath.Rel(s.Path, file); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return s.Name, true
		}
	}
	return "", false
}

// agentJSON is one agent in jag agent --json. Paths and problems are set
// only for this machine's agents: the rest of the house never sees them.
type agentJSON struct {
	Name        string   `json:"name"`
	Machine     string   `json:"machine"`
	Self        bool     `json:"self,omitempty"`
	Description string   `json:"description,omitempty"`
	Model       string   `json:"model,omitempty"`
	Path        string   `json:"path,omitempty"`
	File        string   `json:"file,omitempty"`
	Problem     string   `json:"problem,omitempty"`
	AsksForMore []string `json:"asks_for_more,omitempty"`
	// Skills, Tools and Servers are what it can use now, as on the page.
	Skills  []string            `json:"skills,omitempty"`
	Tools   []string            `json:"tools,omitempty"`
	Servers []agents.ServerInfo `json:"servers,omitempty"`
	Shares  []string            `json:"shares,omitempty"`
	Online  bool                `json:"online"`
}

func listAgents() error {
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	recs, err := agents.LoadRecords(dir)
	if err != nil {
		return err
	}
	snap := loadHouse()
	offered := mcpservers.Offered(dir)
	var out []agentJSON
	for _, r := range recs {
		a := agentJSON{Name: r.Name, Machine: snap.Self.Name, Self: true, Path: r.Path, File: r.File, Online: true}
		cur, err := agents.Open(r)
		if err != nil {
			a.Problem = err.Error()
		} else {
			i := readsShares(cur.Info(offered))
			a.Description, a.Model, a.AsksForMore = i.Description, i.Model, i.AsksForMore
			a.Skills, a.Tools, a.Servers, a.Shares = i.Skills, i.Tools, i.Servers, i.Shares
		}
		out = append(out, a)
	}
	for _, m := range snap.Peers {
		for _, i := range m.Inventory.Agents {
			out = append(out, agentJSON{Name: i.Name, Machine: m.Name, Description: i.Description, Model: i.Model,
				AsksForMore: i.AsksForMore, Skills: i.Skills, Tools: i.Tools, Servers: i.Servers, Shares: i.Shares, Online: m.Reachable && !m.Incompatible})
		}
	}
	if jsonOutput {
		if out == nil {
			out = []agentJSON{}
		}
		return emitJSON(map[string]any{"agents": out})
	}

	fmt.Println("on this machine:")
	if len(recs) == 0 {
		fmt.Println("  no agents (jag agent add <path>)")
	}
	others := 0
	for _, a := range out {
		if !a.Self {
			if others == 0 {
				fmt.Println("\nelsewhere in the house:")
			}
			others++
			state := ""
			if !a.Online {
				state = "  (offline)"
			}
			fmt.Printf("  agent/%-16s on %s%s\n", a.Name, a.Machine, state)
			continue
		}
		model := a.Model
		if model == "" {
			model = "default model"
		}
		fmt.Printf("  agent/%-16s %-20s %s\n", a.Name, model, a.File)
		if a.Problem != "" {
			fmt.Printf("    can't be used: %s\n", a.Problem)
		}
		for _, s := range a.Servers {
			if s.Missing {
				fmt.Printf("    it names the server %s, which isn't added here: add it with jag mcp add %s <url>\n", s.Name, s.Name)
			}
		}
		if len(a.AsksForMore) > 0 {
			fmt.Printf("    its file asks for more than was added (%s); to allow it, run jag agent add %s\n", strings.Join(a.AsksForMore, ", "), a.Path)
		}
	}
	return nil
}
