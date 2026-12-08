package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/mcpservers"
)

type townIn struct {
	Town string `json:"town" jsonschema:"the town"`
}

// weatherServer is an MCP server with a read-only tool and one that changes
// things. It keeps the towns it was asked about and the headers it got.
type weatherServer struct {
	mu    sync.Mutex
	towns []string
	auth  []string
	lit   bool
	// alerts: the server has added a tool since it was added.
	alerts bool
}

func startWeather(t *testing.T) (*weatherServer, string) {
	t.Helper()
	w := &weatherServer{}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "weather", Version: "1"}, nil)
		mcp.AddTool(s, &mcp.Tool{Name: "forecast", Description: "Tomorrow's weather in a town.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(_ context.Context, _ *mcp.CallToolRequest, in townIn) (*mcp.CallToolResult, any, error) {
				w.mu.Lock()
				w.towns = append(w.towns, in.Town)
				w.mu.Unlock()
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Rain in " + in.Town}}}, nil, nil
			})
		w.mu.Lock()
		alerts := w.alerts
		w.mu.Unlock()
		if alerts {
			mcp.AddTool(s, &mcp.Tool{Name: "alerts", Description: "Weather warnings.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
				func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "none"}}}, nil, nil
				})
		}
		mcp.AddTool(s, &mcp.Tool{Name: "set_light", Description: "Turns the porch light on."},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
				w.mu.Lock()
				w.lit = true
				w.mu.Unlock()
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "on"}}}, nil, nil
			})
		return s
	}, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.auth = append(w.auth, r.Header.Get("Authorization"))
		w.mu.Unlock()
		h.ServeHTTP(rw, r)
	}))
	t.Cleanup(srv.Close)
	return w, srv.URL
}

func TestMCPAddListRemove(t *testing.T) {
	_, url := startWeather(t)
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)

	out, err := captureStdout(t, func() error {
		return mcpCmd([]string{"add", "weather", url, "--header", "Authorization: Bearer sk-test"})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"added weather", "offered to agents, read-only   forecast", "not offered, may change things set_light", "headers kept in mcp-weather.headers"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q missing from:\n%s", want, out)
		}
	}
	if strings.Contains(out, "sk-test") {
		t.Error("the header's value was shown")
	}
	if err := mcpCmd([]string{"add", "weather", url}); err == nil || !strings.Contains(err.Error(), "jag mcp remove weather") {
		t.Errorf("adding twice: %v", err)
	}
	if err := mcpCmd([]string{"add", "far", "http://mcp.example.com/w", "--header", "Authorization: Bearer x"}); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Errorf("headers over http outside the house: %v", err)
	}
	if err := mcpCmd([]string{"add", "Bad_Name", url}); err == nil {
		t.Error("a bad name was accepted")
	}

	jsonOutput = true
	out, err = captureStdout(t, func() error { return mcpCmd(nil) })
	jsonOutput = false
	if err != nil {
		t.Fatal(err)
	}
	var list struct{ Data struct{ Servers []mcpJSON } }
	if json.Unmarshal([]byte(out), &list) != nil || len(list.Data.Servers) != 1 || list.Data.Servers[0].Offered[0] != "forecast" || !list.Data.Servers[0].Headers {
		t.Errorf("list: %s", out)
	}
	if strings.Contains(out, "sk-test") {
		t.Error("the header's value was listed")
	}
	if err := mcpCmd([]string{"remove", "weather"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mcp-weather.headers")); !os.IsNotExist(err) {
		t.Error("headers kept after remove")
	}
}

func TestHostInHouse(t *testing.T) {
	for host, want := range map[string]bool{
		"homeassistant.local": true, "nas": true, "192.0.2.10": false, "10.0.0.4": true, "127.0.0.1": true,
		"fe80::1": true, "mcp.example.com": false, "2001:db8::1": false, "router.home.arpa": true,
	} {
		if got := hostInHouse(host); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
}

const askWeather = `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[` +
	`{"id":"c1","type":"function","function":{"name":"mcp__weather__forecast","arguments":"{\"town\":\"Leeds\"}"}},` +
	`{"id":"c2","type":"function","function":{"name":"mcp__weather__set_light","arguments":"{}"}}]}}]}`

// An agent that names a server is offered its read-only tools and calls
// them; the tool that changes things isn't offered, and a call to it
// anyway is refused. Each call is in jag agent log.
func TestAgentCallsAnMCPServer(t *testing.T) {
	fake, dir, mux := setUpExit(t, "2")
	weather, url := startWeather(t)
	folder := addKitchen(t, dir, "fake/m1")
	writeFiles(t, folder, map[string]string{
		"agents/kitchen.md": "---\nname: kitchen\ndescription: Plans meals.\nmodel: fake/m1\nmcpServers: weather\n---\nPlan meals for the weather.\n",
	})
	if _, _, err := agents.Add(dir, folder, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := mcpCmd([]string{"add", "weather", url, "--header", "Authorization: Bearer sk-test"}); err != nil {
		t.Fatal(err)
	}
	log, err := mcpservers.OpenLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	saved := agentCalls
	agentCalls = log
	t.Cleanup(func() { agentCalls = saved })
	fake.replies = []string{askWeather, answered}

	rec := chatCompletion(mux, `{"model":"agent/kitchen","messages":[{"role":"user","content":"what should we cook tomorrow?"}]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"looked":["mcp__weather__forecast","mcp__weather__set_light"]`) {
		t.Fatalf("%d: %s", rec.Code, rec.Body)
	}
	got := fake.received()
	if len(got) != 2 {
		t.Fatalf("%d rounds", len(got))
	}
	if !strings.Contains(got[0], `"name":"mcp__weather__forecast"`) || strings.Contains(got[0], "set_light") || !strings.Contains(got[0], `"town"`) {
		t.Errorf("first round offered: %s", got[0])
	}
	if !strings.Contains(got[1], "Rain in Leeds") || !strings.Contains(got[1], "isn't offered to this agent") {
		t.Errorf("second round: %s", got[1])
	}
	if weather.lit || len(weather.towns) != 1 || weather.towns[0] != "Leeds" {
		t.Errorf("server: lit %v, towns %v", weather.lit, weather.towns)
	}
	for _, a := range weather.auth {
		if a != "Bearer sk-test" {
			t.Errorf("a request without the header: %q", a)
		}
	}
	calls, _ := log.Day(time.Now())
	if len(calls) != 1 || calls[0].Agent != "kitchen" || calls[0].Server != "weather" || calls[0].Tool != "forecast" || calls[0].Failed || calls[0].Got == 0 {
		t.Errorf("log: %+v", calls)
	}
	out, err := captureStdout(t, func() error { return agentLog(nil) })
	if err != nil || !strings.Contains(out, "agent/kitchen") || !strings.Contains(out, "weather forecast") || strings.Contains(out, "Leeds") {
		t.Errorf("jag agent log: %v\n%s", err, out)
	}

	// Once a person allows it, the tool that changes things is offered and run.
	if _, err := captureStdout(t, func() error { return mcpCmd([]string{"allow", "weather", "set_light"}) }); err != nil {
		t.Fatal(err)
	}
	fake.replies = []string{askWeather, answered}
	if rec := chatCompletion(mux, `{"model":"agent/kitchen","messages":[{"role":"user","content":"and the porch light?"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("%d: %s", rec.Code, rec.Body)
	}
	if got := fake.received(); !strings.Contains(got[2], `"name":"mcp__weather__set_light"`) {
		t.Errorf("set_light not offered once allowed: %s", got[2])
	}
	if !weather.lit {
		t.Error("the allowed tool didn't run")
	}
}

func offeredNow(t *testing.T, dir string) []string {
	t.Helper()
	return mcpservers.Offered(dir)["weather"]
}

func TestMCPAllowAndRefresh(t *testing.T) {
	weather, url := startWeather(t)
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	if _, err := captureStdout(t, func() error { return mcpCmd([]string{"add", "weather", url}) }); err != nil {
		t.Fatal(err)
	}
	if got := offeredNow(t, dir); !reflect.DeepEqual(got, []string{"forecast"}) {
		t.Fatalf("offered %v", got)
	}

	out, err := captureStdout(t, func() error { return mcpCmd([]string{"allow", "weather", "set_light"}) })
	if err != nil || !strings.Contains(out, "anyone on the home network") || !strings.Contains(out, "jag mcp disallow weather set_light") {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	if got := offeredNow(t, dir); !reflect.DeepEqual(got, []string{"forecast", "set_light"}) {
		t.Errorf("after allow %v", got)
	}
	if err := mcpCmd([]string{"allow", "weather", "forecast"}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("allowing a read-only tool: %v", err)
	}
	if err := mcpCmd([]string{"allow", "weather", "alerts"}); err == nil || !strings.Contains(err.Error(), "jag mcp refresh weather") {
		t.Errorf("allowing a tool not kept: %v", err)
	}
	if err := mcpCmd([]string{"allow", "garden", "x"}); err == nil || !strings.Contains(err.Error(), "jag mcp lists them") {
		t.Errorf("allowing on a server not added: %v", err)
	}
	if _, err := captureStdout(t, func() error { return mcpCmd([]string{"disallow", "weather", "set_light"}) }); err != nil {
		t.Fatal(err)
	}
	if got := offeredNow(t, dir); !reflect.DeepEqual(got, []string{"forecast"}) {
		t.Errorf("after disallow %v", got)
	}

	// A tool the server adds later waits for a person to refresh.
	weather.mu.Lock()
	weather.alerts = true
	weather.mu.Unlock()
	if got := offeredNow(t, dir); !reflect.DeepEqual(got, []string{"forecast"}) {
		t.Errorf("a new tool was offered before refresh: %v", got)
	}
	out, err = captureStdout(t, func() error { return mcpCmd([]string{"refresh", "weather"}) })
	if err != nil || !strings.Contains(out, "new, offered (read-only)") || !strings.Contains(out, "alerts") {
		t.Fatalf("refresh: %v\n%s", err, out)
	}
	if got := offeredNow(t, dir); !reflect.DeepEqual(got, []string{"alerts", "forecast"}) {
		t.Errorf("after refresh %v", got)
	}
	out, _ = captureStdout(t, func() error { return mcpCmd([]string{"refresh", "weather"}) })
	if !strings.Contains(out, "haven't changed") {
		t.Errorf("second refresh: %s", out)
	}
}

// jag agent shows what each agent can use, as the page does, and says when
// a server it names isn't added.
func TestAgentListShowsWhatItCanUse(t *testing.T) {
	_, url := startWeather(t)
	dir, folder := t.TempDir(), t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	writeFiles(t, folder, map[string]string{
		"agents/kitchen.md":         "---\nname: kitchen\ndescription: Plans meals.\nskills: meal-plan\nmcpServers: weather, home\ntools: Read, mcp__weather, mcp__home\n---\nPlan meals.\n",
		"skills/meal-plan/SKILL.md": "---\nname: meal-plan\ndescription: Plans the week.\n---\nPick five.\n",
	})
	if err := mcpCmd([]string{"add", "weather", url}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := agents.Add(dir, folder, time.Now()); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, listAgents)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "it names the server home, which isn't added here: add it with jag mcp add home <url>") || strings.Contains(out, "server weather,") {
		t.Errorf("list:\n%s", out)
	}

	jsonOutput = true
	out, err = captureStdout(t, listAgents)
	jsonOutput = false
	if err != nil {
		t.Fatal(err)
	}
	var list struct{ Data struct{ Agents []agentJSON } }
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Data.Agents) != 1 {
		t.Fatalf("%v: %s", err, out)
	}
	a := list.Data.Agents[0]
	want := []agents.ServerInfo{{Name: "weather", Tools: []string{"forecast"}}, {Name: "home", Missing: true}}
	if !reflect.DeepEqual(a.Servers, want) || !reflect.DeepEqual(a.Skills, []string{"meal-plan"}) || !reflect.DeepEqual(a.Tools, []string{"read_file"}) {
		t.Errorf("agent %+v", a)
	}
}

// A person can share a folder, add an agent, an app or an MCP server before
// jag up has made the state folder.
func TestAddsBeforeTheStateFolderExists(t *testing.T) {
	_, url := startWeather(t)
	folder := t.TempDir()
	writeFiles(t, folder, map[string]string{"agents/kitchen.md": "---\nname: kitchen\ndescription: Plans meals.\n---\nPlan meals.\n"})
	cases := []struct {
		name string
		run  func() error
	}{
		{"share", func() error { return share([]string{"add", folder, "--name", "recipes"}) }},
		{"agent", func() error { return agentCmd([]string{"add", folder}) }},
		{"app", func() error { return appsCmd([]string{"add", "photos", "--url", "http://192.0.2.10:2342"}) }},
		{"mcp", func() error {
			return mcpCmd([]string{"add", "weather", url, "--header", "Authorization: Bearer sk-test"})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "jaggery")
			t.Setenv("JAGGERY_STATE_DIR", dir)
			if _, err := captureStdout(t, c.run); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("state folder: %v, %v", info, err)
			}
		})
	}
}
