package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jaggery-dev/jaggery/internal/airuntime"
	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/inventory"
	"github.com/jaggery-dev/jaggery/internal/secure"
	"github.com/jaggery-dev/jaggery/internal/shares"
)

func TestChatHome(t *testing.T) {
	early, late := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	snap := house.Snapshot{
		Self: house.Machine{MachineID: "b", Name: "laptop", Reachable: true, Inventory: inventory.Report{OS: "linux", Laptop: true, Version: "0.8.0"}},
		Peers: []house.Machine{
			{MachineID: "a", Name: "nas", Trust: home.Approved, Reachable: true, Inventory: inventory.Report{OS: "linux", ServesWeb: true, Version: "0.8.0"}},
		},
	}
	if m, claimed := chatHome(snap, nil); claimed || m.Name != "nas" {
		t.Errorf("nobody holds it: got %s, claimed %v; want the name holder, nas", m.Name, claimed)
	}
	snap.Peers[0].Inventory.ChatSince = &early
	if m, claimed := chatHome(snap, nil); !claimed || m.Name != "nas" {
		t.Errorf("nas holds it: got %s, %v", m.Name, claimed)
	}
	if m, _ := chatHome(snap, &late); !m.Self {
		t.Errorf("this machine's newer claim wins: got %s", m.Name)
	}
	snap.Peers[0].Inventory.ChatSince = &late
	if m, _ := chatHome(snap, &early); m.Name != "nas" {
		t.Errorf("nas's newer claim wins: got %s", m.Name)
	}
}

func machine(name string, self, reachable bool, models ...airuntime.Model) house.Machine {
	return house.Machine{MachineID: name + "-id", Name: name, Self: self, Reachable: reachable,
		Inventory: inventory.Report{Runtimes: []airuntime.Runtime{{Kind: airuntime.Ollama, Models: models}}}}
}

func TestChatModels(t *testing.T) {
	known := map[string]int{}
	machines := []house.Machine{
		machine("laptop", true, true,
			airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192, SizeBytes: 2 << 30},
			airuntime.Model{Name: "nomic-embed-text", Capabilities: []string{"embedding"}},
			airuntime.Model{Name: "unapproved", Pending: true}),
		machine("desktop", false, true,
			airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 65536},
			airuntime.Model{Name: "big:30b", SizeBytes: 18 << 30}),
		machine("nas", false, false, airuntime.Model{Name: "away:1b"}),
	}
	providers := []chatProvider{{name: "example", models: []string{"big-model", "other"}, context: map[string]int{"big-model": 131072}, maxReply: 1024}}
	got := map[string]chatModel{}
	var order []string
	for _, m := range chatModels(machines, providers, known) {
		got[m.ID] = m
		order = append(order, m.ID)
	}
	if strings.Join(order, ",") != "big:30b,qwen3:4b,example/big-model,example/other" {
		t.Fatalf("models: %v", order)
	}
	if m := got["qwen3:4b"]; m.Context != 8192 || !m.Loaded || strings.Join(m.Machines, ",") != "desktop,laptop" {
		t.Errorf("a model on two machines plans for the smaller context: %+v", m)
	}
	if got["big:30b"].Context != chat.UnknownContext {
		t.Errorf("not loaded anywhere: %+v", got["big:30b"])
	}
	if m := got["example/big-model"]; m.Context != 131072 || m.Hosted != "example" || m.MaxReply != 1024 {
		t.Errorf("hosted: %+v", m)
	}
	if got["example/other"].Context != chat.UnknownContext {
		t.Errorf("hosted without a context: %+v", got["example/other"])
	}
	if d, _ := defaultChatModel(chatModels(machines, providers, known)); d.ID != "qwen3:4b" {
		t.Errorf("default: %s, want the loaded house model", d.ID)
	}
	// Loaded but its runtime stopped saying its context: the last one seen.
	machines[0].Inventory.Runtimes[0].Models[0].ContextTokens = 0
	machines[1].Inventory.Runtimes[0].Models[0].ContextTokens = 0
	for _, m := range chatModels(machines, providers, known) {
		if m.ID == "qwen3:4b" && m.Context != 8192 {
			t.Errorf("remembered context: got %d", m.Context)
		}
	}
}

// fakeModel answers chat requests and records them.
type fakeModel struct {
	mu      sync.Mutex
	asked   [][]chat.Message
	answer  string
	prompt  int
	block   chan struct{} // when set, an answer waits for it or its context
	summary string
	calls   []chat.ToolCall // asked for in turn, while tools are offered
	offered []int           // how many tools each request offered
	models  []string        // the model each request went to
}

func (f *fakeModel) Stream(ctx context.Context, model string, msgs []chat.Message, maxTokens int, tools []chat.Tool, delta func(string)) (chatReply, error) {
	f.mu.Lock()
	f.asked = append(f.asked, msgs)
	f.offered = append(f.offered, len(tools))
	f.models = append(f.models, model)
	block := f.block
	calls := f.calls
	if len(tools) > 0 && len(calls) > 0 {
		f.calls = f.calls[1:]
	}
	f.mu.Unlock()
	if strings.HasPrefix(msgs[0].Content, "You keep a running summary") {
		return chatReply{Text: f.summary}, nil
	}
	if len(tools) > 0 && len(calls) > 0 {
		return chatReply{Calls: []chat.ToolCall{calls[0]}, Prompt: f.prompt}, nil
	}
	delta("Hello")
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return chatReply{Text: "Hello"}, ctx.Err()
		}
	}
	rest := strings.TrimPrefix(f.answer, "Hello")
	if rest != "" {
		delta(rest)
	}
	return chatReply{Text: f.answer, Prompt: f.prompt}, nil
}

func (f *fakeModel) last() []chat.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[len(f.asked)-1]
}

func testHouseChat(t *testing.T, context int) (*houseChat, *fakeModel, http.Handler) {
	t.Helper()
	fake := &fakeModel{answer: "Hello, Alex.", prompt: 100}
	machines := []house.Machine{machine("laptop", true, true, airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: context})}
	hc := newHouseChat(t.TempDir(), fake, func() []house.Machine { return machines }, func() []chatProvider { return nil })
	hc.compacted = make(chan struct{}, 100)
	return hc, fake, hc.handler()
}

// latestThread is the most recently used thread.
func latestThread(dir string) (chat.Conversation, error) {
	list, err := chat.LoadThreads(dir)
	if len(list) == 0 {
		return chat.Conversation{}, errors.Join(chat.ErrNoThread, err)
	}
	return list[0], err
}

func chatDo(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, houseChatPath+path, strings.NewReader(body)))
	return rec
}

func chatState(t *testing.T, h http.Handler) map[string]any {
	t.Helper()
	rec := chatDo(h, http.MethodGet, "state", "")
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("state: %v: %s", err, rec.Body)
	}
	return out
}

func TestHouseChatSend(t *testing.T) {
	hc, fake, h := testHouseChat(t, 8192)
	if rec := chatDo(h, http.MethodPost, "memory/add", `{"text":"Alex is vegetarian"}`); rec.Code != http.StatusOK {
		t.Fatalf("add fact: %d %s", rec.Code, rec.Body)
	}
	rec := chatDo(h, http.MethodPost, "send", `{"text":"What's for dinner?"}`)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "event: delta") || !strings.Contains(body, "event: done") {
		t.Fatalf("send: %d %s", rec.Code, body)
	}
	<-hc.compacted
	msgs := fake.last()
	if !strings.Contains(msgs[0].Content, "Alex is vegetarian") || msgs[len(msgs)-1].Content != "What's for dinner?" {
		t.Errorf("request: %+v", msgs)
	}
	st := chatState(t, h)
	turns := st["turns"].([]any)
	if len(turns) != 2 || turns[1].(map[string]any)["content"] != "Hello, Alex." || st["model"] != "qwen3:4b" || st["context"] != float64(8192) {
		t.Errorf("state: %+v", st)
	}
	if chat.LoadSettings(hc.dir).Ratios["qwen3:4b"] == 0 {
		t.Error("the runtime's token count didn't correct the estimate")
	}
	if chatDo(h, http.MethodPost, "send", `{"text":"  "}`).Code != http.StatusBadRequest {
		t.Error("sent an empty message")
	}
}

func TestHouseChatBusyAndStop(t *testing.T) {
	hc, fake, h := testHouseChat(t, 8192)
	fake.block = make(chan struct{})
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- chatDo(h, http.MethodPost, "send", `{"text":"Tell me a long story"}`) }()
	for {
		hc.mu.Lock()
		busy := false
		for _, run := range hc.runs {
			busy = run.partial.Len() > 0
		}
		hc.mu.Unlock()
		if busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if busy := chatState(t, h)["busy"].(map[string]any); busy["partial"] != "Hello" {
		t.Errorf("another page sees the answer so far: %+v", busy)
	}
	if rec := chatDo(h, http.MethodPost, "send", `{"text":"me too"}`); rec.Code != http.StatusConflict {
		t.Errorf("a second question at once: %d", rec.Code)
	}
	chatDo(h, http.MethodPost, "stop", "")
	<-done
	<-hc.compacted
	c, _ := latestThread(hc.dir)
	if len(c.Turns) != 2 || !c.Turns[1].Stopped || c.Turns[1].Content != "Hello" {
		t.Errorf("a stopped answer is kept as far as it got: %+v", c.Turns)
	}
}

func TestHouseChatMemory(t *testing.T) {
	hc, _, h := testHouseChat(t, 4096)
	for i := range 3 {
		if rec := chatDo(h, http.MethodPost, "memory/add", `{"text":"fact `+string(rune('a'+i))+` `+strings.Repeat("x", 200)+`"}`); rec.Code != http.StatusOK {
			t.Fatalf("add %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := chatDo(h, http.MethodPost, "memory/add", `{"text":"one more `+strings.Repeat("y", 400)+`"}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "memory is full") {
		t.Errorf("memory over a 4k model's room: %d %s", rec.Code, rec.Body)
	}
	facts, _ := chat.ReadMemory(hc.folder())
	if rec := chatDo(h, http.MethodPost, "memory/delete", `{"fact":"`+facts[0]+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if got := chatState(t, h)["memory"].([]any); len(got) != 2 {
		t.Errorf("after delete: %v", got)
	}
	chatDo(h, http.MethodPost, "memory/clear", "")
	if _, err := os.Stat(filepath.Join(hc.folder(), chat.MemoryFile)); !os.IsNotExist(err) {
		t.Errorf("memory.md after clearing: %v", err)
	}
}

func TestHouseChatSaveClearAndModel(t *testing.T) {
	hc, _, h := testHouseChat(t, 8192)
	chatDo(h, http.MethodPost, "send", `{"text":"Plan Friday"}`)
	<-hc.compacted
	rec := chatDo(h, http.MethodPost, "save", "")
	var saved struct{ File, Path string }
	_ = json.Unmarshal(rec.Body.Bytes(), &saved)
	if _, err := os.Stat(saved.Path); err != nil || !strings.HasPrefix(saved.File, chat.SavedDir+string(filepath.Separator)) {
		t.Fatalf("save: %s %v", rec.Body, err)
	}
	if rec := chatDo(h, http.MethodPost, "model", `{"model":"nope"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a model not in the house: %d", rec.Code)
	}
	if rec := chatDo(h, http.MethodPost, "model", `{"model":"qwen3:4b"}`); rec.Code != http.StatusOK {
		t.Errorf("set model: %d %s", rec.Code, rec.Body)
	}
	<-hc.compacted
	chatDo(h, http.MethodPost, "clear", "")
	if list, _ := chat.LoadThreads(hc.dir); len(list) != 0 {
		t.Errorf("after clearing, from a page before threads: %+v", list)
	}
	if s := chat.LoadSettings(hc.dir); s.Model != "qwen3:4b" {
		t.Errorf("the model for new threads: %+v", s)
	}
	if _, err := os.Stat(saved.Path); err != nil {
		t.Error("clearing the conversation deleted a saved chat")
	}
}

// At 4k, a long conversation gets summarised after the answers, and the
// next request carries the summary instead of the oldest turns.
func TestHouseChatSummarises(t *testing.T) {
	hc, fake, h := testHouseChat(t, 4096)
	fake.answer = "Hello. " + strings.Repeat("Here is a long answer. ", 40)
	fake.summary = "They are planning a trip to the coast."
	for i := range 12 {
		rec := chatDo(h, http.MethodPost, "send", `{"text":"Question `+string(rune('a'+i))+` `+strings.Repeat("more detail ", 20)+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("turn %d: %d %s", i, rec.Code, rec.Body)
		}
		<-hc.compacted
	}
	c, _ := latestThread(hc.dir)
	if c.Summarised == 0 || c.Summary != fake.summary {
		t.Fatalf("never summarised: %d turns, summarised %d", len(c.Turns), c.Summarised)
	}
	chatDo(h, http.MethodPost, "send", `{"text":"Where were we?"}`)
	<-hc.compacted
	if !strings.Contains(fake.last()[0].Content, "trip to the coast") {
		t.Errorf("the summary isn't in the next request: %q", fake.last()[0].Content)
	}
}

// The chat lives on nas; desktop's page reaches it over mutual TLS, answers
// stream through, and desktop says so plainly when nas is away.
func TestHouseChatForwardsToItsMachine(t *testing.T) {
	desktop, nas := newIdentity(t, "desktop"), newIdentity(t, "nas")
	desktopDir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", desktopDir)

	nasChat, fake, _ := testHouseChat(t, 8192)
	tlsCfg, err := secure.ServerConfig(nas, approveAll{})
	if err != nil {
		t.Fatal(err)
	}
	holder := httptest.NewUnstartedServer(nasChat.handler())
	holder.TLS = tlsCfg
	holder.StartTLS()
	defer holder.Close()
	saved := peerFilesAddr
	peerFilesAddr = func(home.Peer) string { return holder.Listener.Addr().String() }
	defer func() { peerFilesAddr = saved }()

	store, err := home.Open(desktopDir)
	if err != nil {
		t.Fatal(err)
	}
	obs := home.Observation{MachineID: nas.ID, Name: "nas", Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}
	if _, err := store.Adopt(obs, nas.PublicKey, home.Approved, time.Now()); err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-time.Hour)
	snap := house.Snapshot{
		Self:  house.Machine{MachineID: desktop.ID, Name: "desktop", Self: true, Reachable: true},
		Peers: []house.Machine{{MachineID: nas.ID, Name: "nas", Trust: home.Approved, Reachable: true, Inventory: inventory.Report{ChatSince: &since}}},
	}
	if err := house.Save(desktopDir, snap); err != nil {
		t.Fatal(err)
	}
	savedHere := houseChatHere
	houseChatHere, _, _ = testHouseChat(t, 8192) // desktop's own, unused
	defer func() { houseChatHere = savedHere }()

	entry := chatEntry(desktop, store, true)
	rec := chatDo(entry, http.MethodPost, "send", `{"text":"Hello from the desktop"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: done") {
		t.Fatalf("forwarded send: %d %s", rec.Code, rec.Body)
	}
	<-nasChat.compacted
	if fake.last()[len(fake.last())-1].Content != "Hello from the desktop" {
		t.Error("the question didn't reach nas's model")
	}
	if c, _ := latestThread(nasChat.dir); len(c.Turns) != 2 {
		t.Errorf("nas's conversation: %+v", c.Turns)
	}
	if _, err := os.Stat(filepath.Join(desktopDir, chatClaimFile)); !os.IsNotExist(err) {
		t.Error("desktop claimed the chat while forwarding")
	}

	snap.Peers[0].Reachable = false
	_ = house.Save(desktopDir, snap)
	rec = chatDo(entry, http.MethodGet, "state", "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "lives on nas, which is away") {
		t.Errorf("nas away: %d %s", rec.Code, rec.Body)
	}
	// The secured port never forwards again.
	snap.Peers[0].Reachable = true
	_ = house.Save(desktopDir, snap)
	if rec := chatDo(chatEntry(desktop, store, false), http.MethodGet, "state", ""); rec.Code != http.StatusConflict {
		t.Errorf("secured port forwarded: %d", rec.Code)
	}
}

// Nobody holds the chat: the name holder takes it on at its first change,
// and steps down once another machine takes it on later.
func TestHouseChatClaimAndStepDown(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	self := house.Machine{MachineID: "a", Name: "nas", Self: true, Reachable: true}
	if err := house.Save(dir, house.Snapshot{Self: self}); err != nil {
		t.Fatal(err)
	}
	savedHere := houseChatHere
	hc, _, _ := testHouseChat(t, 8192)
	hc.dir = dir
	houseChatHere = hc
	defer func() { houseChatHere = savedHere }()

	entry := chatEntry(nil, nil, true)
	chatDo(entry, http.MethodGet, "state", "")
	if loadChatClaim(dir) != nil {
		t.Error("reading the chat claimed it")
	}
	if rec := chatDo(entry, http.MethodPost, "memory/add", `{"text":"The house is in Leeds"}`); rec.Code != http.StatusOK {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	mine := loadChatClaim(dir)
	if mine == nil {
		t.Fatal("the first change didn't claim the chat")
	}

	later := mine.Add(time.Minute)
	_ = house.Save(dir, house.Snapshot{Self: self, Peers: []house.Machine{{MachineID: "b", Name: "desktop", Trust: home.Approved, Reachable: true, Inventory: inventory.Report{ChatSince: &later}}}})
	chatStepDown(dir)
	if loadChatClaim(dir) != nil {
		t.Error("still claims the chat after desktop took it on")
	}
	if facts, _ := chat.ReadMemory(chat.FolderPath(dir)); len(facts) != 0 {
		t.Errorf("this machine kept its copy of memory: %v", facts)
	}
}

type fakeToolbox struct {
	result string
	asked  []string
}

func (f *fakeToolbox) Open(context.Context) (chatToolSession, []chat.Tool, error) {
	return f, []chat.Tool{{Type: "function", Function: chat.ToolFunction{Name: "read_file", Description: "Read a file", Parameters: map[string]any{"type": "object"}}}}, nil
}
func (f *fakeToolbox) Call(_ context.Context, name, args string) string {
	f.asked = append(f.asked, name+" "+args)
	return f.result
}
func (f *fakeToolbox) Close() {}

func readCall(path string) chat.ToolCall {
	c := chat.ToolCall{ID: "call_1", Type: "function"}
	c.Function.Name = "read_file"
	c.Function.Arguments = `{"share":"recipes","path":"` + path + `"}`
	return c
}

func TestHouseChatReadsFolders(t *testing.T) {
	hc, fake, h := testHouseChat(t, 8192)
	hc.machines = func() []house.Machine {
		return []house.Machine{machine("laptop", true, true, airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192, Capabilities: []string{"completion", "tools"}})}
	}
	box := &fakeToolbox{result: "Pasta: 200 g penne, a tin of tomatoes, basil."}
	hc.tools = box
	fake.calls = []chat.ToolCall{readCall("pasta.md")}

	if !chatState(t, h)["reads_folders"].(bool) {
		t.Fatal("a house model that calls tools should read the folders")
	}
	rec := chatDo(h, http.MethodPost, "send", `{"text":"What's in our pasta recipe?"}`)
	<-hc.compacted
	if !strings.Contains(rec.Body.String(), "event: tool") || !strings.Contains(rec.Body.String(), "read_file recipes/pasta.md") {
		t.Errorf("the page isn't told what was read: %s", rec.Body)
	}
	last := fake.last()
	if got := last[len(last)-1]; got.Role != "tool" || !strings.Contains(got.Content, "penne") || got.ToolCallID != "call_1" {
		t.Errorf("the tool's result didn't go back to the model: %+v", got)
	}
	if !strings.Contains(last[0].Content, chat.ToolInstructions) {
		t.Error("the instructions don't mention the folders")
	}
	c, _ := latestThread(hc.dir)
	turn := c.Turns[len(c.Turns)-1]
	if len(turn.Looked) != 1 || turn.Looked[0] != "read_file recipes/pasta.md" {
		t.Errorf("the answer doesn't say what it read: %+v", turn)
	}
	for _, tn := range c.Turns {
		if strings.Contains(tn.Content, "penne") && tn.Role != "assistant" {
			t.Error("the file's contents were kept in the conversation")
		}
	}

	// A file far bigger than the context is cut to fit, and the request
	// still leaves room for the answer.
	box.result = strings.Repeat("A very long recipe line. ", 4000)
	fake.calls = []chat.ToolCall{readCall("book.md")}
	chatDo(h, http.MethodPost, "send", `{"text":"Summarise the recipe book."}`)
	<-hc.compacted
	last = fake.last()
	total := 0
	for _, m := range last {
		total += chat.Tokens(m.Content, 3) + 8
	}
	if b := chat.Plan(8192, 0); total > b.Prompt() {
		t.Errorf("the request after reading a big file is %d tokens, over %d", total, b.Prompt())
	}
	if !strings.Contains(last[len(last)-1].Content, "cut here") {
		t.Error("a cut file doesn't say it was cut")
	}
}

func TestHouseChatToolsOnlyForHouseModels(t *testing.T) {
	for name, m := range map[string]chatModel{
		"hosted":          {ID: "example/big", Context: 131072, Hosted: "example", Tools: true},
		"no tools":        {ID: "llama", Context: 8192},
		"small context":   {ID: "small", Context: 4096, Tools: true},
		"house and tools": {ID: "qwen", Context: 8192, Tools: true},
	} {
		hc := &houseChat{tools: &fakeToolbox{}}
		if got, want := hc.readsFolders(m), name == "house and tools"; got != want {
			t.Errorf("%s: reads folders %v, want %v", name, got, want)
		}
	}
}

func TestLookedAt(t *testing.T) {
	for args, want := range map[string]string{
		`{"share":"recipes","path":"pasta.md"}`:    "read_file recipes/pasta.md",
		`{"share":"recipes","query":"basil"}`:      `read_file recipes for "basil"`,
		`{"share":"notes","path":"a","query":"b"}`: `read_file notes/a for "b"`,
		`{}`: "read_file",
	} {
		if got := lookedAt("read_file", args); got != want {
			t.Errorf("%s: got %q, want %q", args, got, want)
		}
	}
}

// The toolbox against the house's real MCP server: only the read-only tools
// are offered, and a read works and is logged under "house chat".
func TestMCPToolboxReadOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	folder := t.TempDir()
	writeFiles(t, folder, map[string]string{"pasta.md": "200 g penne\n"})
	if _, err := shares.Add(dir, folder, "recipes", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	id := newIdentity(t, "desktop")
	_ = house.Save(dir, house.Snapshot{Self: house.Machine{MachineID: id.ID, Name: "desktop", Self: true, Reachable: true}})
	store, _ := home.Open(dir)
	mux := http.NewServeMux()
	registerMCP(mux, id, store)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	session, tools, err := mcpToolbox{endpoint: srv.URL + mcpPath}.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Function.Name)
		if _, ok := tl.Function.Parameters.(map[string]any)["properties"].(map[string]any); !ok {
			t.Errorf("%s has no properties object: %v", tl.Function.Name, tl.Function.Parameters)
		}
	}
	if strings.Join(names, ",") != "list_dir,list_shares,read_file,search" && strings.Join(names, ",") != "list_shares,list_dir,read_file,search" {
		t.Errorf("tools offered: %v (write tools must never be)", names)
	}
	if got := session.Call(context.Background(), "read_file", `{"share":"recipes","path":"pasta.md"}`); !strings.Contains(got, "200 g penne") {
		t.Errorf("read_file: %q", got)
	}
	if got := session.Call(context.Background(), "write_file", `{"share":"recipes","path":"x.md","content":"x"}`); !strings.Contains(got, "only reads") {
		t.Errorf("a write tool the chat wasn't offered ran anyway: %q", got)
	}
	if _, err := os.Stat(filepath.Join(folder, "x.md")); err == nil {
		t.Error("the chat wrote to a writable share")
	}
	entries, _ := shares.ReadLog(dir, time.Now())
	if len(entries) == 0 || entries[len(entries)-1].App != "house chat" {
		t.Errorf("the read isn't logged under the house chat: %+v", entries)
	}
}

// A tool that takes nothing still gets a properties object: Ollama refuses
// its definition otherwise ("properties must be an object").
func TestToolParameters(t *testing.T) {
	for _, schema := range []any{nil, map[string]any{"type": "object", "additionalProperties": false}, map[string]any{"type": "object", "properties": nil}} {
		p := toolParameters(schema)
		if _, ok := p["properties"].(map[string]any); !ok || p["type"] != "object" {
			t.Errorf("%v: got %v", schema, p)
		}
	}
	p := toolParameters(map[string]any{"type": "object", "properties": map[string]any{"share": map[string]any{"type": "string"}}, "required": []any{"share"}})
	if _, ok := p["properties"].(map[string]any)["share"]; !ok || p["required"] == nil {
		t.Errorf("a real schema lost its fields: %v", p)
	}
}

const testSkills = "# House skills\n\n## Meal planner\nPlans a week of dinners for the house.\nGive 7 dinners and one shopping list.\n\n## Bin day\nSays which bins go out this week.\nRecycling and general alternate weekly.\n"

// Skills files are found by name in the house's shares and read through
// them; a file that only mentions skills in its text isn't one.
func TestFindHouseSkills(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	folder := t.TempDir()
	writeFiles(t, folder, map[string]string{
		"House Skills.md":       testSkills,
		"notes.md":              "my skills are improving\n",
		"skills.pdf":            "%PDF-1.7",
		"kids/story-skills.txt": "Tells a bedtime story.\nKeep it under 300 words.\n",
	})
	if _, err := shares.Add(dir, folder, "jag-share", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = house.Save(dir, house.Snapshot{Self: house.Machine{MachineID: "a", Name: "nas", Self: true, Reachable: true}})
	got := findHouseSkills(context.Background(), nil, nil)
	var names []string
	for _, s := range got {
		names = append(names, s.Name+" ("+s.Source+")")
		if !s.Writable {
			t.Errorf("%s comes from a writable share", s.Name)
		}
	}
	want := "Meal planner (jag-share/House Skills.md),Bin day (jag-share/House Skills.md),story-skills (jag-share/kids/story-skills.txt)"
	if strings.Join(names, ",") != want {
		t.Errorf("skills found: %v", names)
	}
	entries, _ := shares.ReadLog(dir, time.Now())
	if len(entries) == 0 || entries[len(entries)-1].App != "house chat" {
		t.Errorf("the reads aren't logged under the house chat: %+v", entries)
	}
}

func TestSkillsCacheRefreshes(t *testing.T) {
	n := 0
	c := &skillsCache{find: func(context.Context) []chat.Skill { n++; return nil }}
	now := time.Now()
	c.Get(context.Background(), now)
	c.Get(context.Background(), now.Add(30*time.Second))
	c.Get(context.Background(), now.Add(61*time.Second))
	if n != 2 {
		t.Errorf("looked %d times, want once a minute (2)", n)
	}
}

func skilled(t *testing.T, size int, model airuntime.Model) (*houseChat, *fakeModel, http.Handler) {
	hc, fake, h := testHouseChat(t, size)
	hc.machines = func() []house.Machine { return []house.Machine{machine("laptop", true, true, model)} }
	hc.skills = func(context.Context) []chat.Skill {
		return chat.ParseSkills(testSkills, "jag-share/House Skills.md", true)
	}
	return hc, fake, h
}

func TestHouseChatSkills(t *testing.T) {
	// Skills that fit go into the instructions whole, and the page lists them.
	hc, fake, h := skilled(t, 8192, airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192})
	st := chatState(t, h)
	if st["skills_use"] != "whole" || len(st["skills"].([]any)) != 2 {
		t.Errorf("state: %v %v", st["skills_use"], st["skills"])
	}
	chatDo(h, http.MethodPost, "send", `{"text":"Plan our dinners"}`)
	<-hc.compacted
	if sys := fake.last()[0].Content; !strings.Contains(sys, "one shopping list") || !strings.Contains(sys, "### Bin day") {
		t.Errorf("skills missing from the instructions: %q", sys)
	}

	// Too many to fit: a list, and use_skill fetches one.
	hc, fake, h = skilled(t, 8192, airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192, Capabilities: []string{"completion", "tools"}})
	big := testSkills + strings.Repeat("More instructions for the bins. ", 300)
	hc.skills = func(context.Context) []chat.Skill { return chat.ParseSkills(big, "jag-share/House Skills.md", true) }
	call := chat.ToolCall{ID: "call_1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "use_skill", `{"name":"meal planner"}`
	fake.calls = []chat.ToolCall{call}
	if chatState(t, h)["skills_use"] != "list" {
		t.Error("skills too long to fit should be a list")
	}
	chatDo(h, http.MethodPost, "send", `{"text":"Plan our dinners"}`)
	<-hc.compacted
	msgs := fake.last()
	if !strings.Contains(msgs[0].Content, "call use_skill") || strings.Contains(msgs[0].Content, "one shopping list") {
		t.Errorf("the list: %q", msgs[0].Content)
	}
	if got := msgs[len(msgs)-1]; got.Role != "tool" || !strings.Contains(got.Content, "one shopping list") {
		t.Errorf("use_skill didn't return the skill: %+v", got)
	}
	c, _ := latestThread(hc.dir)
	if l := c.Turns[len(c.Turns)-1].Looked; len(l) != 1 || l[0] != "use_skill meal planner" {
		t.Errorf("looked: %v", l)
	}

	// A hosted model gets no skills: they come from the shares.
	hc, fake, h = skilled(t, 8192, airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192})
	hc.providers = func() []chatProvider {
		return []chatProvider{{name: "example", models: []string{"big"}, context: map[string]int{"big": 131072}}}
	}
	chatDo(h, http.MethodPost, "model", `{"model":"example/big"}`)
	<-hc.compacted
	chatDo(h, http.MethodPost, "send", `{"text":"Plan our dinners"}`)
	<-hc.compacted
	if strings.Contains(fake.last()[0].Content, "Meal planner") {
		t.Error("a hosted model was given the house's skills")
	}
	if chatState(t, h)["skills_use"] != "none" {
		t.Error("the page should say a hosted model doesn't use the skills")
	}
}

// fakeFiles is chatFiles in memory: "share/path" to text.
type fakeFiles map[string]string

func (f fakeFiles) Read(_ context.Context, share, p string) (string, bool, error) {
	t, ok := f[share+"/"+p]
	return t, ok, nil
}
func (f fakeFiles) Write(_ context.Context, share, p, text string) error {
	f[share+"/"+p] = text
	return nil
}
func (f fakeFiles) Delete(_ context.Context, share, p string) error {
	delete(f, share+"/"+p)
	return nil
}

const goofyFile = "# Goofy Skills\n\n## Baby activity\n\n- say: anything the baby did\n- file: Baby Diary.md\n- add: top\n- line: {date} {time} - {text}\n\n" +
	"## Grocery\n\n- say: we need, we're out of; bought something\n- file: Grocery.md\n- add: bottom\n- line: - {text}\n- done: remove\n"

func toolCall(name, args string) chat.ToolCall {
	c := chat.ToolCall{ID: "call_1", Type: "function"}
	c.Function.Name, c.Function.Arguments = name, args
	return c
}

// Skills in the Goofy format change their own files: add, finish, undo.
func TestHouseChatKeepsFiles(t *testing.T) {
	hc, fake, h := skilled(t, 8192, airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192, Capabilities: []string{"completion", "tools"}})
	writable := true
	hc.skills = func(context.Context) []chat.Skill {
		return chat.ParseSkills(goofyFile, "family-share/Goofy Skills.md", writable)
	}
	files := fakeFiles{"family-share/Grocery.md": " \n- Shampoo\n- Tomato\n", "family-share/Baby Diary.md": "24-Nov 17:48 - Baby diaper was changed\n"}
	hc.files = files
	hc.now = func() time.Time { return time.Date(2026, 11, 24, 19, 5, 0, 0, time.UTC) }
	ask := func(text string, calls ...chat.ToolCall) string {
		fake.calls = calls
		chatDo(h, http.MethodPost, "send", `{"text":"`+text+`"}`)
		<-hc.compacted
		msgs := fake.last()
		return msgs[len(msgs)-1].Content
	}

	if got := ask("We're out of milk", toolCall("add_entry", `{"skill":"grocery","text":"milk"}`)); !strings.Contains(got, "added - milk") {
		t.Errorf("add: %q", got)
	}
	if files["family-share/Grocery.md"] != " \n- Shampoo\n- Tomato\n- milk\n" {
		t.Errorf("Grocery.md: %q", files["family-share/Grocery.md"])
	}
	ask("Baby woke up at 18:30", toolCall("add_entry", `{"skill":"Baby activity","text":"Baby woke up","time":"18:30"}`))
	if !strings.HasPrefix(files["family-share/Baby Diary.md"], "24-Nov 18:30 - Baby woke up\n24-Nov 17:48") {
		t.Errorf("diary: %q", files["family-share/Baby Diary.md"])
	}
	ask("Bought the tomato", toolCall("finish_item", `{"skill":"Grocery","item":"tomato"}`))
	if strings.Contains(files["family-share/Grocery.md"], "Tomato") {
		t.Errorf("finish: %q", files["family-share/Grocery.md"])
	}
	if got := ask("Undo that", toolCall("undo_last_change", `{}`)); !strings.Contains(got, "Undone: removed - Tomato") || !strings.Contains(files["family-share/Grocery.md"], "- Tomato") {
		t.Errorf("undo: %q, file %q", got, files["family-share/Grocery.md"])
	}
	if got := ask("Undo again", toolCall("undo_last_change", `{}`)); !strings.Contains(got, "no change") {
		t.Errorf("a second undo: %q", got)
	}
	c, _ := latestThread(hc.dir)
	if l := c.Turns[1].Looked; len(l) != 1 || l[0] != "add_entry grocery: milk" {
		t.Errorf("what the answer used: %v", l)
	}
	if u := c.Turns[1].Tools; len(u) != 1 || u[0].Call.Function.Name != "add_entry" || !strings.Contains(u[0].Result, "added - milk") {
		t.Errorf("the tool use isn't kept: %+v", u)
	}

	// A skill whose file can't be the chat's to write: read-only shares.
	writable = false
	before := files["family-share/Grocery.md"]
	ask("We need bread", toolCall("add_entry", `{"skill":"Grocery","text":"bread"}`))
	if files["family-share/Grocery.md"] != before {
		t.Error("changed a file in a read-only share")
	}
	if n := fake.offered[len(fake.offered)-1]; n != 0 {
		t.Errorf("offered %d tools for a read-only share's skills", n)
	}
	// Even if a model names the tool anyway, the share refuses.
	if got := hc.keepFile(context.Background(), hc.skills(context.Background()), toolCall("add_entry", `{"skill":"Grocery","text":"bread"}`)); !strings.Contains(got, "read-only") {
		t.Errorf("a direct call: %q", got)
	}
}

func TestKeepingToolsOnlyWhereAllowed(t *testing.T) {
	goofy := chat.ParseSkills(goofyFile, "family-share/Goofy Skills.md", true)
	readOnly := chat.ParseSkills(goofyFile, "family-share/Goofy Skills.md", false)
	for name, tc := range map[string]struct {
		m      chatModel
		skills []chat.Skill
		want   bool
	}{
		"house model, writable": {chatModel{Context: 8192, Tools: true}, goofy, true},
		"read-only share":       {chatModel{Context: 8192, Tools: true}, readOnly, false},
		"hosted":                {chatModel{Context: 131072, Tools: true, Hosted: "example"}, goofy, false},
		"no tools":              {chatModel{Context: 8192}, goofy, false},
		"plain skills":          {chatModel{Context: 8192, Tools: true}, chat.ParseSkills(testSkills, "jag-share/House Skills.md", true), false},
	} {
		if got := keepingAllowed(tc.m, tc.skills); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
