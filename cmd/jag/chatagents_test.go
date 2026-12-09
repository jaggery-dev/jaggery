package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/airuntime"
	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/house"
)

func TestWithAgents(t *testing.T) {
	models := []chatModel{
		{ID: "qwen3:4b", Context: 8192, Loaded: true, size: 2 << 30},
		{ID: "qwen3:8b", Context: 32768, size: 5 << 30},
		{ID: "example/big", Context: 131072, MaxReply: 1024, Hosted: "example"},
	}
	list := []houseAgent{
		{agents.Info{Name: "kitchen", Description: "Plans meals.", Model: "qwen3:8b", PromptChars: 3000,
			Tools: []string{"read_file"}, Servers: []agents.ServerInfo{{Name: "weather", Tools: []string{"forecast", "alerts"}}}}, "laptop"},
		{agents.Info{Name: "homework"}, "desktop"},
		{agents.Info{Name: "research", Model: "example/big"}, "desktop"},
		{agents.Info{Name: "old", Model: "gone:1b"}, "nas"},
		{agents.Info{Name: "kitchen"}, "nas"}, // the same name on another machine: the first wins
	}
	got := withAgents(models, list)
	if len(got) != 7 {
		t.Fatalf("got %d models: %+v", len(got), got)
	}
	byID := map[string]chatModel{}
	for _, m := range got[3:] {
		byID[m.ID] = m
	}
	k := byID["agent/kitchen"]
	if k.Agent == nil || k.Agent.Description != "Plans meals." || k.Context != 32768 || k.base != "qwen3:8b" || k.tools != 3 || k.Machines[0] != "laptop" {
		t.Errorf("kitchen: %+v", k)
	}
	if h := byID["agent/homework"]; h.base != "qwen3:4b" || h.Context != 8192 || !h.Loaded {
		t.Errorf("an agent with no model of its own uses the house's default: %+v", h)
	}
	if r := byID["agent/research"]; r.Hosted != "example" || r.MaxReply != 1024 || r.Context != 131072 {
		t.Errorf("an agent on a hosted model leaves the house: %+v", r)
	}
	if o := byID["agent/old"]; o.Context != chat.UnknownContext {
		t.Errorf("an agent on a model the chat doesn't know: %+v", o)
	}
	if d, _ := defaultChatModel(got); d.Agent != nil {
		t.Errorf("the default is an agent: %+v", d)
	}

	b := plan(k, 3)
	if b.Ahead != 1000+3*toolAhead+64 || b.Prompt() != chat.Plan(32768, 0).Prompt()-b.Ahead {
		t.Errorf("kitchen's plan: %+v", b)
	}
	if b := plan(models[0], 3); b.Ahead != 0 {
		t.Errorf("a model's plan keeps room for an agent: %+v", b)
	}
	if summariser(k) != "qwen3:8b" || summariser(models[0]) != "qwen3:4b" {
		t.Error("summariser")
	}
}

// A thread with an agent: the request goes to agent/<name> with memory and
// turns but not the chat's own instructions, skills or tools, and a long
// thread never goes past what the agent's model can take once the agent's
// own prompt is in front.
func TestHouseChatWithAnAgent(t *testing.T) {
	fake := &fakeModel{answer: "Hello. " + strings.Repeat("Here is a long answer about dinner. ", 30), prompt: 100, summary: "They are planning dinners."}
	machines := []house.Machine{machine("laptop", true, true,
		airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192, Capabilities: []string{"completion", "tools"}})}
	hc := newHouseChat(t.TempDir(), fake, func() []house.Machine { return machines }, func() []chatProvider { return nil })
	hc.compacted = make(chan struct{}, 200)
	hc.tools = &fakeToolbox{result: "x"}
	hc.skills = func(context.Context) []chat.Skill {
		return chat.ParseSkills(testSkills, "jag-share/House Skills.md", false)
	}
	const promptChars = 9000 // about 3,000 tokens of instructions and skills
	hc.agents = func() []houseAgent {
		return []houseAgent{{agents.Info{Name: "kitchen", Description: "Plans meals.", PromptChars: promptChars}, "laptop"}}
	}
	h := hc.handler()
	if rec := chatDo(h, http.MethodPost, "memory/add", `{"text":"Alex is vegetarian"}`); rec.Code != http.StatusOK {
		t.Fatalf("add fact: %d %s", rec.Code, rec.Body)
	}
	st := stateOf(t, h, "new")
	var listed bool
	for _, m := range st["models"].([]any) {
		mm := m.(map[string]any)
		if mm["id"] == "agent/kitchen" {
			listed = mm["agent"].(map[string]any)["description"] == "Plans meals."
		}
	}
	if !listed {
		t.Fatalf("the picker doesn't list the agent: %v", st["models"])
	}

	th, _ := sendIn(t, h, `{"new":true,"model":"agent/kitchen","text":"Plan dinners"}`)
	<-hc.compacted
	fake.mu.Lock()
	model, offered, msgs := fake.models[len(fake.models)-1], fake.offered[len(fake.offered)-1], fake.asked[len(fake.asked)-1]
	fake.mu.Unlock()
	if model != "agent/kitchen" || offered != 0 {
		t.Errorf("went to %s offering %d tools", model, offered)
	}
	sys := msgs[0].Content
	if !strings.HasPrefix(sys, chat.AgentInstructions) || !strings.Contains(sys, "Alex is vegetarian") || strings.Contains(sys, "Meal planner") || strings.Contains(sys, "shared folders") {
		t.Errorf("the chat's part of the request: %q", sys)
	}
	if st := stateOf(t, h, th.ID); st["skills_use"] != "agent" || st["reads_folders"] != false {
		t.Errorf("state: skills %v, reads %v", st["skills_use"], st["reads_folders"])
	}

	// 40 turns: no request, with the agent's prompt in front, is longer
	// than the model's context less the reply, counting 3 characters a
	// token as the chat does before it has learnt better.
	for i := range 20 {
		sendIn(t, h, `{"thread":"`+th.ID+`","text":"Day `+string(rune('a'+i))+` `+strings.Repeat("more detail ", 25)+`"}`)
		<-hc.compacted
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	reply := chat.Plan(8192, 0).Reply
	summarised := false
	for i, req := range fake.asked {
		chars := promptChars
		for _, m := range req {
			chars += len([]rune(m.Content))
		}
		if fake.models[i] == "agent/kitchen" && chars/3 > 8192-reply {
			t.Errorf("request %d: about %d tokens with the agent's prompt; the context is 8192 with %d for the reply", i, chars/3, reply)
		}
		if strings.HasPrefix(req[0].Content, "You keep a running summary") {
			summarised = true
			if fake.models[i] != "qwen3:4b" {
				t.Errorf("summarised with %s, not the agent's model", fake.models[i])
			}
		}
	}
	if !summarised {
		t.Error("a long thread with an agent was never summarised")
	}
}
