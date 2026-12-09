package main

// The house chat on the page (tech-specs/house-chat.md). It lives on one
// machine; every other machine's page forwards to it over mutual TLS. Its
// requests go through ai.local like any app's, so routing, approval, hosted
// caps, the activity log and the outbound log all apply.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/identity"
	"github.com/jaggery-dev/jaggery/internal/shares"
	"github.com/jaggery-dev/jaggery/internal/version"
)

const (
	houseChatPath   = "/v1/house-chat/"
	chatExportPath  = "/v1/house-chat-export"
	chatClaimFile   = "chat-home.json"
	maxChatMessage  = 32 << 10 // characters a person may send at once
	chatAnswerLimit = 10 * time.Minute
)

// chatClaim says the house chat lives on this machine, since when.
type chatClaim struct {
	Since time.Time `json:"since"`
}

func loadChatClaim(dir string) *time.Time {
	raw, err := os.ReadFile(filepath.Join(dir, chatClaimFile))
	if err != nil {
		return nil
	}
	var c chatClaim
	if json.Unmarshal(raw, &c) != nil || c.Since.IsZero() {
		return nil
	}
	return &c.Since
}

func writeChatClaim(dir string, since time.Time) error {
	raw, _ := json.Marshal(chatClaim{Since: since.UTC()})
	tmp := filepath.Join(dir, chatClaimFile+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, chatClaimFile))
}

// chatHome is the machine the house chat lives on: the newest claim among
// the house's machines, or the name holder when nobody holds it yet (it
// claims on first use). claimed is false in that second case. selfSince is
// this machine's own claim, fresher than its snapshot.
func chatHome(snap house.Snapshot, selfSince *time.Time) (m house.Machine, claimed bool) {
	self := snap.Self
	self.Self = true
	self.Inventory.ChatSince = selfSince
	candidates := []house.Machine{self}
	for _, p := range snap.Peers {
		if p.Trust == home.Approved && !p.Incompatible {
			candidates = append(candidates, p)
		}
	}
	for _, c := range candidates {
		s := c.Inventory.ChatSince
		if s == nil {
			continue
		}
		if !claimed || s.After(*m.Inventory.ChatSince) || (s.Equal(*m.Inventory.ChatSince) && c.MachineID < m.MachineID) {
			m, claimed = c, true
		}
	}
	if claimed {
		return m, true
	}
	holder := snap.NameHolder()
	for _, c := range candidates {
		if c.MachineID == holder {
			return c, false
		}
	}
	return self, false
}

// chatModel is a model the chat can use, with the context it plans for.
type chatModel struct {
	ID       string   `json:"id"`
	Context  int      `json:"context"`
	MaxReply int      `json:"-"`
	Loaded   bool     `json:"loaded,omitempty"`
	Hosted   string   `json:"hosted,omitempty"` // the provider, for models that leave the house
	Machines []string `json:"machines,omitempty"`
	// Tools: its runtime says it can call tools.
	Tools bool `json:"tools,omitempty"`
	// Agent is set when this is an agent, agent/<name>: what it says it
	// does. Its context, reply cap, and Hosted and Loaded are its model's.
	Agent *chatAgent `json:"agent,omitempty"`
	// base is the model an agent runs on; prompt the characters it puts in
	// front of the chat's messages, and tools how many tools it brings.
	base   string
	prompt int
	tools  int
	size   uint64
	// guessed: no runtime has said the context yet (the model isn't
	// loaded), so Context is UnknownContext.
	guessed bool
}

// chatModels lists the approved models in the house that can chat, then the
// hosted models this machine may use. A model on several machines gets the
// smallest context among the copies the router could pick: loaded ones
// first, since it prefers those. known remembers contexts seen before, for a
// model that has since been unloaded.
func chatModels(machines []house.Machine, providers []chatProvider, known map[string]int) []chatModel {
	type copyOf struct {
		machine string
		loaded  bool
		context int
		size    uint64
		tools   bool
	}
	copies := map[string][]copyOf{}
	for _, m := range machines {
		if m.Incompatible || (!m.Self && !m.Reachable) {
			continue
		}
		for _, rt := range m.Inventory.Runtimes {
			for _, mo := range rt.Models {
				if mo.Pending || (len(mo.Capabilities) > 0 && !slices.Contains(mo.Capabilities, "completion")) {
					continue
				}
				n := mo.ContextTokens
				key := mo.Name + "@" + m.MachineID
				if n > 0 {
					known[key] = n
				} else if mo.Loaded {
					n = known[key]
				}
				copies[mo.Name] = append(copies[mo.Name], copyOf{m.Name, mo.Loaded, n, mo.SizeBytes, slices.Contains(mo.Capabilities, "tools")})
			}
		}
	}
	var out []chatModel
	for name, cs := range copies {
		cm := chatModel{ID: name, Tools: slices.ContainsFunc(cs, func(c copyOf) bool { return c.tools })}
		anyLoaded := slices.ContainsFunc(cs, func(c copyOf) bool { return c.loaded })
		for _, c := range cs {
			if !slices.Contains(cm.Machines, c.machine) {
				cm.Machines = append(cm.Machines, c.machine)
			}
			if cm.size == 0 || (c.size > 0 && c.size < cm.size) {
				cm.size = c.size
			}
			if anyLoaded && !c.loaded {
				continue
			}
			n, guessed := c.context, false
			if n <= 0 {
				n, guessed = chat.UnknownContext, true
			}
			if cm.Context == 0 || n < cm.Context {
				cm.Context, cm.guessed = n, guessed
			}
		}
		cm.Loaded = anyLoaded
		sort.Strings(cm.Machines)
		out = append(out, cm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	for _, p := range providers {
		for _, m := range p.models {
			n := p.context[m]
			if n <= 0 {
				n = chat.UnknownContext
			}
			out = append(out, chatModel{ID: p.name + "/" + m, Context: n, MaxReply: p.maxReply, Hosted: p.name})
		}
	}
	return out
}

// chatAgent is an agent as the chat's picker shows it.
type chatAgent struct {
	Description string `json:"description,omitempty"`
}

// houseAgent is an agent in the house and the machine that has it.
type houseAgent struct {
	info    agents.Info
	machine string
}

// withAgents adds the house's agents after the models. Each plans with the
// context of the model it runs on, or of the house's default model when its
// file names none; a model the chat doesn't know is planned at the context
// for a model not yet loaded.
func withAgents(models []chatModel, list []houseAgent) []chatModel {
	out := models
	def, hasDefault := defaultChatModel(models)
	seen := map[string]bool{}
	for _, a := range list {
		id := agentPrefix + a.info.Name
		if seen[id] {
			continue
		}
		seen[id] = true
		cm := chatModel{ID: id, Agent: &chatAgent{Description: a.info.Description}, Machines: []string{a.machine},
			base: a.info.Model, prompt: a.info.PromptChars, Context: chat.UnknownContext, guessed: true}
		for _, s := range a.info.Servers {
			cm.tools += len(s.Tools)
		}
		cm.tools += len(a.info.Tools)
		if cm.base == "" && hasDefault {
			cm.base = def.ID
		}
		if i := slices.IndexFunc(models, func(m chatModel) bool { return m.ID == cm.base }); i >= 0 {
			m := models[i]
			cm.Context, cm.MaxReply, cm.Hosted, cm.Loaded, cm.guessed = m.Context, m.MaxReply, m.Hosted, m.Loaded, m.guessed
		}
		out = append(out, cm)
	}
	return out
}

// toolAhead is the room kept for each of an agent's tools' definitions.
const toolAhead = 150

// plan shares out m's context, keeping room for what an agent puts in front
// of the chat's messages.
func plan(m chatModel, ratio float64) chat.Budget {
	b := chat.Plan(m.Context, m.MaxReply)
	if m.Agent != nil {
		b.Ahead = chat.CharTokens(m.prompt, ratio) + m.tools*toolAhead + 64
	}
	return b
}

// summariser is the model that summarises a thread with m: an agent's own
// model, since the summary needs no instructions, skills or tools.
func summariser(m chatModel) string {
	if m.Agent != nil {
		return m.base
	}
	return m.ID
}

type chatProvider struct {
	name     string
	models   []string
	context  map[string]int
	maxReply int
}

// defaultChatModel is a model from the house: one already loaded, the
// smallest if several; else the smallest. Never a hosted one.
func defaultChatModel(models []chatModel) (chatModel, bool) {
	var best chatModel
	found := false
	for _, m := range models {
		if m.Hosted != "" {
			continue
		}
		better := !found || (m.Loaded && !best.Loaded) ||
			(m.Loaded == best.Loaded && m.size > 0 && (best.size == 0 || m.size < best.size))
		if better {
			best, found = m, true
		}
	}
	return best, found
}

// chatCaller sends the chat's requests to ai.local.
type chatCaller interface {
	// Stream sends a request, offering tools when there are any, and calls
	// delta with each piece of the answer as it comes.
	Stream(ctx context.Context, model string, msgs []chat.Message, maxTokens int, tools []chat.Tool, delta func(string)) (chatReply, error)
}

// chatReply is a model's whole reply: its text, the tools it asked to run,
// and the prompt tokens the runtime counted (0 when it didn't say).
type chatReply struct {
	Text   string
	Calls  []chat.ToolCall
	Prompt int
}

// aiLocal is chatCaller over this machine's own ai.local endpoint.
type aiLocal struct {
	base   string // http://127.0.0.1:7373
	client *http.Client
}

func (a aiLocal) Stream(ctx context.Context, model string, msgs []chat.Message, maxTokens int, tools []chat.Tool, delta func(string)) (chatReply, error) {
	in := map[string]any{
		"model": model, "messages": msgs, "stream": true, "max_tokens": maxTokens,
		"stream_options": map[string]bool{"include_usage": true},
	}
	if len(tools) > 0 {
		in["tools"] = tools
	}
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return chatReply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "jaggery-chat/"+version.Version)
	resp, err := a.client.Do(req)
	if err != nil {
		return chatReply{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return chatReply{}, fmt.Errorf("%s: %s", resp.Status, apiErrorText(raw))
	}
	var (
		text  strings.Builder
		reply chatReply
		calls = map[int]*chat.ToolCall{} // tool calls arrive in pieces, by index
	)
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "[DONE]" {
			break
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens int `json:"prompt_tokens"`
			} `json:"usage"`
			Error any `json:"error"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.Error != nil {
			reply.Text = text.String()
			return reply, fmt.Errorf("the model stopped with an error: %v", ev.Error)
		}
		if ev.Usage != nil && ev.Usage.PromptTokens > 0 {
			reply.Prompt = ev.Usage.PromptTokens
		}
		for _, c := range ev.Choices {
			if c.Delta.Content != "" {
				text.WriteString(c.Delta.Content)
				delta(c.Delta.Content)
			}
			for _, tc := range c.Delta.ToolCalls {
				call, ok := calls[tc.Index]
				if !ok {
					call = &chat.ToolCall{Type: "function"}
					calls[tc.Index] = call
				}
				if tc.ID != "" {
					call.ID = tc.ID
				}
				call.Function.Name += tc.Function.Name
				call.Function.Arguments += tc.Function.Arguments
			}
		}
	}
	reply.Text = text.String()
	for i := 0; i < len(calls); i++ {
		if c, ok := calls[i]; ok && c.Function.Name != "" {
			if c.ID == "" {
				c.ID = fmt.Sprintf("call_%d", i)
			}
			reply.Calls = append(reply.Calls, *c)
		}
	}
	if err := sc.Err(); err != nil {
		return reply, err
	}
	return reply, ctx.Err()
}

// apiErrorText is the message of an OpenAI-style error body.
func apiErrorText(raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
		return e.Error.Message
	}
	return strings.TrimSpace(string(raw))
}

// houseChat is the chat on the machine it lives on.
type houseChat struct {
	dir       string
	call      chatCaller
	tools     chatToolbox // nil for no tools
	shares    func() []string
	skills    func(ctx context.Context) []chat.Skill // nil for none
	files     chatFiles                              // nil: skills can't change files
	machines  func() []house.Machine
	providers func() []chatProvider
	agents    func() []houseAgent // nil for none
	now       func() time.Time

	api    http.Handler
	mu     sync.Mutex // the threads, settings and memory files, and the fields below
	ratios *chat.Ratios
	known  map[string]int
	runs   map[string]*chatRun // the answers being written, by thread
	// gen bumps when the chat steps down, gens[id] when a thread is
	// deleted, so a late answer or summary isn't kept.
	gen  int
	gens map[string]int
	// compacting names the thread being summarised; pending are the ones
	// waiting for it.
	compacting string
	pending    map[string]bool
	listed     map[string]listedThread // the list, kept in step with the files
	lastChange *chatChange             // the chat's last change to a file, for undo
	compacted  chan struct{}           // tests wait on it; nil otherwise
}

// listedThread is a thread's entry in the list, and the file it was read
// from, so only files that changed are read again.
type listedThread struct {
	info chat.ThreadInfo
	mod  time.Time
	size int64
}

// chatRun is the answer being written now.
type chatRun struct {
	cancel  context.CancelFunc
	model   string
	partial strings.Builder
	looked  []string
}

func newHouseChat(dir string, call chatCaller, machines func() []house.Machine, providers func() []chatProvider) *houseChat {
	if _, err := chat.Migrate(dir, time.Now().UTC()); err != nil {
		fmt.Printf("house chat: turning the conversation into the first thread: %v\n", err)
	}
	hc := &houseChat{dir: dir, call: call, machines: machines, providers: providers, now: time.Now,
		ratios: chat.NewRatios(chat.LoadSettings(dir).Ratios), known: map[string]int{},
		runs: map[string]*chatRun{}, gens: map[string]int{}, pending: map[string]bool{}, listed: map[string]listedThread{}}
	hc.api = hc.routes()
	return hc
}

func (hc *houseChat) folder() string { return chat.FolderPath(hc.dir) }

// threads lists every thread, most recently used first, reading only the
// files that changed since last time; hc.mu must be held. A thread's file
// can change outside the agent (jag chat here), so the list isn't trusted
// on its own.
func (hc *houseChat) threads() []chat.ThreadInfo {
	entries, _ := os.ReadDir(filepath.Join(hc.dir, chat.ThreadsDir))
	seen := map[string]bool{}
	var out []chat.ThreadInfo
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok || !chat.ValidThreadID(id) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		seen[id] = true
		l, ok := hc.listed[id]
		if !ok || !l.mod.Equal(fi.ModTime()) || l.size != fi.Size() {
			c, err := chat.LoadThread(hc.dir, id)
			if err != nil {
				continue
			}
			l = listedThread{info: c.Info(), mod: fi.ModTime(), size: fi.Size()}
			hc.listed[id] = l
		}
		out = append(out, l.info)
	}
	for id := range hc.listed {
		if !seen[id] {
			delete(hc.listed, id)
		}
	}
	chat.SortInfos(out)
	return out
}

// thread loads the thread id names; an empty id is the most recently used.
// chat.ErrNoThread when there is none. hc.mu must be held.
func (hc *houseChat) thread(id string) (chat.Conversation, error) {
	if id == "" {
		list := hc.threads()
		if len(list) == 0 {
			return chat.Conversation{}, chat.ErrNoThread
		}
		id = list[0].ID
	}
	return chat.LoadThread(hc.dir, id)
}

// newThread is a thread not yet on disk, with the model picked for new
// threads unless model is given. hc.mu must be held.
func (hc *houseChat) newThread(model string) chat.Conversation {
	now := hc.now().UTC()
	if model == "" {
		model = chat.LoadSettings(hc.dir).Model
	}
	return chat.Conversation{ID: chat.NewThreadID(now), Created: now, Updated: now, Model: model}
}

// saveRatios keeps what was learnt about each model's tokens; hc.mu must be
// held.
func (hc *houseChat) saveRatios() error {
	s := chat.LoadSettings(hc.dir)
	s.Ratios = hc.ratios.Snapshot()
	return chat.SaveSettings(hc.dir, s)
}

// models lists what the chat can use: models, then agents; hc.mu must be
// held.
func (hc *houseChat) models() []chatModel {
	models := chatModels(hc.machines(), hc.providers(), hc.known)
	if hc.agents == nil {
		return models
	}
	return withAgents(models, hc.agents())
}

// pick is the model the conversation uses: its choice, else the default.
// gone names a chosen model that is no longer in the house.
func pick(c chat.Conversation, models []chatModel) (m chatModel, gone string, ok bool) {
	if c.Model != "" {
		for _, m := range models {
			if m.ID == c.Model {
				return m, "", true
			}
		}
		gone = c.Model
	}
	m, ok = defaultChatModel(models)
	return m, gone, ok
}

// readsFolders says whether answers from m may read the shared folders:
// a model from the house that can call tools, with a context big enough to
// spare room for them. Hosted models get no tools, so the house's files
// don't leave it through the chat.
func (hc *houseChat) readsFolders(m chatModel) bool {
	return hc.tools != nil && canCallTools(m)
}

// houseSkills are the skills found in the shares; for house models only,
// since they come from the shares too.
func (hc *houseChat) houseSkills(ctx context.Context) []chat.Skill {
	if hc.skills == nil {
		return nil
	}
	return hc.skills(ctx)
}

// canCallTools: a house model that calls tools, with room for them.
func canCallTools(m chatModel) bool {
	return m.Hosted == "" && m.Tools && m.Context >= minToolContext
}

// shareNames are the house's shared folders, for the instructions.
func (hc *houseChat) shareNames() []string {
	if hc.shares == nil {
		return nil
	}
	return hc.shares()
}

// minToolContext is the smallest context the chat offers tools at: their
// definitions take about a tenth of 8k.
const minToolContext = 8192

func (hc *houseChat) handler() http.Handler { return hc.api }

func (hc *houseChat) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+houseChatPath+"state", hc.state)
	mux.HandleFunc("GET "+houseChatPath+"threads", hc.search)
	mux.HandleFunc("POST "+houseChatPath+"send", hc.send)
	mux.HandleFunc("POST "+houseChatPath+"stop", hc.stop)
	mux.HandleFunc("POST "+houseChatPath+"model", hc.setModel)
	mux.HandleFunc("POST "+houseChatPath+"rename", hc.rename)
	mux.HandleFunc("POST "+houseChatPath+"delete", hc.delete)
	mux.HandleFunc("POST "+houseChatPath+"clear", hc.delete) // pages from before threads
	mux.HandleFunc("POST "+houseChatPath+"save", hc.save)
	mux.HandleFunc("POST "+houseChatPath+"memory/add", hc.memoryAdd)
	mux.HandleFunc("POST "+houseChatPath+"memory/delete", hc.memoryDelete)
	mux.HandleFunc("POST "+houseChatPath+"memory/clear", hc.memoryClear)
	return mux
}

func chatJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func chatError(w http.ResponseWriter, status int, msg string) {
	chatJSON(w, status, map[string]string{"error": msg})
}

// threadError answers a thread that can't be loaded.
func threadError(w http.ResponseWriter, err error) {
	if errors.Is(err, chat.ErrNoThread) {
		chatError(w, http.StatusNotFound, err.Error())
		return
	}
	chatError(w, http.StatusInternalServerError, err.Error())
}

func readChatBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.ContentLength == 0 {
		return true // an empty body is an empty request
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4*maxChatMessage)).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		chatError(w, http.StatusBadRequest, "reading the request: "+err.Error())
		return false
	}
	return true
}

type chatShare struct {
	Name     string `json:"name"`
	Writable bool   `json:"writable"`
}

// state is the thread asked for (?thread=<id>; none is the most recently
// used), the list, memory and models. With ?thread=new, no thread: what a
// new one would start with.
func (hc *houseChat) state(w http.ResponseWriter, r *http.Request) {
	skillsCtx, cancelSkills := context.WithTimeout(r.Context(), 10*time.Second)
	skills := hc.houseSkills(skillsCtx)
	cancelSkills()
	hc.mu.Lock()
	defer hc.mu.Unlock()
	_ = os.MkdirAll(hc.folder(), 0o700) // so `jag share add` finds it
	want := r.URL.Query().Get("thread")
	var c chat.Conversation
	if want != "new" {
		var err error
		c, err = hc.thread(want)
		switch {
		case errors.Is(err, chat.ErrNoThread):
			c = chat.Conversation{}
		case err != nil:
			chatError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if c.ID == "" {
		c.Model = chat.LoadSettings(hc.dir).Model
	}
	facts, err := chat.ReadMemory(hc.folder())
	if err != nil {
		chatError(w, http.StatusInternalServerError, "reading memory: "+err.Error())
		return
	}
	answering := make([]string, 0, len(hc.runs))
	for id := range hc.runs {
		answering = append(answering, id)
	}
	sort.Strings(answering)
	models := hc.models()
	m, gone, ok := pick(c, models)
	out := map[string]any{
		"turns":      nonNil(c.Turns),
		"summarised": c.Summarised,
		"memory":     nonNil(facts),
		"models":     nonNil(models),
		"folder":     hc.folder(),
		"compacting": c.ID != "" && hc.compacting == c.ID,
		"skills":     nonNil(skills),
		"threads":    nonNil(hc.threads()),
		"answering":  answering,
	}
	if c.ID != "" {
		out["thread"] = c.Info()
	} else if want != "" && want != "new" {
		out["thread_gone"] = want
	}
	if gone != "" {
		out["model_gone"] = gone
	}
	if ok {
		ratio := hc.ratios.Get(m.ID)
		b := plan(m, ratio)
		out["model"] = m.ID
		out["context"] = m.Context
		out["reads_folders"] = hc.readsFolders(m)
		if len(skills) > 0 {
			// Whether this model gets the skills: whole, as a list it can
			// fetch from, or not at all (a hosted model, or a list too
			// long for a model that can't call tools).
			text, inline := chat.SkillsText(skills, b.Skills, ratio, canCallTools(m))
			use := "none"
			switch {
			case m.Agent != nil:
				use = "agent"
			case m.Hosted != "" || text == "":
			case inline:
				use = "whole"
			default:
				use = "list"
			}
			out["skills_use"] = use
		}
		out["memory_tokens"] = chat.MemoryTokens(facts, ratio)
		out["memory_room"] = b.Memory
		// Where the model starts seeing turns word for word, were the next
		// message short.
		probe := c
		probe.Turns = append(slices.Clone(c.Turns), chat.Turn{Role: "user", Content: "?"})
		if req, err := chat.Build(probe, facts, b, ratio, chat.Options{}); err == nil {
			out["seen_from"] = req.First
		}
	}
	if run := hc.runs[c.ID]; c.ID != "" && run != nil {
		out["busy"] = map[string]any{"model": run.model, "partial": run.partial.String(), "looked": slices.Clone(run.looked)}
	}
	if s, ok := sharedAs(hc.dir, hc.folder()); ok {
		out["share"] = s
	}
	chatJSON(w, http.StatusOK, out)
}

// maxFound is the most threads a search lists.
const maxFound = 100

// search lists the threads with every word of ?q= in their title or turns,
// most recently used first.
func (hc *houseChat) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	hc.mu.Lock()
	all, err := chat.LoadThreads(hc.dir)
	hc.mu.Unlock()
	if err != nil && len(all) == 0 {
		chatError(w, http.StatusInternalServerError, err.Error())
		return
	}
	found := []chat.ThreadInfo{}
	for _, c := range all {
		if chat.Matches(c, q) {
			found = append(found, c.Info())
			if len(found) == maxFound {
				break
			}
		}
	}
	chatJSON(w, http.StatusOK, map[string]any{"threads": found})
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// sharedAs is the share that lends the chat folder, if one does.
func sharedAs(dir, folder string) (chatShare, bool) {
	list, err := shares.Load(dir)
	if err != nil {
		return chatShare{}, false
	}
	want, err := filepath.EvalSymlinks(folder)
	if err != nil {
		want = folder
	}
	for _, s := range list {
		if s.Path == want || s.Path == folder {
			return chatShare{Name: s.Name, Writable: s.Writable}, true
		}
	}
	return chatShare{}, false
}

// send answers a message in a thread. With new, it starts a thread, with
// model if given; with no thread, it goes to the most recently used one (a
// page from before threads), or starts one when there is none.
func (hc *houseChat) send(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Thread string `json:"thread"`
		New    bool   `json:"new"`
		Model  string `json:"model"`
		Text   string `json:"text"`
	}
	if !readChatBody(w, r, &in) {
		return
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		chatError(w, http.StatusBadRequest, "the message is empty")
		return
	}
	if len([]rune(text)) > maxChatMessage {
		chatError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the message is longer than %d characters: shorten it", maxChatMessage))
		return
	}

	skillsCtx, cancelSkills := context.WithTimeout(context.Background(), 10*time.Second)
	skills := hc.houseSkills(skillsCtx)
	cancelSkills()

	hc.mu.Lock()
	var (
		c   chat.Conversation
		err error
	)
	if in.New {
		c = hc.newThread(in.Model)
	} else {
		c, err = hc.thread(in.Thread)
		if errors.Is(err, chat.ErrNoThread) && in.Thread == "" {
			c, err = hc.newThread(""), nil
		}
	}
	if err != nil {
		hc.mu.Unlock()
		threadError(w, err)
		return
	}
	if hc.runs[c.ID] != nil {
		hc.mu.Unlock()
		chatError(w, http.StatusConflict, "someone else is asking in this thread: wait for the answer, press Stop, or start a new thread")
		return
	}
	facts, err := chat.ReadMemory(hc.folder())
	if err != nil {
		hc.mu.Unlock()
		chatError(w, http.StatusInternalServerError, "reading memory: "+err.Error())
		return
	}
	m, gone, ok := pick(c, hc.models())
	if !ok || gone != "" {
		hc.mu.Unlock()
		msg := "there is no model in the house to chat with: approve one with `jag models approve <name>`"
		if gone != "" {
			msg = fmt.Sprintf("%s is no longer in the house: pick another model", gone)
		}
		chatError(w, http.StatusServiceUnavailable, msg)
		return
	}
	ratio := hc.ratios.Get(m.ID)
	b := plan(m, ratio)
	now := hc.now().UTC()
	if c.Title == "" {
		c.Title = chat.Title(text)
	}
	c.Turns = append(c.Turns, chat.Turn{Role: "user", Content: text, At: now})
	c.Updated = now

	// The shared folders, for this answer only: what the model reads isn't
	// kept in the conversation, so it doesn't fill the context later.
	var (
		toolSession chatToolSession
		tools       []chat.Tool
		opt         = chat.Options{Agent: m.Agent != nil}
	)
	if hc.readsFolders(m) {
		openCtx, cancelOpen := context.WithTimeout(context.Background(), 5*time.Second)
		toolSession, tools, err = hc.tools.Open(openCtx)
		cancelOpen()
		if err != nil {
			fmt.Printf("house chat: %v; answering without the shared folders\n", err)
		}
	}
	if m.Hosted == "" && m.Agent == nil && len(skills) > 0 {
		text, inline := chat.SkillsText(skills, b.Skills, ratio, canCallTools(m))
		opt.Skills = text
		if text != "" && !inline {
			tools = append(tools, chat.UseSkillTool)
		}
		if hc.files != nil && keepingAllowed(m, skills) {
			tools = append(tools, chat.KeepingTools...)
		}
	}
	if len(tools) > 0 {
		raw, _ := json.Marshal(tools)
		opt.ToolTokens = chat.Tokens(string(raw), ratio)
		if toolSession != nil {
			opt.Tools, opt.Shares = true, hc.shareNames()
		}
	}
	if toolSession != nil {
		defer toolSession.Close()
	}
	req, err := chat.Build(c, facts, b, ratio, opt)
	if err != nil {
		hc.mu.Unlock()
		chatError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := chat.SaveThread(hc.dir, c); err != nil {
		hc.mu.Unlock()
		chatError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The answer isn't tied to this page: a phone that locks keeps its
	// answer coming, and Stop from any page ends it.
	ctx, cancel := context.WithTimeout(context.Background(), chatAnswerLimit)
	run := &chatRun{cancel: cancel, model: m.ID}
	id := c.ID
	hc.runs[id] = run
	gen, tgen := hc.gen, hc.gens[id]
	hc.mu.Unlock()
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	event := func(name string, v any) {
		raw, _ := json.Marshal(v)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, raw)
		if flusher != nil {
			flusher.Flush()
		}
	}
	event("start", map[string]any{"model": m.ID, "seen_from": req.First, "thread": c.Info()})

	delta := func(piece string) {
		hc.mu.Lock()
		run.partial.WriteString(piece)
		hc.mu.Unlock()
		event("delta", map[string]string{"text": piece})
	}
	msgs, used := req.Messages, req.Tokens
	var (
		answer string
		prompt int
		looked []string
		uses   []chat.ToolUse
	)
	for round := 0; ; round++ {
		offer := tools
		if round == maxToolRounds {
			offer = nil // enough looking: answer now
		}
		var reply chatReply
		reply, err = hc.call.Stream(ctx, m.ID, msgs, b.Reply, offer, delta)
		if round == 0 {
			prompt = reply.Prompt
		}
		if answer != "" && reply.Text != "" && !strings.HasSuffix(answer, "\n\n") {
			answer += "\n\n" // what it said before looking, then the answer
			delta("\n\n")
		}
		answer += reply.Text
		if err != nil || len(reply.Calls) == 0 || len(offer) == 0 {
			break
		}
		msgs = append(msgs, chat.Message{Role: "assistant", Content: reply.Text, ToolCalls: reply.Calls})
		used += chat.Tokens(reply.Text, ratio) + 8
		for _, call := range reply.Calls {
			used += chat.Tokens(call.Function.Arguments, ratio) + 8
			what := lookedAt(call.Function.Name, call.Function.Arguments)
			looked = append(looked, what)
			hc.mu.Lock()
			run.looked = append(run.looked, what)
			hc.mu.Unlock()
			event("tool", map[string]string{"looked": what})
			// Whatever the tool returns must leave room for the answer.
			room := b.Prompt() - used - 64
			result := hc.runTool(ctx, toolSession, skills, call)
			result = fitToolResult(result, room, ratio)
			used += chat.Tokens(result, ratio) + 8
			msgs = append(msgs, chat.Message{Role: "tool", Content: result, ToolCallID: call.ID})
			uses = append(uses, chat.ToolUse{Call: call, Result: chat.KeptResult(result)})
		}
		if used >= b.Prompt()-256 {
			tools = nil // the context is full: the next reply must be the answer
		}
	}
	stopped := err != nil

	hc.mu.Lock()
	delete(hc.runs, id)
	if gen != hc.gen || tgen != hc.gens[id] {
		hc.mu.Unlock()
		event("error", map[string]string{"error": "the thread was deleted"})
		return
	}
	if prompt > 0 {
		chars := req.Chars
		if opt.ToolTokens > 0 {
			raw, _ := json.Marshal(tools)
			chars += len([]rune(string(raw)))
		}
		// An agent's prompt includes its own; its tools' definitions are
		// left out, which can only make the estimate more cautious.
		hc.ratios.Observe(m.ID, chars+m.prompt, prompt)
		if err := hc.saveRatios(); err != nil {
			fmt.Printf("house chat: keeping what was learnt about %s: %v\n", m.ID, err)
		}
	}
	c, loadErr := chat.LoadThread(hc.dir, id)
	var (
		turn    *chat.Turn
		saveErr = loadErr
	)
	if loadErr == nil && strings.TrimSpace(answer) != "" {
		c.Turns = append(c.Turns, chat.Turn{Role: "assistant", Content: answer, At: hc.now().UTC(), Model: m.ID, Stopped: stopped, Looked: looked, Tools: uses})
		c.Updated = hc.now().UTC()
		turn = &c.Turns[len(c.Turns)-1]
		saveErr = chat.SaveThread(hc.dir, c)
	}
	hc.mu.Unlock()

	switch {
	case saveErr != nil:
		event("error", map[string]string{"error": "saving the thread: " + saveErr.Error()})
	case err != nil && turn == nil:
		msg := err.Error()
		if errors.Is(err, context.Canceled) {
			msg = "stopped before the model answered"
		}
		event("error", map[string]string{"error": msg})
	default:
		event("done", map[string]any{"turn": turn})
	}
	go hc.compact(id)
}

// stop ends the answer in a thread; with no thread, every answer (a page
// from before threads, which had only one).
func (hc *houseChat) stop(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Thread string `json:"thread"`
	}
	if !readChatBody(w, r, &in) {
		return
	}
	hc.mu.Lock()
	for id, run := range hc.runs {
		if in.Thread == "" || in.Thread == id {
			run.cancel()
		}
	}
	hc.mu.Unlock()
	chatJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// runTool answers use_skill here, and sends the rest to the shared
// folders' tools.
func (hc *houseChat) runTool(ctx context.Context, session chatToolSession, skills []chat.Skill, call chat.ToolCall) string {
	if chat.IsKeepingTool(call.Function.Name) {
		return hc.keepFile(ctx, skills, call)
	}
	if call.Function.Name == chat.UseSkillTool.Function.Name {
		var in struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal([]byte(call.Function.Arguments), &in)
		s, ok := chat.FindSkill(skills, in.Name)
		if !ok {
			names := make([]string, 0, len(skills))
			for _, s := range skills {
				names = append(names, s.Name)
			}
			return fmt.Sprintf("There is no skill called %q. The skills are: %s.", in.Name, strings.Join(names, ", "))
		}
		return "Skill " + s.Name + ": " + s.Description + "\n" + s.Body
	}
	if session == nil {
		return fmt.Sprintf("The house chat can't use %s here.", call.Function.Name)
	}
	return session.Call(ctx, call.Function.Name, call.Function.Arguments)
}

// fitToolResult cuts what a tool returned to room tokens, saying so, so a
// big file can't push the answer out of the model's context.
func fitToolResult(result string, room int, ratio float64) string {
	if chat.Tokens(result, ratio) <= room {
		return result
	}
	const note = "\n(cut here: the rest doesn't fit this model's context. Answer from what is above, and say it was cut.)"
	keep := int(float64(room)*ratio) - len(note)
	if keep <= 0 {
		return "(there is no room left in this model's context to read more. Answer from what you have.)"
	}
	return string([]rune(result)[:min(keep, len([]rune(result)))]) + note
}

// thinking matches a reasoning model's thoughts written into its answer.
var thinking = regexp.MustCompile(`(?s)<think>.*?</think>`)

// compact folds a thread's older turns into its summary, one summarising
// request at a time for the whole chat, until the thread no longer needs
// it. It runs after an answer; a new message arriving meanwhile is built
// without those turns instead. A thread asked for while another is being
// summarised waits its turn.
func (hc *houseChat) compact(id string) {
	defer func() {
		if hc.compacted != nil {
			hc.compacted <- struct{}{}
		}
	}()
	if id == "" {
		return
	}
	hc.mu.Lock()
	hc.pending[id] = true
	if hc.compacting != "" {
		hc.mu.Unlock()
		return
	}
	for {
		next := ""
		for p := range hc.pending {
			if next == "" || p < next {
				next = p
			}
		}
		delete(hc.pending, next)
		hc.compacting = next
		if next == "" {
			hc.mu.Unlock()
			return
		}
		c, err := chat.LoadThread(hc.dir, next)
		facts, _ := chat.ReadMemory(hc.folder())
		m, _, ok := pick(c, hc.models())
		if err != nil || !ok {
			continue
		}
		ratio := hc.ratios.Get(m.ID)
		b := plan(m, ratio)
		step, need := chat.NextCompaction(c, chat.MemoryTokens(facts, ratio), b, ratio)
		if !need || summariser(m) == "" {
			continue
		}
		msgs := chat.SummaryRequest(c.Summary, c.Turns[step.From:step.Upto], b, ratio)
		gen, tgen := hc.gen, hc.gens[next]
		hc.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), chatAnswerLimit)
		reply, err := hc.call.Stream(ctx, summariser(m), msgs, b.Summary, nil, func(string) {})
		cancel()
		summary := strings.TrimSpace(thinking.ReplaceAllString(reply.Text, ""))

		hc.mu.Lock()
		if err != nil || summary == "" || gen != hc.gen || tgen != hc.gens[next] {
			if err != nil {
				fmt.Printf("house chat: summarising older turns with %s failed: %v\n", summariser(m), err)
			}
			continue
		}
		c, err = chat.LoadThread(hc.dir, next)
		if err != nil || c.Summarised != step.From || len(c.Turns) < step.Upto {
			continue
		}
		c.Summary, c.Summarised = summary, step.Upto
		if chat.SaveThread(hc.dir, c) == nil {
			hc.pending[next] = true // until it no longer needs it
		}
	}
}

// setModel picks the model for a thread, and for threads started after it.
// Thread "new" is only for new threads; no thread is the most recently used
// (a page from before threads).
func (hc *houseChat) setModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Thread string `json:"thread"`
		Model  string `json:"model"`
	}
	if !readChatBody(w, r, &in) {
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if in.Model != "" && !slices.ContainsFunc(hc.models(), func(m chatModel) bool { return m.ID == in.Model }) {
		chatError(w, http.StatusBadRequest, fmt.Sprintf("%s isn't a model the chat can use: see the list on the page", in.Model))
		return
	}
	s := chat.LoadSettings(hc.dir)
	s.Model = in.Model
	if err := chat.SaveSettings(hc.dir, s); err != nil {
		chatError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// A smaller model may need a shorter summary; with no thread there is
	// nothing to summarise, and compact says so at once.
	var c chat.Conversation
	defer func() { go hc.compact(c.ID) }()
	if in.Thread == "new" {
		chatJSON(w, http.StatusOK, map[string]string{"model": in.Model})
		return
	}
	c, err := hc.thread(in.Thread)
	if errors.Is(err, chat.ErrNoThread) && in.Thread == "" {
		chatJSON(w, http.StatusOK, map[string]string{"model": in.Model})
		return
	}
	if err != nil {
		threadError(w, err)
		return
	}
	c.Model = in.Model
	if err := chat.SaveThread(hc.dir, c); err != nil {
		chatError(w, http.StatusInternalServerError, err.Error())
		return
	}
	chatJSON(w, http.StatusOK, map[string]string{"model": in.Model})
}

func (hc *houseChat) rename(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Thread string `json:"thread"`
		Title  string `json:"title"`
	}
	if !readChatBody(w, r, &in) {
		return
	}
	title, err := chat.CleanTitle(in.Title)
	if err != nil {
		chatError(w, http.StatusBadRequest, err.Error())
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	c, err := chat.LoadThread(hc.dir, in.Thread)
	if err != nil {
		threadError(w, err)
		return
	}
	c.Title = title
	if err := chat.SaveThread(hc.dir, c); err != nil {
		chatError(w, http.StatusInternalServerError, err.Error())
		return
	}
	chatJSON(w, http.StatusOK, c.Info())
}

// delete deletes a thread from disk, ending its answer; with no thread, the
// most recently used (Clear, on a page from before threads).
func (hc *houseChat) delete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Thread string `json:"thread"`
	}
	if !readChatBody(w, r, &in) {
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	c, err := hc.thread(in.Thread)
	if errors.Is(err, chat.ErrNoThread) && in.Thread == "" {
		chatJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if err != nil {
		threadError(w, err)
		return
	}
	if run := hc.runs[c.ID]; run != nil {
		run.cancel()
	}
	hc.gens[c.ID]++
	if err := chat.DeleteThread(hc.dir, c.ID); err != nil {
		threadError(w, err)
		return
	}
	chatJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (hc *houseChat) save(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Thread string `json:"thread"`
	}
	if !readChatBody(w, r, &in) {
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	c, err := hc.thread(in.Thread)
	if errors.Is(err, chat.ErrNoThread) && in.Thread == "" {
		chatError(w, http.StatusBadRequest, "there is nothing to save yet")
		return
	}
	if err != nil {
		threadError(w, err)
		return
	}
	name, err := chat.SaveChat(hc.folder(), c.Turns, hc.now())
	if err != nil {
		chatError(w, http.StatusBadRequest, err.Error())
		return
	}
	chatJSON(w, http.StatusOK, map[string]string{"file": name, "path": filepath.Join(hc.folder(), name)})
}

func (hc *houseChat) memoryAdd(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Thread string `json:"thread"`
		Text   string `json:"text"`
	}
	if !readChatBody(w, r, &in) {
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	f, err := chat.CleanFact(in.Text)
	if err != nil {
		chatError(w, http.StatusBadRequest, err.Error())
		return
	}
	facts, err := chat.ReadMemory(hc.folder())
	if err != nil {
		chatError(w, http.StatusInternalServerError, "reading memory: "+err.Error())
		return
	}
	if slices.Contains(facts, f) {
		chatJSON(w, http.StatusOK, map[string]string{"fact": f})
		return
	}
	// Memory goes into every thread; it must fit the model of the one in
	// view, or of new threads.
	c, err := hc.thread(in.Thread)
	if err != nil {
		c = chat.Conversation{Model: chat.LoadSettings(hc.dir).Model}
	}
	if m, _, ok := pick(c, hc.models()); ok {
		b := plan(m, hc.ratios.Get(m.ID))
		if n := chat.MemoryTokens(append(facts, f), hc.ratios.Get(m.ID)); n > b.Memory {
			chatError(w, http.StatusUnprocessableEntity, fmt.Sprintf("memory is full for %s (%s context): delete a fact, or pick a model with a bigger context", m.ID, tokensShort(m.Context)))
			return
		}
	}
	if _, err := chat.AddFact(hc.folder(), f); err != nil {
		chatError(w, http.StatusInternalServerError, err.Error())
		return
	}
	chatJSON(w, http.StatusOK, map[string]string{"fact": f})
}

func (hc *houseChat) memoryDelete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Fact string `json:"fact"`
	}
	if !readChatBody(w, r, &in) {
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if err := chat.DeleteFact(hc.folder(), in.Fact); err != nil {
		chatError(w, http.StatusNotFound, err.Error())
		return
	}
	chatJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (hc *houseChat) memoryClear(w http.ResponseWriter, r *http.Request) {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if err := chat.ClearMemory(hc.folder()); err != nil {
		chatError(w, http.StatusInternalServerError, err.Error())
		return
	}
	chatJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// The agent's house chat, set when it starts.
var houseChatHere *houseChat

func startHouseChat(dir string, lanPort int, id *identity.Identity, store *home.Store) *houseChat {
	hc := newHouseChat(dir,
		aiLocal{base: fmt.Sprintf("http://127.0.0.1:%d", lanPort), client: &http.Client{}},
		func() []house.Machine { return approvedOnly(loadHouse().All(), approvalList) },
		chatProviders)
	cache := &skillsCache{find: func(ctx context.Context) []chat.Skill { return findHouseSkills(ctx, id, store) }}
	hc.skills = func(ctx context.Context) []chat.Skill { return cache.Get(ctx, time.Now()) }
	hc.files = shareFiles{id: id, store: store}
	hc.agents = func() []houseAgent { return houseAgents(loadHouse()) }
	hc.shares = func() []string {
		d, err := identity.StateDir()
		if err != nil {
			return nil
		}
		var names []string
		for _, s := range houseShares(d, loadHouse()) {
			names = append(names, s.Name)
		}
		return names
	}
	hc.tools = mcpToolbox{
		endpoint: fmt.Sprintf("http://127.0.0.1:%d%s", lanPort, mcpPath),
		available: func() bool {
			d, err := identity.StateDir()
			return err == nil && len(houseShares(d, loadHouse())) > 0
		},
	}
	agentShareTools = func(client string, only []string) chatToolbox {
		box := hc.tools.(mcpToolbox)
		box.client, box.only = client, only
		return box
	}
	houseChatHere = hc
	return hc
}

// houseAgents are the house's agents: this machine's, then each reachable
// peer's, as /v1/models lists them.
func houseAgents(snap house.Snapshot) []houseAgent {
	var out []houseAgent
	if dir, err := identity.StateDir(); err == nil {
		for _, i := range agents.Infos(dir, nil) {
			out = append(out, houseAgent{i, snap.Self.Name})
		}
	}
	for _, m := range sortedPeers(snap) {
		if !m.Reachable || m.Incompatible {
			continue
		}
		for _, i := range m.Inventory.Agents {
			out = append(out, houseAgent{i, m.Name})
		}
	}
	return out
}

func chatProviders() []chatProvider {
	var out []chatProvider
	for _, p := range hostedConfig().Providers {
		out = append(out, chatProvider{name: p.Name, models: p.Models, context: p.Context, maxReply: p.MaxOutputTokens})
	}
	return out
}

// chatEntry serves the chat's API on a port: here when the chat lives here,
// otherwise forwarded to the machine it lives on, when forward is set (the
// LAN port; the secured port never forwards again). The name holder claims
// the chat on its first change, when nobody holds it yet.
func chatEntry(id *identity.Identity, store *home.Store, forward bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hc := houseChatHere
		dir, err := identity.StateDir()
		if hc == nil || err != nil {
			chatError(w, http.StatusServiceUnavailable, "the house chat starts with the agent: run `jag up`")
			return
		}
		mine := loadChatClaim(dir)
		target, claimed := chatHome(loadHouse(), mine)
		if target.Self {
			if !claimed && r.Method == http.MethodPost {
				if err := writeChatClaim(dir, time.Now()); err != nil {
					chatError(w, http.StatusInternalServerError, "taking on the house chat: "+err.Error())
					return
				}
			}
			hc.handler().ServeHTTP(w, r)
			return
		}
		if !forward {
			chatError(w, http.StatusConflict, fmt.Sprintf("the house chat isn't on this machine: it is on %s", target.Name))
			return
		}
		if !target.Reachable {
			chatError(w, http.StatusServiceUnavailable, fmt.Sprintf("the house chat lives on %s, which is away: it comes back when %s does", target.Name, target.Name))
			return
		}
		proxy, err := chatProxy(id, store, target)
		if err != nil {
			chatError(w, http.StatusBadGateway, err.Error())
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// chatProxy forwards to the chat's machine over mutual TLS, streaming.
func chatProxy(id *identity.Identity, store *home.Store, target house.Machine) (*httputil.ReverseProxy, error) {
	peer, err := store.Get(target.MachineID)
	if err != nil {
		return nil, err
	}
	if peer.Trust != home.Approved || !peer.Verified() || len(peer.Addrs) == 0 {
		return nil, fmt.Errorf("%s, which holds the house chat, is not a reachable approved machine", peer.Name)
	}
	client, err := peerHTTPClient(id, ed25519.PublicKey(peer.PublicKey), 0)
	if err != nil {
		return nil, err
	}
	addr := peerFilesAddr(peer)
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{Scheme: "https", Host: addr, Path: pr.In.URL.Path, RawQuery: pr.In.URL.RawQuery}
			pr.Out.Host = ""
		},
		Transport:     client.Transport,
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode != http.StatusNotFound || strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
				return nil
			}
			resp.Body.Close()
			msg, _ := json.Marshal(map[string]string{"error": fmt.Sprintf("%s holds the house chat but runs an older Jaggery without it: on %s, run `jag update`", peer.Name, peer.Name)})
			resp.StatusCode, resp.Status = http.StatusBadGateway, "502 Bad Gateway"
			resp.Header = http.Header{"Content-Type": {"application/json"}}
			resp.Body = io.NopCloser(bytes.NewReader(msg))
			resp.ContentLength = int64(len(msg))
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			chatError(w, http.StatusBadGateway, fmt.Sprintf("reaching %s, which holds the house chat: %v", peer.Name, err))
		},
	}, nil
}
