package main

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jaggery-dev/jaggery/internal/activity"
	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/identity"
	"github.com/jaggery-dev/jaggery/internal/mcpservers"
	"github.com/jaggery-dev/jaggery/internal/version"
)

const mcpHelp = `usage: jag mcp                                  MCP servers this machine's agents can use
       jag mcp add <name> <url> [--header 'Name: value']...
                                              add a server and keep its tool list
       jag mcp remove <name>                  forget a server and its headers

An MCP server gives agents tools: the weather, a calendar, a home's lights.
Jaggery reaches servers over HTTP only; it doesn't run programs.

jag mcp add lists the server's tools and keeps that list. Agents are offered
only the tools the server marks read-only, and only tools on that list: a tool
the server adds later isn't offered. Headers, such as an API key, are kept in a
file readable only by you, and sent only to that server.

An agent uses a server when its file names it (mcpServers: weather, or a tool
such as mcp__weather__forecast) and it was added with jag agent add on this
machine. jag agent log shows each call.
`

func mcpCmd(args []string) error {
	if len(args) > 0 && isHelpFlag(args[0]) {
		fmt.Print(mcpHelp)
		return nil
	}
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "list" || args[0] == "ls" {
		if len(args) > 1 {
			return usagef("usage: jag mcp list")
		}
		return listMCP(dir)
	}
	if jsonOutput {
		return errJSONNotHere("jag mcp " + args[0])
	}
	switch args[0] {
	case "add":
		return addMCP(dir, args[1:])
	case "remove", "rm":
		if len(args) != 2 {
			return usagef("usage: jag mcp remove <name>")
		}
		if err := mcpservers.Remove(dir, args[1]); err != nil {
			return err
		}
		fmt.Printf("removed %s; agents that name it go without its tools\n", args[1])
		return nil
	}
	return usagef("unknown command jag mcp %s: jag mcp --help lists them", args[0])
}

func addMCP(dir string, args []string) error {
	var pos, headers []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--header" && i+1 < len(args):
			headers = append(headers, args[i+1])
			i++
		case strings.HasPrefix(args[i], "--header="):
			headers = append(headers, strings.TrimPrefix(args[i], "--header="))
		case strings.HasPrefix(args[i], "-"):
			return usagef("unknown flag %s: usage: jag mcp add <name> <url> [--header 'Name: value']", args[i])
		default:
			pos = append(pos, args[i])
		}
	}
	if len(pos) != 2 {
		return usagef("usage: jag mcp add <name> <url> [--header 'Name: value']")
	}
	name, raw := pos[0], pos[1]
	if err := mcpservers.CheckName(name); err != nil {
		return err
	}
	u, err := mcpservers.CheckURL(raw)
	if err != nil {
		return err
	}
	for _, h := range headers {
		if _, _, err := mcpservers.ParseHeader(h); err != nil {
			return err
		}
	}
	inHouse := hostInHouse(u.Hostname())
	if len(headers) > 0 && u.Scheme == "http" && !inHouse {
		return fmt.Errorf("%s is outside the house and the address is http://, so the headers would cross the internet unencrypted: use its https:// address", u.Hostname())
	}
	if _, ok := mcpservers.Find(dir, name); ok {
		return fmt.Errorf("a server named %q is already added: remove it first with jag mcp remove %s", name, name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tools, err := mcpservers.ListTools(ctx, u.String(), headers, version.Version)
	if err != nil {
		return fmt.Errorf("%w: check the address, and that the server speaks MCP over HTTP (streamable HTTP)", err)
	}
	file, err := mcpservers.WriteHeaders(dir, name, headers)
	if err != nil {
		return err
	}
	s := mcpservers.Server{Name: name, URL: u.String(), HeaderFile: file, Tools: tools, AddedAt: time.Now().UTC()}
	if err := mcpservers.Put(dir, s); err != nil {
		return err
	}
	fmt.Printf("added %s (%s), with %d tool(s)\n", name, u.String(), len(tools))
	offered, changes, unusable := sortTools(s)
	fmt.Printf("  offered to agents, read-only   %s\n", orNoTools(offered))
	if len(changes) > 0 {
		fmt.Printf("  not offered, may change things %s\n", strings.Join(changes, ", "))
	}
	if len(unusable) > 0 {
		fmt.Printf("  not offered, names a model can't take: %s\n", strings.Join(unusable, ", "))
	}
	if file != "" {
		fmt.Printf("  headers kept in %s, readable only by you\n", file)
	}
	if !inHouse {
		fmt.Printf("  note: %s is outside the house. It sees what the model sends to its tools.\n", u.Hostname())
	}
	if users := agentsNaming(dir, name); len(users) > 0 {
		fmt.Printf("agents that name it can use these tools now: %s\n", strings.Join(users, ", "))
	} else {
		fmt.Printf("an agent uses it when its file names it (mcpServers: %s) and it is added with jag agent add\n", name)
	}
	return nil
}

// sortTools splits a server's kept tools by whether agents are offered them.
func sortTools(s mcpservers.Server) (offered, changes, unusable []string) {
	for _, t := range s.Tools {
		switch {
		case !mcpservers.Usable(s.Name, t.Name):
			unusable = append(unusable, t.Name)
		case t.ReadOnly:
			offered = append(offered, t.Name)
		default:
			changes = append(changes, t.Name)
		}
	}
	return offered, changes, unusable
}

func orNoTools(list []string) string {
	if len(list) == 0 {
		return "none: the server marks no tool read-only"
	}
	return strings.Join(list, ", ")
}

// hostInHouse says whether a server's host is on the home network: a .local
// or single-word name, or a private, loopback or link-local address.
func hostInHouse(host string) bool {
	if a, err := netip.ParseAddr(host); err == nil {
		return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".home.arpa") || host == "localhost"
}

// agentsNaming are the agents added on this machine that may use a server.
func agentsNaming(dir, server string) []string {
	recs, _ := agents.LoadRecords(dir)
	var out []string
	for _, r := range recs {
		if slices.Contains(r.Servers, server) {
			out = append(out, r.Name)
		}
	}
	return out
}

type mcpJSON struct {
	Name       string    `json:"name"`
	URL        string    `json:"url"`
	Offered    []string  `json:"offered"`
	NotOffered []string  `json:"not_offered"`
	Headers    bool      `json:"headers"`
	Agents     []string  `json:"agents"`
	AddedAt    time.Time `json:"added_at"`
}

func listMCP(dir string) error {
	list, err := mcpservers.Load(dir)
	if err != nil {
		return err
	}
	var out []mcpJSON
	for _, s := range list {
		offered, changes, unusable := sortTools(s)
		out = append(out, mcpJSON{Name: s.Name, URL: s.URL, Offered: nonNil(offered), NotOffered: nonNil(append(changes, unusable...)),
			Headers: s.HeaderFile != "", Agents: nonNil(agentsNaming(dir, s.Name)), AddedAt: s.AddedAt})
	}
	if jsonOutput {
		return emitJSON(map[string]any{"servers": nonNil(out)})
	}
	if len(out) == 0 {
		fmt.Println("no MCP servers on this machine: add one with jag mcp add <name> <url>")
		return nil
	}
	for i, s := range out {
		if i > 0 {
			fmt.Println()
		}
		fmt.Printf("%s  %s\n", s.Name, s.URL)
		fmt.Printf("  offered      %s\n", orNoTools(s.Offered))
		if len(s.NotOffered) > 0 {
			fmt.Printf("  not offered  %s\n", strings.Join(s.NotOffered, ", "))
		}
		if len(s.Agents) > 0 {
			fmt.Printf("  agents       %s\n", strings.Join(s.Agents, ", "))
		}
	}
	return nil
}

// agentLog prints this machine's agents' calls to MCP servers on a day.
func agentLog(args []string) error {
	if len(args) > 1 {
		return usagef("usage: jag agent log [day]")
	}
	dayArg := ""
	if len(args) == 1 {
		dayArg = args[0]
	}
	day, err := activity.ParseDay(dayArg, time.Now())
	if err != nil {
		return usagef("%v: give the day as 2026-10-07, or nothing for today", err)
	}
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	l, err := mcpservers.OpenLog(dir)
	if err != nil {
		return err
	}
	calls, err := l.Day(day)
	if err != nil {
		return err
	}
	if jsonOutput {
		return emitJSON(map[string]any{"day": day.Format("2006-01-02"), "calls": nonNil(calls)})
	}
	if len(calls) == 0 {
		fmt.Printf("no calls from agents to MCP servers on %s\n", day.Format("2006-01-02"))
		return nil
	}
	fmt.Printf("agents' calls to MCP servers on %s: %d\n\n", day.Format("2006-01-02"), len(calls))
	for _, c := range calls {
		app := c.App
		if app == "" {
			app = "-"
		}
		state := ""
		if c.Failed {
			state = " · failed"
		}
		fmt.Printf("%s  agent/%-14s %-14s %s %s%s · %.1fs · %s sent, %s back\n", c.At.Local().Format("15:04:05"), c.Agent, app, c.Server, c.Tool, state,
			float64(c.MS)/1000, byteSize(c.Sent), byteSize(c.Got))
	}
	return nil
}

func byteSize(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d B", n)
	case n < 1000*1000:
		return fmt.Sprintf("%.1f kB", float64(n)/1000)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/1e6)
}
