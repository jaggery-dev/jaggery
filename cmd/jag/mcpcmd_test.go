package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
}
