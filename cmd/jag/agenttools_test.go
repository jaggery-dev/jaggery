package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jaggery-dev/jaggery/internal/activity"
	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/shares"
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

	tools := openAgentTools(r, cur, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, nil, "")
	if tools == nil || gotClient != "agent/kitchen" || !reflect.DeepEqual(gotOnly, []string{"read_file"}) {
		t.Fatalf("client %q, only %v", gotClient, gotOnly)
	}
	if n := len(tools.offer); n != 1 {
		t.Errorf("offered %d tools, want read_file only (no skill to fetch)", n)
	}
	tools = openAgentTools(r, cur, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, []string{"long-plan"}, "")
	if n := len(tools.offer); n != 2 {
		t.Errorf("offered %d tools, want read_file and use_skill", n)
	}

	none := agents.Current{Record: agents.Record{Name: "kitchen"}, Agent: agents.Agent{Tools: []string{}}}
	if openAgentTools(r, none, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, nil, "") != nil {
		t.Error("an agent with no tools got some")
	}
	gotClient = ""
	if openAgentTools(r, cur, chatModel{ID: "fake/m1", Hosted: "fake"}, nil, "") != nil || gotClient != "" {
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

// An app's own tools are offered with the agent's; a call to one goes back
// to the app to run, as a model's would, and the agent's own are run here.
func TestAgentRoundsWithTheAppsTools(t *testing.T) {
	const appTools = `"tools":[{"type":"function","function":{"name":"add_to_list","parameters":{"type":"object"}}},` +
		`{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],"tool_choice":"auto"`
	addToList := `{"id":"r3","model":"m1","choices":[{"message":{"role":"assistant","content":"","tool_calls":[` +
		`{"id":"a1","type":"function","function":{"name":"add_to_list","arguments":"{\"item\":\"penne\"}"}},` +
		`{"id":"a2","type":"function","function":{"name":"read_file","arguments":"{\"share\":\"recipes\",\"path\":\"x.md\"}"}}]},"finish_reason":"tool_calls"}]}`
	run := func(s *scriptedChat, tools *agentTools, stream bool) *httptest.ResponseRecorder {
		body := `{"model":"m","messages":[{"role":"user","content":"add penne to the list"}],` + appTools + `}`
		if stream {
			body = strings.Replace(body, `{"model":"m",`, `{"model":"m","stream":true,`, 1)
		}
		rec := httptest.NewRecorder()
		agentRounds(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil), []byte(body), activity.Entry{}, s.serve, tools, chat.Plan(8192, 0))
		return rec
	}

	t.Run("offered both, the app's call goes back to it", func(t *testing.T) {
		box := &fakeToolbox{result: "Boil for 11 minutes."}
		s := &scriptedChat{replies: []string{readFileCall("pasta.md"), addToList}}
		rec := run(s, roundsFor(4, box), false)
		if len(s.sent) != 2 || len(box.asked) != 1 {
			t.Fatalf("%d rounds, agent's tool called %d times", len(s.sent), len(box.asked))
		}
		var offered []chat.Tool
		_ = json.Unmarshal(s.sent[0]["tools"], &offered)
		var names []string
		for _, o := range offered {
			names = append(names, o.Function.Name)
		}
		if !reflect.DeepEqual(names, []string{"read_file", "add_to_list"}) || string(s.sent[0]["tool_choice"]) != `"auto"` {
			t.Errorf("offered %v, tool_choice %s", names, s.sent[0]["tool_choice"])
		}
		var out struct {
			Choices []struct {
				Message struct {
					ToolCalls []chat.ToolCall `json:"tool_calls"`
				}
				FinishReason string `json:"finish_reason"`
			}
			Jaggery struct {
				Looked  []string
				LeftOut []string `json:"left_out"`
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%d %v: %s", rec.Code, err, rec.Body)
		}
		calls := out.Choices[0].Message.ToolCalls
		if len(calls) != 1 || calls[0].Function.Name != "add_to_list" || calls[0].ID != "a1" || out.Choices[0].FinishReason != "tool_calls" {
			t.Errorf("the app got %s", rec.Body)
		}
		if !reflect.DeepEqual(out.Jaggery.LeftOut, []string{"read_file"}) || !reflect.DeepEqual(out.Jaggery.Looked, []string{"read_file recipes/pasta.md"}) {
			t.Errorf("note %+v", out.Jaggery)
		}
	})

	t.Run("as a stream", func(t *testing.T) {
		s := &scriptedChat{replies: []string{addToList}}
		out := run(s, roundsFor(4, &fakeToolbox{}), true).Body.String()
		for _, want := range []string{`"tool_calls":[{"function":{"arguments":"{\"item\":\"penne\"}","name":"add_to_list"},"id":"a1","index":0,"type":"function"}]`, `"finish_reason":"tool_calls"`, "data: [DONE]"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s missing from:\n%s", want, out)
			}
		}
		if strings.Contains(out, `"x.md`) {
			t.Error("the agent's own call reached the app")
		}
	})

	t.Run("out of turns, no tools at all", func(t *testing.T) {
		s := &scriptedChat{replies: []string{readFileCall("a.md"), answered}}
		run(s, roundsFor(1, &fakeToolbox{}), false)
		if _, ok := s.sent[1]["tools"]; ok || s.sent[1]["tool_choice"] != nil {
			t.Errorf("last round: tools %s, tool_choice %s", s.sent[1]["tools"], s.sent[1]["tool_choice"])
		}
	})
}

// An agent whose file names shares reads only those, with any model; a
// hosted model reads shares only when they are named.
func TestAgentReadsTheSharesItNames(t *testing.T) {
	box := &fakeToolbox{}
	saved := agentShareTools
	agentShareTools = func(string, []string) chatToolbox { return box }
	t.Cleanup(func() { agentShareTools = saved })
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	named := agents.Current{Record: agents.Record{Name: "kitchen", Shares: []string{"recipes"}},
		Agent: agents.Agent{Tools: []string{"read_file", "list_shares"}, Shares: []string{"recipes"}}}

	tools := openAgentTools(r, named, chatModel{ID: "fake/m1", Hosted: "fake"}, nil, "")
	if tools == nil || tools.session == nil {
		t.Fatal("a hosted model wasn't given the shares its file names")
	}
	call := func(name, args string) string {
		c := chat.ToolCall{}
		c.Function.Name, c.Function.Arguments = name, args
		return tools.run(r, c)
	}
	box.result = "read"
	if got := call("read_file", `{"share":"recipes","path":"pasta.md"}`); got != "read" {
		t.Errorf("named share: %q", got)
	}
	for _, args := range []string{`{"share":"notes","path":"diary.md"}`, `{"path":"diary.md"}`} {
		if got := call("read_file", args); !strings.Contains(got, "can't use the share") {
			t.Errorf("%s: %q", args, got)
		}
	}
	if len(box.asked) != 1 {
		t.Errorf("calls that reached the shares: %v", box.asked)
	}
	box.result = "notes: on laptop, read-only\nrecipes: on nas, read-only\n"
	if got := call("list_shares", "{}"); got != "recipes: on nas, read-only\n" {
		t.Errorf("list_shares: %q", got)
	}
	if n := tools.note([]string{"recipes", "notes"}); !strings.Contains(n, `You may use only these: all of share "recipes".`) {
		t.Errorf("note: %s", n)
	}

	none := named
	none.Agent.Shares = []string{}
	if openAgentTools(r, none, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, nil, "") != nil {
		t.Error("shares: with no names still opened the shares")
	}
	all := named
	all.Agent.Shares = nil
	if tools := openAgentTools(r, all, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, nil, ""); tools == nil || tools.shares != nil {
		t.Error("an agent naming no shares should read them all with a model in the house")
	}
}

// The page and jag agent don't offer the shares to an agent that can read
// none of them.
func TestReadsShares(t *testing.T) {
	setUpExit(t, "2") // the hosted provider "fake", with model m1
	tools := []string{"read_file", "use_skill"}
	for _, c := range []struct {
		name  string
		info  agents.Info
		tools []string
	}{
		{"house model, all shares", agents.Info{Model: "qwen3:8b", Tools: tools}, tools},
		{"hosted, none named", agents.Info{Model: "fake/m1", Tools: tools}, []string{"use_skill"}},
		{"hosted, named", agents.Info{Model: "fake/m1", Tools: tools, Shares: []string{"recipes"}}, tools},
		{"shares: with no names", agents.Info{Model: "qwen3:8b", Tools: tools, Shares: []string{}}, []string{"use_skill"}},
	} {
		if got := readsShares(c.info).Tools; !reflect.DeepEqual(got, c.tools) {
			t.Errorf("%s: %v, want %v", c.name, got, c.tools)
		}
	}
}

// jag agent add says where a hosted agent's files go, and that one naming
// no shares reads none.
func TestAgentAddSaysWhereSharedFilesGo(t *testing.T) {
	setUpExit(t, "2")
	folder := t.TempDir()
	writeFiles(t, folder, map[string]string{
		"agents/kitchen.md": "---\nname: kitchen\ndescription: Plans meals.\nmodel: fake/m1\nshares: recipes\ntools: Read\n---\nHelp.\n",
		"agents/helper.md":  "---\nname: helper\ndescription: Helps.\nmodel: fake/m1\ntools: Read\n---\nHelp.\n",
	})
	out, err := captureStdout(t, func() error { return agentCmd([]string{"add", folder}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"shares     recipes, read-only, with read_file",
		"files it reads from these go to fake, outside the house",
		"shares     none: fake/m1 is a hosted model, so it reads only shares its file names",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%q missing from:\n%s", want, out)
		}
	}
}

// cannedShares answers each share tool with a fixed reply, and keeps the
// calls that reached it.
type cannedShares struct {
	replies map[string]string
	asked   []string
}

func (c *cannedShares) Call(_ context.Context, name, args string) string {
	c.asked = append(c.asked, name+" "+args)
	return c.replies[name]
}
func (c *cannedShares) Close() {}

// An agent whose file names files and folders inside a share uses only
// those: other paths are refused, and listings and searches above them are
// cut to them.
func TestAgentUsesOnlyThePathsItNames(t *testing.T) {
	shares := &cannedShares{replies: map[string]string{
		"read_file": "the file",
		"list_dir": "/ in family-share:\nRecipes/  folder  2026-12-01 10:00\nBaby Diary.md  2 KB  text/markdown  2026-12-01 10:00\n" +
			"Todo.md  1 KB  text/markdown  2026-12-01 10:00\nImportant Stuff.md  1 KB  text/markdown  2026-12-01 10:00\n",
		"search": "Todo.md:3: buy milk\nBaby Diary.md:9: milk at 6am\nRecipes/Coco Cake.md:2: 1/2 cup milk\nGrocery.md (name)\n",
	}}
	tools := &agentTools{session: shares, shares: []string{"family-share/Todo.md", "family-share/Recipes"}}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	call := func(name, args string) string {
		c := chat.ToolCall{}
		c.Function.Name, c.Function.Arguments = name, args
		return tools.run(r, c)
	}
	cases := []struct {
		name, tool, args string
		want, notWant    []string
	}{
		{"a named file", "read_file", `{"share":"family-share","path":"Todo.md"}`, []string{"the file"}, nil},
		{"in a named folder", "read_file", `{"share":"family-share","path":"Recipes/Coco Cake.md"}`, []string{"the file"}, nil},
		{"tidied path", "read_file", `{"share":"family-share","path":"/Recipes/../Todo.md"}`, []string{"the file"}, nil},
		{"another file", "read_file", `{"share":"family-share","path":"Baby Diary.md"}`, []string{"can't use Baby Diary.md"}, nil},
		{"escaping a named folder", "read_file", `{"share":"family-share","path":"Recipes/../Important Stuff.md"}`, []string{"can't use Important Stuff.md"}, nil},
		{"the top, listed", "list_dir", `{"share":"family-share"}`, []string{"/ in family-share:", "Recipes/  folder", "Todo.md  1 KB"}, []string{"Baby Diary", "Important"}},
		{"the top, searched", "search", `{"share":"family-share","query":"milk"}`, []string{"Todo.md:3: buy milk", "Recipes/Coco Cake.md:2"}, []string{"Baby Diary", "Grocery"}},
		{"another share", "read_file", `{"share":"jag-share","path":"Todo.md"}`, []string{`can't use the share "jag-share"`}, nil},
		{"the share's name in front of the path", "read_file", `{"share":"family-share","path":"family-share/Todo.md"}`, []string{"the file"}, nil},
		{"the share's name in front of another file", "read_file", `{"share":"family-share","path":"family-share/Baby Diary.md"}`, []string{"can't use family-share/Baby Diary.md"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := call(c.tool, c.args)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q missing from %q", w, got)
				}
			}
			for _, w := range c.notWant {
				if strings.Contains(got, w) {
					t.Errorf("%q in %q", w, got)
				}
			}
		})
	}
	if last := shares.asked[len(shares.asked)-1]; !strings.Contains(strings.Join(shares.asked, "\n"), `"path":"Todo.md","share":"family-share"`) {
		t.Errorf("the prefixed path wasn't passed on as Todo.md: %s", last)
	}
	want := `You may use only these: in share "family-share", the paths "Todo.md", "Recipes" (give share "family-share" and path "Todo.md").`
	if n := tools.note(nil); !strings.Contains(n, want) {
		t.Errorf("note: %s", n)
	}
	for _, a := range shares.asked {
		if strings.Contains(a, "Baby Diary") || strings.Contains(a, "Important") || strings.Contains(a, "jag-share") {
			t.Errorf("a refused call reached the share: %s", a)
		}
	}
}

// An agent whose tools name Write changes only the files its shares name,
// through the house's real MCP server; the old version is kept and the
// write is logged under the agent.
func TestAgentWritesOnlyTheFilesItNames(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	folder := t.TempDir()
	writeFiles(t, folder, map[string]string{"Todo.md": "- buy milk\n", "Diary.md": "private\n"})
	if _, err := shares.Add(dir, folder, "family", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	id := newIdentity(t, "desktop")
	_ = house.Save(dir, house.Snapshot{Self: house.Machine{MachineID: id.ID, Name: "desktop", Self: true, Reachable: true}})
	store, _ := home.Open(dir)
	mux := http.NewServeMux()
	registerMCP(mux, id, store)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	saved := agentShareTools
	agentShareTools = func(client string, only []string) chatToolbox {
		return mcpToolbox{endpoint: srv.URL + mcpPath, client: client, only: only}
	}
	t.Cleanup(func() { agentShareTools = saved })

	tools := []string{"read_file", agents.WriteFile}
	cur := agents.Current{Record: agents.Record{Name: "household", Tools: tools, Shares: []string{"family/Todo.md"}},
		Agent: agents.Agent{Tools: tools, Shares: []string{"family/Todo.md"}}}
	if !cur.Writes() {
		t.Fatal("the agent may not write")
	}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	at := openAgentTools(r, cur, chatModel{ID: "qwen3:8b", Tools: true, Context: 8192}, nil, "")
	if at == nil {
		t.Fatal("no tools")
	}
	defer at.close()
	var offered []string
	for _, o := range at.offer {
		offered = append(offered, o.Function.Name)
	}
	if !slices.Contains(offered, agents.WriteFile) || slices.Contains(offered, "delete_file") {
		t.Fatalf("offered %v", offered)
	}
	if n := at.note(nil); !strings.Contains(n, "write_file") || !strings.Contains(n, "read the file first") {
		t.Errorf("note: %s", n)
	}
	call := func(name, args string) string {
		c := chat.ToolCall{}
		c.Function.Name, c.Function.Arguments = name, args
		return at.run(r, c)
	}
	if got := call(agents.WriteFile, `{"share":"family","path":"Todo.md","content":"- buy milk\n- buy eggs\n"}`); !strings.Contains(got, "Wrote") {
		t.Fatalf("write: %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(folder, "Todo.md")); string(b) != "- buy milk\n- buy eggs\n" {
		t.Errorf("Todo.md is %q", b)
	}
	if got := call(agents.WriteFile, `{"share":"family","path":"Diary.md","content":"gone"}`); !strings.Contains(got, "can't use Diary.md") {
		t.Errorf("a write outside the named file: %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(folder, "Diary.md")); string(b) != "private\n" {
		t.Errorf("Diary.md changed: %q", b)
	}
	versions, err := shares.Versions(dir, "family", "Todo.md")
	if err != nil || len(versions) != 1 {
		t.Errorf("versions of Todo.md: %v, %v", versions, err)
	}
	entries, _ := shares.ReadLog(dir, time.Now())
	if len(entries) == 0 || entries[len(entries)-1].App != "agent/household" {
		t.Errorf("the write isn't logged under the agent: %+v", entries)
	}

	// Without Write in its tools when it was added, it doesn't write.
	cur.Record.Tools = []string{"read_file"}
	if cur.Writes() {
		t.Error("Write named after the agent was added was used")
	}
}

// An agent whose tools name Agent(kitchen) asks kitchen a task through
// ai.local, as an app would, and answers from what kitchen said. kitchen,
// asked by an agent, isn't offered ask_agent in turn, and never sees the
// field that says who asked.
func TestAgentAsksAnotherAgent(t *testing.T) {
	fake, dir, mux := setUpExit(t, "2")
	folder := addKitchen(t, dir, "fake/m1")
	writeFiles(t, folder, map[string]string{
		"agents/kitchen.md": "---\nname: kitchen\ndescription: Plans meals.\nmodel: fake/m1\ntools: Agent(planner)\n---\nYou help the household plan meals.\n",
		"agents/planner.md": "---\nname: planner\ndescription: Breaks a request into tasks.\nmodel: fake/m1\ntools: Agent(kitchen)\n---\nAsk the right agent.\n",
	})
	if _, _, err := agents.Add(dir, folder, time.Now()); err != nil {
		t.Fatal(err)
	}
	askKitchen := `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"k1","type":"function","function":{"name":"ask_agent","arguments":"{\"agent\":\"kitchen\",\"task\":\"Plan dinner tonight.\"}"}}]},"finish_reason":"tool_calls"}]}`
	kitchenSays := `{"choices":[{"message":{"role":"assistant","content":"Pasta tonight."},"finish_reason":"stop"}]}`
	fake.replies = []string{askKitchen, kitchenSays, answered}

	rec := chatCompletion(mux, `{"model":"agent/planner","messages":[{"role":"user","content":"what's for dinner?"}]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"looked":["ask_agent kitchen"]`) {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	got := fake.received()
	if len(got) != 3 {
		t.Fatalf("provider got %d requests", len(got))
	}
	if !strings.Contains(got[0], `"name":"ask_agent"`) || !strings.Contains(got[0], "- kitchen: Plans meals.") {
		t.Errorf("planner wasn't offered kitchen: %s", got[0])
	}
	if strings.Contains(got[1], "ask_agent") || strings.Contains(got[1], fromAgentField) || !strings.Contains(got[1], "Plan dinner tonight.") {
		t.Errorf("kitchen, asked by an agent: %s", got[1])
	}
	if !strings.Contains(got[2], `agent/kitchen answered:\nPasta tonight.`) {
		t.Errorf("planner didn't get kitchen's answer: %s", got[2])
	}
}

func TestAskAgentTool(t *testing.T) {
	savedAsk, savedList := agentAsk, listHouseAgents
	t.Cleanup(func() { agentAsk, listHouseAgents = savedAsk, savedList })
	listHouseAgents = func() []houseAgent {
		return []houseAgent{
			{agents.Info{Name: "planner", Description: "Plans."}, "desktop"},
			{agents.Info{Name: "kitchen", Description: "Plans meals."}, "desktop"},
			{agents.Info{Name: "home", Description: "Reads the house's sensors."}, "nas"},
			{agents.Info{Name: "kitchen", Description: "Plans meals."}, "nas"},
		}
	}
	var asked []string
	agentAsk = func(_ *http.Request, name string, body []byte) (int, []byte) {
		asked = append(asked, string(body))
		if name == "home" {
			return http.StatusServiceUnavailable, []byte(`{"error":{"message":"agent/home is on nas, which is away: check it with jag ping nas"}}`)
		}
		return http.StatusOK, []byte(`{"choices":[{"message":{"content":"Pasta."}}]}`)
	}
	ask := []string{agents.AskAgent}
	open := func(agentsNamed []string, m chatModel, from string) *agentTools {
		cur := agents.Current{Record: agents.Record{Name: "planner", Tools: ask, Agents: agentsNamed}, Agent: agents.Agent{Tools: ask, Agents: agentsNamed}}
		return openAgentTools(httptest.NewRequest(http.MethodPost, "/", nil), cur, m, nil, from)
	}
	house := chatModel{ID: "qwen3:4b", Tools: true, Context: 8192}
	names := func(at *agentTools) []string {
		if at == nil {
			return nil
		}
		var out []string
		for n := range at.asks {
			out = append(out, n)
		}
		slices.Sort(out)
		return out
	}
	if got := names(open(nil, house, "")); !reflect.DeepEqual(got, []string{"home", "kitchen"}) {
		t.Errorf("every agent but itself, once each: %v", got)
	}
	if got := names(open([]string{"kitchen"}, house, "")); !reflect.DeepEqual(got, []string{"kitchen"}) {
		t.Errorf("only the agents named: %v", got)
	}
	if open(nil, house, "orchestrator") != nil {
		t.Error("an agent asked by another was offered ask_agent")
	}
	if open(nil, chatModel{ID: "fake/m1", Hosted: "fake"}, "") != nil {
		t.Error("a hosted model was offered every agent")
	}
	if got := names(open([]string{"kitchen"}, chatModel{ID: "fake/m1", Hosted: "fake"}, "")); !reflect.DeepEqual(got, []string{"kitchen"}) {
		t.Errorf("a hosted model, agents named: %v", got)
	}

	at := open(nil, house, "")
	call := func(args string) string {
		c := chat.ToolCall{}
		c.Function.Name, c.Function.Arguments = agents.AskAgent, args
		return at.run(httptest.NewRequest(http.MethodPost, "/", nil), c)
	}
	for _, c := range []struct{ args, want string }{
		{`{"agent":"kitchen","task":"Dinner?"}`, "agent/kitchen answered:\nPasta."},
		{`{"agent":"home","task":"Lights?"}`, "agent/home couldn't answer: agent/home is on nas, which is away: check it with jag ping nas"},
		{`{"agent":"planner","task":"Plan."}`, `There is no agent "planner" to ask. The agents: home, kitchen.`},
		{`{"agent":"kitchen","task":" "}`, "Say what agent/kitchen should do: give the task."},
	} {
		if got := call(c.args); got != c.want {
			t.Errorf("%s: %q, want %q", c.args, got, c.want)
		}
	}
	if len(asked) != 2 || !strings.Contains(asked[0], `"jaggery_from_agent":"planner"`) || !strings.Contains(asked[0], `"model":"agent/kitchen"`) {
		t.Errorf("asked %v", asked)
	}
}

func TestTakeFromAgent(t *testing.T) {
	for _, c := range []struct{ body, from, left string }{
		{`{"model":"agent/kitchen","jaggery_from_agent":"planner"}`, "planner", `{"model":"agent/kitchen"}`},
		{`{"model":"agent/kitchen","jaggery_from_agent":"../x"}`, "agent", `{"model":"agent/kitchen"}`},
		{`{"model":"agent/kitchen"}`, "", `{"model":"agent/kitchen"}`},
	} {
		from, left := takeFromAgent([]byte(c.body))
		if from != c.from || string(left) != c.left {
			t.Errorf("%s: %q %s", c.body, from, left)
		}
	}
}

// The agents asked in one round are asked at the same time, and their
// answers come back in the order the model asked.
func TestAgentAsksAgentsAtOnce(t *testing.T) {
	savedAsk := agentAsk
	t.Cleanup(func() { agentAsk = savedAsk })
	var arrived sync.WaitGroup
	arrived.Add(2)
	agentAsk = func(_ *http.Request, name string, _ []byte) (int, []byte) {
		arrived.Done()
		done := make(chan struct{})
		go func() { arrived.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			return http.StatusOK, []byte(`{"choices":[{"message":{"content":"asked alone"}}]}`)
		}
		return http.StatusOK, []byte(`{"choices":[{"message":{"content":"` + name + ` done"}}]}`)
	}
	at := &agentTools{asks: map[string]string{"kitchen": "", "home": ""}, cur: agents.Current{Record: agents.Record{Name: "planner"}}}
	var calls []chat.ToolCall
	for _, a := range []string{"kitchen", "home"} {
		c := chat.ToolCall{}
		c.Function.Name, c.Function.Arguments = agents.AskAgent, `{"agent":"`+a+`","task":"go"}`
		calls = append(calls, c)
	}
	got := at.runAll(httptest.NewRequest(http.MethodPost, "/", nil), calls)
	want := []string{"agent/kitchen answered:\nkitchen done", "agent/home answered:\nhome done"}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(at.looked, []string{"ask_agent kitchen", "ask_agent home"}) {
		t.Errorf("got %q, looked %v", got, at.looked)
	}
}
