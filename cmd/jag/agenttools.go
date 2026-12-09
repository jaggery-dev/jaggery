package main

// An agent's tool rounds (M3 of tech-specs/house-agents.md). The agent's
// machine offers the tools the agent may use, runs the ones the model asks
// for, and sends the model's final answer back to the app. The rounds aren't
// streamed: an app that asked for a stream gets the final answer as one,
// once the rounds are done.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jaggery-dev/jaggery/internal/activity"
	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/identity"
	"github.com/jaggery-dev/jaggery/internal/mcpservers"
	"github.com/jaggery-dev/jaggery/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// agentRatio is how many characters make a token, for fitting an agent's
// requests: four, as the spec estimates (house-agents.md).
const agentRatio = 4.0

// agentShareTools opens the shares' read-only tools for an agent, through
// this machine's own /mcp, so its reads are checked and logged like any MCP
// client's. Set when jag up starts; nil means no shares tools.
var agentShareTools func(client string, only []string) chatToolbox

// agentModelInfo is what the house knows of a model an agent uses: its
// context and whether it can call tools. ok is false for a model the house
// doesn't have, or a hosted model this machine may not use.
func agentModelInfo(snap house.Snapshot, model string) (chatModel, bool) {
	agentContexts.mu.Lock()
	list := chatModels(approvedOnly(snap.All(), approvalList), chatProviders(), agentContexts.known)
	agentContexts.mu.Unlock()
	for _, m := range list {
		if m.ID == model {
			if m.guessed && m.Hosted == "" {
				// Not loaded, and never seen loaded: plan for the smallest
				// context tools are offered at, rather than go without them.
				m.Context = minToolContext
			}
			return m, true
		}
	}
	return chatModel{}, false
}

// agentContexts remembers the contexts runtimes reported, for a model that
// has since been unloaded.
var agentContexts = struct {
	mu    sync.Mutex
	known map[string]int
}{known: map[string]int{}}

// agentCanCallTools: a hosted model can, and a house model that the runtime
// says calls tools, with room for them (as for the house chat). A model
// whose context isn't known yet, because it isn't loaded, gets them.
func agentCanCallTools(m chatModel) bool {
	return m.Hosted != "" || m.guessed && m.Tools || canCallTools(m)
}

// agentTools are what one request may use: the share tools (house models
// only, so the house's files don't leave through a hosted one) and use_skill
// when some skills are only listed.
type agentTools struct {
	session chatToolSession // nil: no share tools
	offer   []chat.Tool
	cur     agents.Current
	looked  []string
	// leftOut are app tools named like the agent's own, so not offered.
	leftOut []string
	// shares, when not nil, are the only shares it may read.
	shares []string
	// asks are the agents it may ask with ask_agent, and what each does.
	asks map[string]string
	app  string // for jag agent log

	// MCP servers added with jag mcp add: the tools offered, by the name the
	// model sees, and the sessions opened on first use.
	dir         string
	servers     map[string]mcpservers.Server
	serverTools map[string][2]string // mcp__weather__forecast: weather, forecast
	conns       map[string]*mcp.ClientSession
}

// agentCalls logs agents' calls to MCP servers (jag agent log). Set when jag
// up starts; nil logs nothing.
var agentCalls *mcpservers.Log

// openAgentTools opens what the agent may use with model m. It returns nil
// when there is nothing to offer, and the request goes to the model as it is.
// from is the agent that sent the request, if one did: an agent asked by
// another can't ask agents in turn.
func openAgentTools(r *http.Request, cur agents.Current, m chatModel, fetched []string, from string) *agentTools {
	allowed := cur.Tools()
	t := &agentTools{cur: cur}
	share := slices.DeleteFunc(slices.Clone(allowed), func(n string) bool { return n == agents.UseSkill })
	// A hosted model reads only the shares the agent's file names: a person
	// chose to send those files out of the house when adding it.
	names, all := cur.Shares()
	if !all {
		t.shares = names
	}
	reads := len(names) > 0 || (all && m.Hosted == "")
	if reads && len(share) > 0 && agentShareTools != nil {
		session, tools, err := agentShareTools(agentPrefix+cur.Record.Name, share).Open(r.Context())
		if err != nil {
			fmt.Printf("agent/%s: %v; answering without the shared folders\n", cur.Record.Name, err)
		} else if session != nil {
			t.session, t.offer = session, tools
		}
	}
	t.addServerTools(cur)
	if from == "" {
		t.addAskAgent(cur, m)
	}
	if len(fetched) > 0 {
		t.offer = append(t.offer, chat.UseSkillTool)
	}
	if len(t.offer) == 0 {
		t.close()
		return nil
	}
	return t
}

// addServerTools offers the tools of the MCP servers added on this machine
// that the agent may use, as they were kept when each server was added.
func (t *agentTools) addServerTools(cur agents.Current) {
	dir, err := identity.StateDir()
	if err != nil {
		return
	}
	list, _ := mcpservers.Load(dir)
	if len(list) == 0 {
		return
	}
	t.dir = dir
	t.servers = map[string]mcpservers.Server{}
	t.serverTools = map[string][2]string{}
	offered := map[string][]string{}
	for _, s := range list {
		t.servers[s.Name] = s
		for _, tool := range s.Offered() {
			if mcpservers.Usable(s.Name, tool.Name) {
				offered[s.Name] = append(offered[s.Name], tool.Name)
			}
		}
	}
	for _, full := range cur.ServerTools(offered) {
		server, _ := agents.ToolServer(full)
		name := strings.TrimPrefix(full, "mcp__"+server+"__")
		tool, _ := t.servers[server].Tool(name)
		t.serverTools[full] = [2]string{server, name}
		t.offer = append(t.offer, chat.Tool{Type: "function", Function: chat.ToolFunction{Name: full, Description: tool.Description, Parameters: toolParameters(tool.Schema)}})
	}
}

// agentAsk sends a request to an agent in the house, as an app would, and
// returns the status and the reply. Set when jag up starts; nil means agents
// can't ask other agents.
var agentAsk func(r *http.Request, name string, body []byte) (int, []byte)

// listHouseAgents are the agents an agent may be offered to ask: every one
// in the house now, so one added later is there on the next request.
var listHouseAgents = func() []houseAgent { return houseAgents(loadHouse()) }

// fromAgentField marks a request one agent sends another, so the agent
// asked doesn't offer ask_agent, here or on another machine. It is taken off
// before the request goes to the model. An app that sets it only takes the
// tool away.
const fromAgentField = "jaggery_from_agent"

// takeFromAgent takes fromAgentField off a request: the agent that sent it,
// or "".
func takeFromAgent(body []byte) (string, []byte) {
	var req map[string]json.RawMessage
	if json.Unmarshal(body, &req) != nil {
		return "", body
	}
	raw, ok := req[fromAgentField]
	if !ok {
		return "", body
	}
	delete(req, fromAgentField)
	out, err := json.Marshal(req)
	if err != nil {
		return "", body
	}
	var from string
	_ = json.Unmarshal(raw, &from)
	if !agentNamePattern.MatchString(from) {
		from = "agent" // still asked by one, so it can't ask in turn
	}
	return from, out
}

var agentNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// addAskAgent offers ask_agent when the agent's file names it: the agents
// it may ask, with what each does, as the house has them now. A hosted model
// asks only the agents its file names, since their answers go out with it.
func (t *agentTools) addAskAgent(cur agents.Current, m chatModel) {
	names, all, ok := cur.Asks()
	if !ok || agentAsk == nil || (all && m.Hosted != "") {
		return
	}
	var list []string
	var b strings.Builder
	t.asks = map[string]string{}
	for _, a := range listHouseAgents() {
		n := a.info.Name
		if _, seen := t.asks[n]; seen || n == cur.Record.Name || (!all && !slices.Contains(names, n)) {
			continue
		}
		t.asks[n] = a.info.Description
		list = append(list, n)
		fmt.Fprintf(&b, "\n- %s: %s", n, a.info.Description)
	}
	if len(list) == 0 {
		t.asks = nil
		return
	}
	desc := "Ask another agent in the house to do one task, and get its answer. It sees only the task, so put in everything it needs. " +
		"Ask several at once when their tasks don't depend on each other. The agents:" + b.String()
	params := map[string]any{"type": "object", "required": []string{"agent", "task"}, "properties": map[string]any{
		"agent": map[string]any{"type": "string", "enum": list, "description": "The agent to ask."},
		"task":  map[string]any{"type": "string", "description": "The task in full: what to do, and what to answer with."},
	}}
	t.offer = append(t.offer, chat.Tool{Type: "function", Function: chat.ToolFunction{Name: agents.AskAgent, Description: desc, Parameters: params}})
}

// ask runs ask_agent: the task goes to the agent as an app's request would,
// and its answer comes back. Logged in jag agent log as server "agent".
func (t *agentTools) ask(r *http.Request, args string) string {
	var in struct {
		Agent string `json:"agent"`
		Task  string `json:"task"`
	}
	_ = json.Unmarshal([]byte(args), &in)
	if _, ok := t.asks[in.Agent]; !ok {
		names := make([]string, 0, len(t.asks))
		for n := range t.asks {
			names = append(names, n)
		}
		slices.Sort(names)
		return fmt.Sprintf("There is no agent %q to ask. The agents: %s.", in.Agent, strings.Join(names, ", "))
	}
	if strings.TrimSpace(in.Task) == "" {
		return fmt.Sprintf("Say what agent/%s should do: give the task.", in.Agent)
	}
	body, _ := json.Marshal(map[string]any{
		"model":        agentPrefix + in.Agent,
		"messages":     []map[string]string{{"role": "user", "content": in.Task}},
		fromAgentField: t.cur.Record.Name,
	})
	start := time.Now()
	status, out := agentAsk(r, in.Agent, body)
	text, failed := askedReply(in.Agent, status, out)
	if agentCalls != nil {
		_ = agentCalls.Append(mcpservers.Call{At: start.UTC(), Agent: t.cur.Record.Name, App: t.app, Server: "agent", Tool: in.Agent,
			Sent: len(in.Task), Got: len(text), MS: time.Since(start).Milliseconds(), Failed: failed})
	}
	return text
}

// askedReply is what an asked agent's reply says, for the model that asked.
func askedReply(name string, status int, body []byte) (string, bool) {
	if status != http.StatusOK {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		msg := strings.TrimSpace(string(body))
		if json.Unmarshal(body, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		return fmt.Sprintf("agent/%s couldn't answer: %s", name, msg), true
	}
	var reply roundReply
	if json.Unmarshal(body, &reply) != nil || len(reply.Choices) == 0 {
		return fmt.Sprintf("agent/%s's answer couldn't be read.", name), true
	}
	text := strings.TrimSpace(reply.Choices[0].Message.Content)
	if text == "" {
		return fmt.Sprintf("agent/%s gave no answer.", name), true
	}
	return "agent/" + name + " answered:\n" + text, false
}

// callServer runs one of a server's tools, opening the server on first use,
// and logs the call (not its arguments or result).
func (t *agentTools) callServer(r *http.Request, server, tool, args string) string {
	start := time.Now()
	text, failed := t.callServerTool(r, server, tool, args)
	if agentCalls != nil {
		_ = agentCalls.Append(mcpservers.Call{At: start.UTC(), Agent: t.cur.Record.Name, App: t.app, Server: server, Tool: tool,
			Sent: len(args), Got: len(text), MS: time.Since(start).Milliseconds(), Failed: failed})
	}
	return text
}

func (t *agentTools) callServerTool(r *http.Request, server, tool, args string) (string, bool) {
	session := t.conns[server]
	if session == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		s, err := mcpservers.Connect(ctx, t.dir, t.servers[server], agentPrefix+t.cur.Record.Name, version.Version)
		cancel()
		if err != nil {
			return fmt.Sprintf("The server %s can't be reached: %v", server, err), true
		}
		if t.conns == nil {
			t.conns = map[string]*mcp.ClientSession{}
		}
		t.conns[server], session = s, s
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	return callMCPTool(ctx, session, tool, args)
}

// note follows the agent's instructions when it has the shares' tools: what
// they are and which shares exist, so a small model needn't guess.
func (t *agentTools) note(shares []string) string {
	if t == nil || t.session == nil {
		return ""
	}
	var names []string
	writes := false
	for _, o := range t.offer {
		switch name := o.Function.Name; {
		case name == agents.WriteFile:
			writes = true
		case name != agents.UseSkill && !strings.HasPrefix(name, "mcp__"):
			names = append(names, name)
		}
	}
	n := "You can read the folders the house shares, with " + strings.Join(names, ", ") + ". "
	if t.shares != nil {
		n += "You may use only these: " + sharesForModel(t.shares) + " "
	} else if len(shares) > 0 {
		n += "The shares: " + strings.Join(shares, ", ") + ". "
	}
	if slices.Contains(names, "search") || slices.Contains(names, "list_dir") {
		n += "Find a file before reading it. "
	}
	if writes {
		n += "You can change a file with write_file, where a person allowed it. It replaces the whole file: read the file first, then write all of it back with only the change you were asked for. Say what you changed. "
	}
	return n + "Answer from what the files say, and name the file."
}

func (t *agentTools) close() {
	if t.session != nil {
		t.session.Close()
	}
	for _, c := range t.conns {
		_ = c.Close()
	}
}

// maxAsks is how many agents one agent asks at the same time.
const maxAsks = 4

// runAll answers a round's calls, in order. The agents it asks are asked at
// the same time, up to maxAsks: each is a full answer of its own, and they
// may be on different machines. The other calls run one after another.
func (t *agentTools) runAll(r *http.Request, calls []chat.ToolCall) []string {
	out := make([]string, len(calls))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxAsks)
	for i, call := range calls {
		if call.Function.Name != agents.AskAgent || t.asks == nil {
			out[i] = t.run(r, call)
			continue
		}
		t.looked = append(t.looked, lookedAt(call.Function.Name, call.Function.Arguments))
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			out[i] = t.ask(r, call.Function.Arguments)
		}()
	}
	wg.Wait()
	return out
}

// run answers one call: use_skill here, the rest through the shares' tools.
func (t *agentTools) run(r *http.Request, call chat.ToolCall) string {
	t.looked = append(t.looked, lookedAt(call.Function.Name, call.Function.Arguments))
	if call.Function.Name == agents.UseSkill {
		var in struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal([]byte(call.Function.Arguments), &in)
		if s, ok := t.cur.FindSkill(in.Name); ok {
			return "Skill " + s.Name + ": " + s.Description + "\n" + s.Body
		}
		var names []string
		for _, s := range t.cur.Skills {
			names = append(names, s.Name)
		}
		return fmt.Sprintf("There is no skill called %q. The skills are: %v.", in.Name, names)
	}
	if call.Function.Name == agents.AskAgent && t.asks != nil {
		return t.ask(r, call.Function.Arguments)
	}
	if st, ok := t.serverTools[call.Function.Name]; ok {
		return t.callServer(r, st[0], st[1], call.Function.Arguments)
	}
	if t.session == nil || strings.HasPrefix(call.Function.Name, "mcp__") {
		return fmt.Sprintf("%s isn't offered to this agent.", call.Function.Name)
	}
	if t.shares == nil {
		return t.session.Call(r.Context(), call.Function.Name, call.Function.Arguments)
	}
	return t.callNamedShares(r, call)
}

// callNamedShares runs a share tool for an agent whose file names its
// shares, or files and folders in them: a call outside those is refused,
// and what lists or searches more is cut to them.
func (t *agentTools) callNamedShares(r *http.Request, call chat.ToolCall) string {
	allowed := map[string][]string{} // share: paths inside it, "" for all
	for _, e := range t.shares {
		share, inside := agents.SplitShare(e)
		allowed[share] = append(allowed[share], inside)
	}
	run := func() string { return t.session.Call(r.Context(), call.Function.Name, call.Function.Arguments) }
	if call.Function.Name == "list_shares" {
		var keep []string
		for _, line := range strings.Split(run(), "\n") {
			name, _, ok := strings.Cut(line, ": on ")
			if ok && allowed[name] != nil {
				keep = append(keep, line)
			}
		}
		if len(keep) == 0 {
			return "None of this agent's shares (" + strings.Join(t.shares, ", ") + ") is in the house now."
		}
		return strings.Join(keep, "\n") + "\n"
	}
	var in struct {
		Share string `json:"share"`
		Path  string `json:"path"`
	}
	_ = json.Unmarshal([]byte(call.Function.Arguments), &in)
	bases, ok := allowed[in.Share]
	if !ok {
		return fmt.Sprintf("This agent can't use the share %q. It may use: %s.", in.Share, strings.Join(t.shares, ", "))
	}
	p := cleanSharePath(in.Path)
	allowedPath := func(p string) bool {
		return slices.ContainsFunc(bases, func(b string) bool { return agents.Within(b, p) })
	}
	// Small models often put the share's name in front of the path, as
	// the agent's shares entries write it: take that to mean the same file.
	if rest, cut := strings.CutPrefix(p, in.Share+"/"); cut && !allowedPath(p) && allowedPath(rest) {
		var args map[string]any
		if json.Unmarshal([]byte(call.Function.Arguments), &args) == nil {
			args["path"] = rest
			raw, _ := json.Marshal(args)
			call.Function.Arguments, p = string(raw), rest
		}
	}
	if allowedPath(p) {
		return run()
	}
	refused := fmt.Sprintf("This agent can't use %s in %s. It may use: %s.", orTop(p), in.Share, strings.Join(t.shares, ", "))
	// Above what it may use, a listing or a search is cut to it.
	above := slices.ContainsFunc(bases, func(b string) bool { return agents.Within(p, b) })
	if !above {
		return refused
	}
	inside := func(entry string) bool {
		return slices.ContainsFunc(bases, func(b string) bool { return agents.Within(b, entry) || agents.Within(entry, b) })
	}
	switch call.Function.Name {
	case "list_dir":
		return cutListing(run(), p, inside)
	case "search":
		return cutSearch(run(), func(match string) bool {
			return slices.ContainsFunc(bases, func(b string) bool { return agents.Within(b, match) })
		})
	}
	return refused
}

// sharesForModel says which shares, files and folders an agent may use, in
// the terms of the tools' arguments: share, and path inside it.
func sharesForModel(entries []string) string {
	var order []string
	paths := map[string][]string{}
	for _, e := range entries {
		share, inside := agents.SplitShare(e)
		if _, seen := paths[share]; !seen {
			order = append(order, share)
		}
		paths[share] = append(paths[share], inside)
	}
	var parts []string
	for _, share := range order {
		if slices.Contains(paths[share], "") {
			parts = append(parts, fmt.Sprintf("all of share %q.", share))
			continue
		}
		quoted := make([]string, len(paths[share]))
		for i, p := range paths[share] {
			quoted[i] = strconv.Quote(p)
		}
		parts = append(parts, fmt.Sprintf("in share %q, the paths %s (give share %q and path %s).", share, strings.Join(quoted, ", "), share, quoted[0]))
	}
	return strings.Join(parts, " ")
}

// cleanSharePath is a path inside a share as the agent's entries write it:
// no leading or trailing slash, "" for the top.
func cleanSharePath(p string) string {
	p = strings.Trim(path.Clean("/"+p), "/")
	return p
}

func orTop(p string) string {
	if p == "" {
		return "the top folder"
	}
	return p
}

// cutListing keeps the lines of a list_dir reply for entries the agent may
// see: its header and notes, and the entries keep says yes to.
func cutListing(out, dir string, keep func(string) bool) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		name, _, found := strings.Cut(line, "  ")
		if !found || strings.HasPrefix(line, "(") {
			b.WriteString(line + "\n") // the header, or a note
			continue
		}
		entry := strings.TrimSuffix(name, "/")
		if dir != "" {
			entry = dir + "/" + entry
		}
		if keep(entry) {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

// cutSearch keeps the matches of a search reply in files the agent may use.
func cutSearch(out string, keep func(string) bool) string {
	var b strings.Builder
	n := 0
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		p, isName := strings.CutSuffix(line, " (name)")
		if !isName {
			var ok bool
			if p, _, ok = strings.Cut(line, ":"); !ok {
				continue
			}
		}
		if keep(p) {
			b.WriteString(line + "\n")
			n++
		}
	}
	if n == 0 {
		return "Nothing matches in the files this agent may use."
	}
	return b.String()
}

// replyBuffer keeps a model's reply to one round, for the agent's machine to
// read before the app sees anything.
type replyBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *replyBuffer) Header() http.Header {
	if b.header == nil {
		b.header = http.Header{}
	}
	return b.header
}

func (b *replyBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *replyBuffer) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	return b.body.Write(p)
}

func (b *replyBuffer) Flush() {}

// roundReply is the part of a model's reply the rounds read.
type roundReply struct {
	Choices []struct {
		Message struct {
			Content   string          `json:"content"`
			ToolCalls []chat.ToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

// agentRounds sends body (the app's request, rewritten for the agent) to
// the model with the agent's tools, runs the calls it asks for, and repeats,
// up to the agent's maxTurns. Each round is a request of its own in jag
// activity. The final answer goes to the app with a "jaggery" field naming
// what was looked at, which apps ignore.
func agentRounds(w http.ResponseWriter, r *http.Request, body []byte, entry activity.Entry, chatTo chatServer, tools *agentTools, b chat.Budget) {
	defer tools.close()
	var req map[string]json.RawMessage
	_ = json.Unmarshal(body, &req) // agentBody built it
	var msgs []json.RawMessage
	_ = json.Unmarshal(req["messages"], &msgs)
	var stream struct {
		Stream  bool `json:"stream"`
		Options struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	_ = json.Unmarshal(body, &stream)
	req["stream"] = json.RawMessage("false")
	delete(req, "stream_options")
	entry.Stream = false

	// The app's own tools are offered too, and calls to them go back to
	// the app to run. One named like an agent's tool is left out: the
	// agent's is the one the model is told about.
	own := map[string]bool{}
	var offer []json.RawMessage
	for _, t := range tools.offer {
		own[t.Function.Name] = true
		raw, _ := json.Marshal(t)
		offer = append(offer, raw)
	}
	appTools := map[string]bool{}
	var appOffer []json.RawMessage
	_ = json.Unmarshal(req["tools"], &appOffer)
	for _, raw := range appOffer {
		var t chat.Tool
		if json.Unmarshal(raw, &t) != nil || t.Function.Name == "" {
			continue
		}
		if own[t.Function.Name] {
			tools.leftOut = append(tools.leftOut, t.Function.Name)
			continue
		}
		appTools[t.Function.Name] = true
		offer = append(offer, raw)
	}
	choice, hasChoice := req["tool_choice"]

	offerRaw, _ := json.Marshal(offer)
	used := chat.Tokens(string(body), agentRatio) + chat.Tokens(string(offerRaw), agentRatio)
	turns := tools.cur.Agent.MaxTurns
	if turns <= 0 {
		turns = agents.DefaultMaxTurns
	}
	for round := 0; ; round++ {
		if round == turns || used >= b.Prompt()-256 {
			offer = nil // enough looking, or no more room: answer now
		}
		if len(offer) > 0 {
			req["tools"], _ = json.Marshal(offer)
			if hasChoice {
				req["tool_choice"] = choice
			}
		} else {
			delete(req, "tools")
			delete(req, "tool_choice")
		}
		req["messages"], _ = json.Marshal(msgs)
		out, _ := json.Marshal(req)
		rec := &replyBuffer{}
		e := entry
		e.At = time.Now().UTC()
		chatTo(rec, r, out, e)
		if rec.status != http.StatusOK {
			// The model's or the router's own error, as the app would see it.
			for k, v := range rec.header {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.status)
			_, _ = w.Write(rec.body.Bytes())
			return
		}
		var reply roundReply
		if err := json.Unmarshal(rec.body.Bytes(), &reply); err != nil || len(reply.Choices) == 0 {
			writeAPIError(w, http.StatusBadGateway, fmt.Sprintf("agent/%s: the model's reply couldn't be read. Check the model with jag models", tools.cur.Record.Name))
			return
		}
		calls := reply.Choices[0].Message.ToolCalls
		if len(calls) == 0 || len(offer) == 0 {
			agentAnswer(w, rec.body.Bytes(), stream.Stream, stream.Options.IncludeUsage, tools, nil)
			return
		}
		// Calls to the app's tools go back to it, as any model's would. The
		// agent's own calls in the same reply are dropped, not run: the app's
		// next request carries only its own results, and the model asks
		// again if it still needs them.
		var forApp []chat.ToolCall
		for _, call := range calls {
			if appTools[call.Function.Name] {
				forApp = append(forApp, call)
			}
		}
		if len(forApp) > 0 {
			agentAnswer(w, rec.body.Bytes(), stream.Stream, stream.Options.IncludeUsage, tools, forApp)
			return
		}
		said := reply.Choices[0].Message.Content
		asked, _ := json.Marshal(chat.Message{Role: "assistant", Content: said, ToolCalls: calls})
		msgs = append(msgs, asked)
		used += chat.Tokens(said, agentRatio) + 8
		results := tools.runAll(r, calls)
		for i, call := range calls {
			if call.ID == "" {
				call.ID = fmt.Sprintf("call_%d_%d", round, i)
			}
			used += chat.Tokens(call.Function.Arguments, agentRatio) + 8
			// What a tool returns must leave room for the answer.
			result := fitToolResult(results[i], b.Prompt()-used-64, agentRatio)
			used += chat.Tokens(result, agentRatio) + 8
			answer, _ := json.Marshal(chat.Message{Role: "tool", Content: result, ToolCallID: call.ID})
			msgs = append(msgs, answer)
		}
	}
}

// agentAnswer sends the model's reply to the app: as JSON, or as a stream
// if the app asked for one. forApp, if any, are the calls to the app's own
// tools, which replace the reply's tool calls.
func agentAnswer(w http.ResponseWriter, raw []byte, stream, usage bool, tools *agentTools, forApp []chat.ToolCall) {
	var reply map[string]any
	_ = json.Unmarshal(raw, &reply)
	note := map[string]any{"agent": tools.cur.Record.Name, "looked": nonNil(tools.looked)}
	if len(tools.leftOut) > 0 {
		note["left_out"] = tools.leftOut
	}
	var text, finish string
	var msg map[string]any
	if choices, _ := reply["choices"].([]any); len(choices) > 0 {
		c, _ := choices[0].(map[string]any)
		msg, _ = c["message"].(map[string]any)
		text, _ = msg["content"].(string)
		finish, _ = c["finish_reason"].(string)
		if len(forApp) > 0 && msg != nil {
			for i := range forApp {
				if forApp[i].ID == "" {
					forApp[i].ID = fmt.Sprintf("call_%d", i)
				}
				forApp[i].Type = "function"
			}
			msg["tool_calls"] = forApp
			c["finish_reason"], finish = "tool_calls", "tool_calls"
		} else if msg != nil {
			delete(msg, "tool_calls")
		}
	}
	if !stream {
		reply["jaggery"] = note
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
		return
	}
	if finish == "" {
		finish = "stop"
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	chunk := func(choices []any, extra map[string]any) {
		c := map[string]any{"id": reply["id"], "object": "chat.completion.chunk", "created": reply["created"], "model": reply["model"], "choices": choices}
		for k, v := range extra {
			c[k] = v
		}
		b, _ := json.Marshal(c)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	}
	chunk([]any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": text}, "finish_reason": nil}}, nil)
	if len(forApp) > 0 {
		var deltas []any
		for i, call := range forApp {
			deltas = append(deltas, map[string]any{"index": i, "id": call.ID, "type": "function",
				"function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments}})
		}
		chunk([]any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": deltas}, "finish_reason": nil}}, nil)
	}
	chunk([]any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, map[string]any{"jaggery": note})
	if u, ok := reply["usage"]; ok && usage {
		chunk([]any{}, map[string]any{"usage": u})
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
