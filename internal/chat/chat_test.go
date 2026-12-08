package chat

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlan(t *testing.T) {
	for _, tc := range []struct {
		context, maxReply                      int
		reply, memory, summary, prompt, margin int
	}{
		{4096, 0, 768, 256, 307, 3124, 204},
		{8192, 0, 1536, 512, 614, 6247, 409},
		{131072, 0, 4000, 2000, 4000, 125072, 2000},
		{131072, 1024, 1024, 2000, 4000, 128048, 2000},
		{0, 0, 768, 256, 307, 3124, 204}, // unknown: 4096
	} {
		b := Plan(tc.context, tc.maxReply)
		if b.Reply != tc.reply || b.Memory != tc.memory || b.Summary != tc.summary || b.Margin != tc.margin || b.Prompt() != tc.prompt {
			t.Errorf("Plan(%d, %d) = %+v, prompt %d", tc.context, tc.maxReply, b, b.Prompt())
		}
	}
}

func TestRatios(t *testing.T) {
	r := NewRatios(map[string]float64{"a": 4, "bad": 50})
	if r.Get("a") != 4 || r.Get("bad") != defaultRatio || r.Get("new") != defaultRatio {
		t.Fatalf("starting ratios: %v", r.Snapshot())
	}
	// Fewer characters per token than assumed: move fast towards caution.
	r.Observe("new", 2400, 1000)
	if got := r.Get("new"); got != 2.7 {
		t.Errorf("towards caution: got %v, want 2.7", got)
	}
	// More: move slowly.
	r.Observe("a", 5000, 1000)
	if got := r.Get("a"); got < 4.09 || got > 4.11 {
		t.Errorf("away from caution: got %v, want 4.1", got)
	}
	// A cached prompt counts few tokens: ignored.
	r.Observe("a", 10000, 50)
	if got := r.Get("a"); got > 4.11 {
		t.Errorf("cached prompt moved the ratio to %v", got)
	}
}

func turns(n, size int) []Turn {
	var out []Turn
	for i := range n {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		out = append(out, Turn{Role: role, Content: strings.Repeat("word ", size/5)})
	}
	return out
}

func TestBuildKeepsNewestTurnsAndMemory(t *testing.T) {
	b := Plan(8192, 0)
	c := Conversation{Turns: turns(40, 1500)}
	req, err := Build(c, []string{"Alex is vegetarian"}, b, defaultRatio, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if req.Tokens > b.Prompt() {
		t.Errorf("request of %d tokens is over the %d left for the prompt", req.Tokens, b.Prompt())
	}
	if !strings.Contains(req.Messages[0].Content, "Alex is vegetarian") {
		t.Errorf("memory missing from %q", req.Messages[0].Content)
	}
	if req.First == 0 || req.First >= 40 {
		t.Errorf("first turn sent: %d", req.First)
	}
	if got := len(req.Messages) - 1; got != 40-req.First {
		t.Errorf("%d turns sent, from %d", got, req.First)
	}
	if req.Messages[len(req.Messages)-1].Content != c.Turns[39].Content {
		t.Error("the newest turn must be last")
	}
}

func TestBuildRefuses(t *testing.T) {
	b := Plan(4096, 0)
	var long []string
	for range 40 {
		long = append(long, strings.Repeat("x", 40))
	}
	var full *MemoryFullError
	if _, err := Build(Conversation{Turns: turns(1, 10)}, long, b, defaultRatio, Options{}); !errors.As(err, &full) {
		t.Errorf("memory over its slot: got %v", err)
	}
	var tooLong *TooLongError
	if _, err := Build(Conversation{Turns: turns(1, 20000)}, nil, b, defaultRatio, Options{}); !errors.As(err, &tooLong) {
		t.Errorf("a message over the context: got %v", err)
	}
}

func TestBuildUsesSummary(t *testing.T) {
	b := Plan(8192, 0)
	c := Conversation{Turns: turns(6, 100), Summary: "They planned a trip to the coast.", Summarised: 4}
	req, err := Build(c, nil, b, defaultRatio, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.Messages[0].Content, "trip to the coast") || req.First != 4 || len(req.Messages) != 3 {
		t.Errorf("got first %d, %d messages, system %q", req.First, len(req.Messages), req.Messages[0].Content)
	}
	// A summary too long for a smaller model is cut, keeping its end.
	c.Summary = strings.Repeat("old ", 2000) + "newest point"
	req, err = Build(c, nil, Plan(4096, 0), defaultRatio, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.Messages[0].Content, "newest point") || req.Tokens > Plan(4096, 0).Prompt() {
		t.Errorf("cut summary: %d tokens", req.Tokens)
	}
}

// A 40-turn conversation at 8k, summarising after every answer as the agent
// does: no request goes over the context, and memory stays in every one.
func TestFortyTurnsAt8k(t *testing.T) {
	b := Plan(8192, 0)
	facts := []string{"The house is in Leeds", "Alex is vegetarian"}
	mem := MemoryTokens(facts, defaultRatio)
	var c Conversation
	for i := range 40 {
		c.Turns = append(c.Turns, Turn{Role: "user", Content: strings.Repeat("question ", 40+i*3)})
		req, err := Build(c, facts, b, defaultRatio, Options{})
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		if req.Tokens > b.Prompt() {
			t.Fatalf("turn %d: %d tokens, over %d", i, req.Tokens, b.Prompt())
		}
		if !strings.Contains(req.Messages[0].Content, "Leeds") {
			t.Fatalf("turn %d: memory missing", i)
		}
		c.Turns = append(c.Turns, Turn{Role: "assistant", Content: strings.Repeat("answer ", 150)})
		for {
			step, ok := NextCompaction(c, mem, b, defaultRatio)
			if !ok {
				break
			}
			msgs := SummaryRequest(c.Summary, c.Turns[step.From:step.Upto], b, defaultRatio)
			n := 0
			for _, m := range msgs {
				n += Tokens(m.Content, defaultRatio) + perMessage
			}
			if n > b.Prompt() {
				t.Fatalf("turn %d: summary request of %d tokens, over %d", i, n, b.Prompt())
			}
			// A model writes a summary within its limit.
			c.Summary = strings.Repeat("summary ", b.Summary/3)
			c.Summarised = step.Upto
		}
	}
	if c.Summarised == 0 {
		t.Error("never summarised")
	}
}

func TestMemoryFile(t *testing.T) {
	folder := filepath.Join(t.TempDir(), Folder)
	if facts, err := ReadMemory(folder); err != nil || facts != nil {
		t.Fatalf("no file: %v %v", facts, err)
	}
	for _, f := range []string{"The house is in Leeds", "  Alex is\nvegetarian  "} {
		if _, err := AddFact(folder, f); err != nil {
			t.Fatal(err)
		}
	}
	// Edited by hand: a comment, a blank line and a fact without a bullet.
	path := filepath.Join(folder, MemoryFile)
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(raw, []byte("\n# a note\n* The bins go out on Tuesday\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	facts, _ := ReadMemory(folder)
	want := []string{"The house is in Leeds", "Alex is vegetarian", "The bins go out on Tuesday"}
	if strings.Join(facts, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", facts)
	}
	if err := DeleteFact(folder, "Alex is vegetarian"); err != nil {
		t.Fatal(err)
	}
	facts, _ = ReadMemory(folder)
	if len(facts) != 2 || facts[1] != "The bins go out on Tuesday" {
		t.Errorf("after delete: %q", facts)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "# a note") {
		t.Error("delete lost the comment")
	}
	if err := DeleteFact(folder, "not there"); err == nil {
		t.Error("deleted a fact that isn't there")
	}
	if _, err := AddFact(folder, strings.Repeat("x", MaxFact+1)); err == nil {
		t.Error("added an over-long fact")
	}
	if err := ClearMemory(folder); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("memory.md still there after clearing: %v", err)
	}
}

func TestConversationFile(t *testing.T) {
	dir := t.TempDir()
	c := Conversation{Model: "qwen3:4b", Turns: turns(2, 10), Summary: "s", Summarised: 1, Ratios: map[string]float64{"qwen3:4b": 2.8}}
	if err := SaveConversation(dir, c); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConversation(dir)
	if err != nil || got.Model != "qwen3:4b" || len(got.Turns) != 2 || got.Summarised != 1 {
		t.Fatalf("got %+v %v", got, err)
	}
	if err := ClearConversation(dir, got); err != nil {
		t.Fatal(err)
	}
	got, _ = LoadConversation(dir)
	if len(got.Turns) != 0 || got.Summary != "" || got.Model != "qwen3:4b" || got.Ratios["qwen3:4b"] != 2.8 {
		t.Errorf("after clearing: %+v", got)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, StateFile))
	if strings.Contains(string(raw), "word") {
		t.Errorf("cleared turns still on disk: %s", raw)
	}
}

func TestSaveChat(t *testing.T) {
	folder := t.TempDir()
	now := time.Date(2026, 11, 22, 15, 30, 0, 0, time.UTC)
	ts := []Turn{{Role: "user", Content: "What's for dinner, on Friday?"}, {Role: "assistant", Content: "Pasta.", Model: "qwen3:4b", Stopped: true}}
	name, err := SaveChat(folder, ts, now)
	if err != nil {
		t.Fatal(err)
	}
	if name != filepath.Join(SavedDir, "2026-11-22 1530 what s for dinner on friday.md") {
		t.Errorf("name %q", name)
	}
	raw, _ := os.ReadFile(filepath.Join(folder, name))
	for _, want := range []string{"# House chat, 22 November 2026 15:30", "**Asked:**", "**Answered by qwen3:4b:**", "Pasta. _(stopped)_"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("saved chat lacks %q:\n%s", want, raw)
		}
	}
	again, _ := SaveChat(folder, ts, now)
	if again == name || !strings.HasSuffix(again, " 2.md") {
		t.Errorf("second save at the same minute: %q", again)
	}
	if _, err := SaveChat(folder, nil, now); err == nil {
		t.Error("saved an empty chat")
	}
}

// Tool definitions take room from the turns, and the instructions say what
// the tools are for.
func TestBuildWithTools(t *testing.T) {
	b := Plan(8192, 0)
	c := Conversation{Turns: turns(40, 1500)}
	plain, _ := Build(c, nil, b, defaultRatio, Options{})
	withTools, err := Build(c, nil, b, defaultRatio, Options{Tools: true, ToolTokens: 800})
	if err != nil {
		t.Fatal(err)
	}
	if withTools.First <= plain.First || withTools.Tokens > b.Prompt() {
		t.Errorf("tools took no room: first turn %d vs %d, %d tokens", withTools.First, plain.First, withTools.Tokens)
	}
	named, _ := Build(c, nil, b, defaultRatio, Options{Tools: true, ToolTokens: 800, Shares: []string{"recipes", "notes"}})
	if !strings.Contains(named.Messages[0].Content, "The house's shares: recipes, notes.") {
		t.Errorf("the shares aren't named: %q", named.Messages[0].Content)
	}
	if !strings.Contains(withTools.Messages[0].Content, ToolInstructions) || strings.Contains(plain.Messages[0].Content, ToolInstructions) {
		t.Error("the tool instructions should be there only when tools are offered")
	}
}

// An earlier answer that used tools brings its calls and results back, as
// a model saw them, so it can't learn from the history that claiming a
// change is enough.
func TestBuildBringsBackToolUse(t *testing.T) {
	call := ToolCall{ID: "call_1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "add_entry", `{"skill":"Grocery","text":"milk"}`
	c := Conversation{Turns: []Turn{
		{Role: "user", Content: "Put milk on the list"},
		{Role: "assistant", Content: "Milk has been added.", Tools: []ToolUse{{Call: call, Result: "Done: added - milk in Grocery.md"}}},
		{Role: "user", Content: "And bread"},
	}}
	req, err := Build(c, nil, Plan(8192, 0), defaultRatio, Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := req.Messages
	if len(m) != 6 || len(m[2].ToolCalls) != 1 || m[3].Role != "tool" || m[3].ToolCallID != "call_1" || m[3].Content != "Done: added - milk in Grocery.md" || m[4].Content != "Milk has been added." || m[5].Content != "And bread" {
		t.Errorf("got %+v", m)
	}
	if got := KeptResult(strings.Repeat("x", 1000)); len([]rune(got)) > MaxKeptResult+30 {
		t.Errorf("kept %d characters of a long result", len(got))
	}
}
