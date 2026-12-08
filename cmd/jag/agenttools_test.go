package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jaggery-dev/jaggery/internal/activity"
	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/chat"
)

const (
	askSkill = `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"use_skill","arguments":"{\"name\":\"long-plan\"}"}}]},"finish_reason":"tool_calls"}]}`
	answered = `{"id":"r2","model":"m1","choices":[{"message":{"role":"assistant","content":"Five dinners."},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":3}}`
)

// A skill too long to go in whole is listed, and a hosted model fetches it
// with use_skill; the app gets the final answer as the stream it asked for.
// A hosted model is never offered the shares' tools.
func TestAgentFetchesALongSkillWithAHostedModel(t *testing.T) {
	fake, dir, mux := setUpExit(t, "2")
	folder := addKitchen(t, dir, "fake/m1")
	long := "---\nname: long-plan\ndescription: Use for a month of dinners.\n---\n" + strings.Repeat("Plan carefully. ", agents.SkillChars/10) + "\n"
	writeFiles(t, folder, map[string]string{
		"skills/long-plan/SKILL.md": long,
		"agents/kitchen.md":         "---\nname: kitchen\ndescription: Plans meals.\nmodel: fake/m1\nskills: meal-plan, long-plan\n---\nYou help the household plan meals.\n",
	})
	opened := false
	saved := agentShareTools
	agentShareTools = func(string, []string) chatToolbox { opened = true; return &fakeToolbox{} }
	t.Cleanup(func() { agentShareTools = saved })
	fake.replies = []string{askSkill, answered}

	rec := chatCompletion(mux, `{"model":"agent/kitchen","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"plan a month"}]}`)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d %s: %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	out := rec.Body.String()
	for _, want := range []string{`"content":"Five dinners."`, `"finish_reason":"stop"`, `"looked":["use_skill long-plan"]`, `"usage":{`, "data: [DONE]"} {
		if !strings.Contains(out, want) {
			t.Errorf("%s missing from the stream:\n%s", want, out)
		}
	}
	if opened {
		t.Error("the shares' tools were opened for a hosted model")
	}
	got := fake.received()
	if len(got) != 2 {
		t.Fatalf("provider got %d requests", len(got))
	}
	var first struct {
		Stream bool        `json:"stream"`
		Tools  []chat.Tool `json:"tools"`
	}
	_ = json.Unmarshal([]byte(got[0]), &first)
	if first.Stream || len(first.Tools) != 1 || first.Tools[0].Function.Name != "use_skill" {
		t.Errorf("first round: %s", got[0])
	}
	if !strings.Contains(got[0], "- long-plan: Use for a month of dinners.") || strings.Contains(got[0], "Plan carefully. Plan") {
		t.Error("the long skill should be listed, not sent whole")
	}
	if !strings.Contains(got[1], `"role":"tool"`) || !strings.Contains(got[1], "Plan carefully. Plan") {
		t.Errorf("second round lacks the skill: %s", got[1])
	}
}

// scriptedChat stands in for ai.local in agentRounds: it answers each round
// in turn and keeps what it was sent.
type scriptedChat struct {
	replies []string
	status  int
	sent    []map[string]json.RawMessage
}

func (s *scriptedChat) serve(w http.ResponseWriter, _ *http.Request, body []byte, _ activity.Entry) {
	var req map[string]json.RawMessage
	_ = json.Unmarshal(body, &req)
	s.sent = append(s.sent, req)
	if s.status != 0 {
		writeAPIError(w, s.status, "no machine in the house has model \"m\"")
		return
	}
	reply := s.replies[0]
	if len(s.replies) > 1 {
		s.replies = s.replies[1:]
	}
	_, _ = w.Write([]byte(reply))
}

func readFileCall(path string) string {
	return `{"choices":[{"message":{"role":"assistant","content":"Looking.","tool_calls":[{"id":"","type":"function","function":{"name":"read_file","arguments":"{\"share\":\"recipes\",\"path\":\"` + path + `\"}"}}]}}]}`
}

func roundsFor(turns int, box *fakeToolbox) *agentTools {
	_, tools, _ := box.Open(context.Background())
	return &agentTools{session: box, offer: tools, cur: agents.Current{Record: agents.Record{Name: "kitchen"}, Agent: agents.Agent{MaxTurns: turns}}}
}

func TestAgentRounds(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"how long for the penne?"}]}`)
	run := func(s *scriptedChat, tools *agentTools) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		agentRounds(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil), body, activity.Entry{}, s.serve, tools, chat.Plan(8192, 0))
		return rec
	}

	t.Run("a tool's result goes back, then the answer", func(t *testing.T) {
		box := &fakeToolbox{result: "Boil for 11 minutes."}
		s := &scriptedChat{replies: []string{readFileCall("pasta.md"), answered}}
		rec := run(s, roundsFor(4, box))
		var out struct {
			Choices []struct{ Message sentMessage }
			Jaggery struct {
				Agent  string
				Looked []string
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%d %v: %s", rec.Code, err, rec.Body)
		}
		if out.Choices[0].Message.Content != "Five dinners." || out.Jaggery.Agent != "kitchen" || !reflect.DeepEqual(out.Jaggery.Looked, []string{"read_file recipes/pasta.md"}) {
			t.Errorf("reply: %s", rec.Body)
		}
		if len(box.asked) != 1 || len(s.sent) != 2 {
			t.Fatalf("asked %v, %d rounds", box.asked, len(s.sent))
		}
		msgs := string(s.sent[1]["messages"])
		for _, want := range []string{`"tool_calls"`, `"role":"tool"`, "Boil for 11 minutes.", `"tool_call_id":"call_0_0"`} {
			if !strings.Contains(msgs, want) {
				t.Errorf("%s missing from round two: %s", want, msgs)
			}
		}
		if string(s.sent[0]["stream"]) != "false" {
			t.Errorf("rounds must not stream: %s", s.sent[0]["stream"])
		}
	})

	t.Run("after maxTurns the model must answer", func(t *testing.T) {
		box := &fakeToolbox{result: "nothing"}
		s := &scriptedChat{replies: []string{readFileCall("a.md"), readFileCall("b.md"), readFileCall("c.md")}}
		rec := run(s, roundsFor(2, box))
		if len(s.sent) != 3 || len(box.asked) != 2 {
			t.Fatalf("%d rounds, %d calls", len(s.sent), len(box.asked))
		}
		if _, ok := s.sent[2]["tools"]; ok {
			t.Error("the last round still offered tools")
		}
		if _, ok := s.sent[1]["tools"]; !ok {
			t.Error("round two should still offer tools")
		}
		if rec.Code != http.StatusOK {
			t.Errorf("status %d", rec.Code)
		}
	})

	t.Run("a big result is cut to fit", func(t *testing.T) {
		box := &fakeToolbox{result: strings.Repeat("flour ", 20000)}
		s := &scriptedChat{replies: []string{readFileCall("big.md"), answered}}
		run(s, roundsFor(4, box))
		if msgs := string(s.sent[1]["messages"]); len(msgs) > 8192*4 || !strings.Contains(msgs, "cut here") {
			t.Errorf("round two is %d bytes; cut note there: %v", len(msgs), strings.Contains(msgs, "cut here"))
		}
	})

	t.Run("the model's error reaches the app", func(t *testing.T) {
		s := &scriptedChat{status: http.StatusServiceUnavailable}
		rec := run(s, roundsFor(4, &fakeToolbox{}))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "no machine in the house has model") {
			t.Errorf("%d: %s", rec.Code, rec.Body)
		}
	})
}

func TestOpenAgentTools(t *testing.T) {
	var gotClient string
	var gotOnly []string
	saved := agentShareTools
	agentShareTools = func(client string, only []string) chatToolbox {
		gotClient, gotOnly = client, only
		return &fakeToolbox{}
	}
	t.Cleanup(func() { agentShareTools = saved })
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	cur := agents.Current{Record: agents.Record{Name: "kitchen"}, Agent: agents.Agent{Tools: []string{"read_file", "use_skill"}}}

	tools := openAgentTools(r, cur, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, nil)
	if tools == nil || gotClient != "agent/kitchen" || !reflect.DeepEqual(gotOnly, []string{"read_file"}) {
		t.Fatalf("client %q, only %v", gotClient, gotOnly)
	}
	if n := len(tools.offer); n != 1 {
		t.Errorf("offered %d tools, want read_file only (no skill to fetch)", n)
	}
	tools = openAgentTools(r, cur, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, []string{"long-plan"})
	if n := len(tools.offer); n != 2 {
		t.Errorf("offered %d tools, want read_file and use_skill", n)
	}

	none := agents.Current{Record: agents.Record{Name: "kitchen"}, Agent: agents.Agent{Tools: []string{}}}
	if openAgentTools(r, none, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, nil) != nil {
		t.Error("an agent with no tools got some")
	}
	gotClient = ""
	if openAgentTools(r, cur, chatModel{ID: "fake/m1", Hosted: "fake"}, nil) != nil || gotClient != "" {
		t.Error("a hosted model was offered the shares' tools")
	}
}

func TestAgentCanCallTools(t *testing.T) {
	for _, c := range []struct {
		m    chatModel
		want bool
	}{
		{chatModel{Hosted: "fake"}, true},
		{chatModel{Tools: true, Context: 8192}, true},
		{chatModel{Tools: true, Context: 4096}, false},
		{chatModel{Tools: true, Context: 4096, guessed: true}, true},
		{chatModel{Tools: false, Context: 4096, guessed: true}, false},
		{chatModel{Tools: false, Context: 32768}, false},
	} {
		if got := agentCanCallTools(c.m); got != c.want {
			t.Errorf("%+v: %v", c.m, got)
		}
	}
}

func TestAgentToolsNote(t *testing.T) {
	var none *agentTools
	if none.note([]string{"recipes"}) != "" {
		t.Error("a note with no tools")
	}
	box := &fakeToolbox{}
	tools := roundsFor(4, box)
	tools.offer = append(tools.offer, chat.UseSkillTool)
	n := tools.note([]string{"recipes", "notes"})
	if !strings.Contains(n, "with read_file.") || !strings.Contains(n, "The shares: recipes, notes.") || strings.Contains(n, "use_skill") || strings.Contains(n, "Find a file") {
		t.Errorf("note: %s", n)
	}
	if (&agentTools{offer: tools.offer}).note(nil) != "" {
		t.Error("a note with only use_skill")
	}
}
