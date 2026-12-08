package mcpservers

import (
	"context"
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
)

type forecastIn struct {
	Town string `json:"town" jsonschema:"the town"`
}

// fakeServer is an MCP server with a read-only tool and one that changes
// things; it keeps the Authorization headers it was sent.
func fakeServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var auth []string
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "weather", Version: "1"}, nil)
		mcp.AddTool(s, &mcp.Tool{Name: "forecast", Description: "Tomorrow's weather.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(_ context.Context, _ *mcp.CallToolRequest, in forecastIn) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Rain in " + in.Town}}}, nil, nil
			})
		mcp.AddTool(s, &mcp.Tool{Name: "set_light", Description: "Turns a light on."},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "on"}}}, nil, nil
			})
		return s
	}, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &auth
}

func TestAddListAndCall(t *testing.T) {
	srv, auth := fakeServer(t)
	dir := t.TempDir()
	ctx := context.Background()
	headers := []string{"Authorization: Bearer sk-test"}

	tools, err := ListTools(ctx, srv.URL, headers, "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 || tools[0].Name != "forecast" || !tools[0].ReadOnly || tools[1].ReadOnly || !strings.Contains(string(tools[0].Schema), "town") {
		t.Fatalf("tools %+v", tools)
	}
	file, err := WriteHeaders(dir, "weather", headers)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(filepath.Join(dir, file)); info.Mode().Perm() != 0o600 {
		t.Errorf("header file mode %v", info.Mode().Perm())
	}
	s := Server{Name: "weather", URL: srv.URL, HeaderFile: file, Tools: tools, AddedAt: time.Now()}
	if err := Put(dir, s); err != nil {
		t.Fatal(err)
	}
	if got := Offered(dir); !reflect.DeepEqual(got, map[string][]string{"weather": {"forecast"}}) {
		t.Errorf("offered %v", got)
	}

	found, ok := Find(dir, "weather")
	if !ok {
		t.Fatal("not found")
	}
	session, err := Connect(ctx, dir, found, "agent/kitchen", "test")
	if err != nil {
		t.Fatal(err)
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "forecast", Arguments: map[string]any{"town": "Leeds"}})
	session.Close()
	if err != nil || res.Content[0].(*mcp.TextContent).Text != "Rain in Leeds" {
		t.Fatalf("call: %v %+v", err, res)
	}
	for _, a := range *auth {
		if a != "Bearer sk-test" {
			t.Errorf("a request went without the header: %q", a)
		}
	}

	if err := os.Chmod(filepath.Join(dir, file), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Connect(ctx, dir, found, "agent/kitchen", "test"); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("a header file others can read: %v", err)
	}

	if err := Remove(dir, "weather"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
		t.Error("the header file was kept")
	}
	if err := Remove(dir, "weather"); err == nil || !strings.Contains(err.Error(), "jag mcp lists them") {
		t.Errorf("removing twice: %v", err)
	}
}

func TestChecks(t *testing.T) {
	for _, n := range []string{"weather", "home-assistant", "a1"} {
		if CheckName(n) != nil {
			t.Errorf("%q refused", n)
		}
	}
	for _, n := range []string{"", "Weather", "a_b", "-x", strings.Repeat("a", 33)} {
		if CheckName(n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
	for _, u := range []string{"http://homeassistant.local:8123/mcp", "https://mcp.example.com/w"} {
		if _, err := CheckURL(u); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
	for _, u := range []string{"ftp://x", "homeassistant.local/mcp", "http://"} {
		if _, err := CheckURL(u); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
	if n, v, err := ParseHeader("authorization:  Bearer x "); err != nil || n != "Authorization" || v != "Bearer x" {
		t.Errorf("%q %q %v", n, v, err)
	}
	if _, _, err := ParseHeader("Bearer sk-secret-key"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("a bad header, or its value shown: %v", err)
	}
	if !Usable("weather", "forecast") || Usable("weather", "set light") || Usable("weather", strings.Repeat("x", 60)) {
		t.Error("Usable")
	}
}

func TestLog(t *testing.T) {
	l, err := OpenLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_ = l.Append(Call{At: now, Agent: "kitchen", Server: "weather", Tool: "forecast", Sent: 10, Got: 20})
	_ = l.Append(Call{At: now.Add(-40 * 24 * time.Hour), Agent: "kitchen", Server: "weather", Tool: "forecast"})
	l.Prune(now)
	if got, _ := l.Day(now); len(got) != 1 || got[0].Got != 20 {
		t.Errorf("today %+v", got)
	}
	if got, _ := l.Day(now.Add(-40 * 24 * time.Hour)); len(got) != 0 {
		t.Errorf("old day kept: %+v", got)
	}
}

func TestCompareAndRefresh(t *testing.T) {
	ro := func(n string) Tool { return Tool{Name: n, ReadOnly: true, Description: n} }
	rw := func(n string) Tool { return Tool{Name: n, Description: n} }
	s := Server{Name: "home", Tools: []Tool{ro("lights"), rw("set_light"), ro("temp"), rw("lock"), ro("old")}, Allowed: []string{"set_light", "lock"}}
	if got := names(s.Offered()); !reflect.DeepEqual(got, []string{"lights", "set_light", "temp", "lock", "old"}) {
		t.Fatalf("offered %v", got)
	}
	fresh := []Tool{ro("lights"), rw("set_light"), rw("temp"), ro("lock"), ro("new"), {Name: "lights2"}}
	fresh[0].Description = "Lights, now with colours."
	c := s.Compare(fresh)
	want := Change{Added: []string{"new", "lights2"}, Removed: []string{"old"}, NowChanges: []string{"temp"}, NowReadOnly: []string{"lock"}, Described: []string{"lights"}}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("compare %+v", c)
	}
	if s.Compare(s.Tools).Empty() != true {
		t.Error("the same list differs")
	}
	gone := Server{Name: "home", Tools: s.Tools, Allowed: []string{"set_light", "unlock"}}
	if got := gone.Refreshed(fresh).Allowed; !reflect.DeepEqual(got, []string{"set_light"}) {
		t.Errorf("allowed after refresh %v", got)
	}
	if got := names(s.Refreshed(fresh).Offered()); !reflect.DeepEqual(got, []string{"lights", "set_light", "lock", "new"}) {
		t.Errorf("offered after refresh %v", got)
	}
}

func names(ts []Tool) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}
