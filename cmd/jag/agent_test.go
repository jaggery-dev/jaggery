package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/airuntime"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/inventory"
	"github.com/jaggery-dev/jaggery/internal/shares"
)

// addKitchen writes an agent folder whose model is the fake hosted
// provider's, and adds it in the state directory.
func addKitchen(t *testing.T, dir, model string) string {
	t.Helper()
	folder := t.TempDir()
	files := map[string]string{
		"agents/kitchen.md":         "---\nname: kitchen\ndescription: Plans meals.\nmodel: " + model + "\nskills: meal-plan\n---\nYou help the household plan meals.\n",
		"skills/meal-plan/SKILL.md": "---\nname: meal-plan\ndescription: Use when someone asks what to cook this week.\n---\nPick five dinners, one with fish.\n",
	}
	for name, body := range files {
		p := filepath.Join(folder, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := agents.Add(dir, folder, time.Now()); err != nil {
		t.Fatal(err)
	}
	return folder
}

type sentMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func sentTo(t *testing.T, body string) (model string, msgs []sentMessage) {
	t.Helper()
	var req struct {
		Model    string        `json:"model"`
		Messages []sentMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("sent body: %v\n%s", err, body)
	}
	return req.Model, req.Messages
}

func TestAgentRequestGoesToItsModelWithInstructionsAndSkills(t *testing.T) {
	fake, dir, mux := setUpExit(t, "2")
	folder := addKitchen(t, dir, "fake/m1")

	rec := chatCompletion(mux, `{"model":"agent/kitchen","temperature":0.2,"messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"what's for dinner?"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	got := fake.received()
	if len(got) != 1 {
		t.Fatalf("provider got %d requests", len(got))
	}
	model, msgs := sentTo(t, got[0])
	if model != "m1" {
		t.Errorf("model sent %q, want m1", model)
	}
	if len(msgs) != 3 || msgs[0].Role != "system" || msgs[1].Content != "Be brief." || msgs[2].Content != "what's for dinner?" {
		t.Fatalf("messages: %+v", msgs)
	}
	for _, want := range []string{"You help the household plan meals.", "## meal-plan", "Pick five dinners, one with fish."} {
		if !strings.Contains(msgs[0].Content, want) {
			t.Errorf("instructions lack %q:\n%s", want, msgs[0].Content)
		}
	}
	if !strings.Contains(got[0], `"temperature":0.2`) {
		t.Errorf("the app's other settings were dropped: %s", got[0])
	}

	// An edit to the file applies to the next request, with no command.
	p := filepath.Join(folder, "agents", "kitchen.md")
	raw, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(raw), "plan meals", "plan meals in French", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	chatCompletion(mux, `{"model":"agent/kitchen","messages":[{"role":"user","content":"hi"}]}`)
	if _, msgs := sentTo(t, fake.received()[1]); !strings.Contains(msgs[0].Content, "in French") {
		t.Errorf("edit not used: %s", msgs[0].Content)
	}
}

func TestAgentRefusals(t *testing.T) {
	fake, dir, mux := setUpExit(t, "2")
	addKitchen(t, dir, "fake/m1")
	cases := []struct {
		name, body string
		status     int
		msg        string
	}{
		{"app tools", `{"model":"agent/kitchen","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}]}`, http.StatusBadRequest, "doesn't take the app's tools"},
		{"no messages", `{"model":"agent/kitchen","messages":[]}`, http.StatusBadRequest, "no messages"},
		{"unknown agent", `{"model":"agent/garden","messages":[{"role":"user","content":"hi"}]}`, http.StatusNotFound, `garden\" in the house: jag agent lists them`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := chatCompletion(mux, c.body)
			if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.msg) {
				t.Errorf("got %d %s, want %d containing %q", rec.Code, rec.Body, c.status, c.msg)
			}
		})
	}
	if n := len(fake.received()); n != 0 {
		t.Errorf("%d refused requests reached the provider", n)
	}
	// Empty tools are what some apps always send; they aren't a refusal.
	if rec := chatCompletion(mux, `{"model":"agent/kitchen","messages":[{"role":"user","content":"hi"}],"tools":[]}`); rec.Code != http.StatusOK {
		t.Errorf("empty tools: %d %s", rec.Code, rec.Body)
	}
}

func TestAgentListedInModels(t *testing.T) {
	_, dir, mux := setUpExit(t, "2")
	addKitchen(t, dir, "fake/m1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if !strings.Contains(rec.Body.String(), `"agent/kitchen"`) {
		t.Fatalf("models: %s", rec.Body)
	}
}

func TestAgentOnAMachineThatIsAway(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", dir)
	nas := house.Machine{MachineID: "9e1c", Name: "nas", Trust: home.Approved, Reachable: false,
		Inventory: inventory.Report{Agents: []agents.Info{{Name: "kitchen"}}}}
	if err := house.Save(dir, house.Snapshot{Self: house.Machine{MachineID: "71df", Name: "desktop", Self: true, Reachable: true}, Peers: []house.Machine{nas}}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerRouter(mux, nil, nil)
	rec := chatCompletion(mux, `{"model":"agent/kitchen","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "on nas, which is away") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	models := httptest.NewRecorder()
	mux.ServeHTTP(models, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if strings.Contains(models.Body.String(), "agent/kitchen") {
		t.Errorf("an agent on a machine that's away is listed: %s", models.Body)
	}
}

func TestAgentPeerHandlerServesOnlyAgentsAddedHere(t *testing.T) {
	fake, dir, _ := setUpExit(t, "2")
	addKitchen(t, dir, "fake/m1")
	h := agentPeerHandler(chatServerFor(nil, nil))
	ask := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/v1/agent", strings.NewReader(body)))
		return rec
	}
	if rec := ask(`{"model":"agent/kitchen","messages":[{"role":"user","content":"hi"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("kitchen: %d %s", rec.Code, rec.Body)
	}
	if rec := ask(`{"model":"agent/garden","messages":[{"role":"user","content":"hi"}]}`); rec.Code != http.StatusNotFound {
		t.Errorf("garden: %d", rec.Code)
	}
	if rec := ask(`{"model":"fake/m1","messages":[{"role":"user","content":"hi"}]}`); rec.Code != http.StatusNotFound {
		t.Errorf("a plain model through /v1/agent: %d", rec.Code)
	}
	if n := len(fake.received()); n != 1 {
		t.Errorf("provider got %d requests, want 1", n)
	}
}

func TestAgentBody(t *testing.T) {
	out, _, err := agentBody([]byte(`{"model":"agent/kitchen","stream":true,"messages":[{"role":"user","content":"hi"}]}`), "qwen3:8b", "")
	if err != nil {
		t.Fatal(err)
	}
	model, msgs := sentTo(t, string(out))
	if model != "qwen3:8b" || len(msgs) != 1 || !strings.Contains(string(out), `"stream":true`) {
		t.Errorf("no instructions should add no message: %s", out)
	}
	if _, status, err := agentBody([]byte(`not json`), "m", "x"); err == nil || status != http.StatusBadRequest {
		t.Errorf("bad JSON: %d %v", status, err)
	}
	if _, _, err := agentBody([]byte(`{"messages":[{"role":"user"}],"functions":[{"name":"f"}]}`), "m", "x"); err == nil {
		t.Error("old-style functions were accepted")
	}
}

func TestDefaultAgentModel(t *testing.T) {
	model := func(name string, size uint64, loaded bool, caps ...string) airuntime.Model {
		return airuntime.Model{Name: name, SizeBytes: size, Loaded: loaded, Capabilities: caps}
	}
	machine := func(name string, self, reachable bool, models ...airuntime.Model) house.Machine {
		return house.Machine{Name: name, Self: self, Reachable: reachable,
			Inventory: inventory.Report{Runtimes: []airuntime.Runtime{{Kind: airuntime.Ollama, Models: models}}}}
	}
	cases := []struct {
		name  string
		self  house.Machine
		peers []house.Machine
		want  string
	}{
		{"none", machine("desktop", true, true), nil, ""},
		{"smallest", machine("desktop", true, true, model("big", 9<<30, false), model("small", 2<<30, false)), nil, "small"},
		{"loaded beats smaller", machine("desktop", true, true, model("big", 9<<30, true), model("small", 2<<30, false)), nil, "big"},
		{"embedding models skipped", machine("desktop", true, true, model("nomic-embed-text", 1<<28, true, "embedding"), model("qwen3:8b", 5<<30, false, "completion", "tools")), nil, "qwen3:8b"},
		{"unknown size last", machine("desktop", true, true, model("mystery", 0, false), model("known", 9<<30, false)), nil, "known"},
		{"peer that's away skipped", machine("desktop", true, true), []house.Machine{machine("laptop", false, false, model("away", 1, true))}, ""},
		{"reachable peer counts", machine("desktop", true, true, model("here", 9<<30, false)), []house.Machine{machine("laptop", false, true, model("there", 1<<30, false))}, "there"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := defaultAgentModel(house.Snapshot{Self: c.self, Peers: c.peers})
			if got != c.want || ok != (c.want != "") {
				t.Errorf("got %q %v, want %q", got, ok, c.want)
			}
		})
	}
}

func TestWritableShareHolding(t *testing.T) {
	dir := t.TempDir()
	rw, ro := t.TempDir(), t.TempDir()
	if _, err := shares.Add(dir, rw, "house", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := shares.Add(dir, ro, "recipes", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	rwReal, _ := filepath.EvalSymlinks(rw)
	roReal, _ := filepath.EvalSymlinks(ro)
	if s, ok := writableShareHolding(dir, filepath.Join(rwReal, "agents", "kitchen.md")); !ok || s != "house" {
		t.Errorf("in the writable share: %q %v", s, ok)
	}
	if _, ok := writableShareHolding(dir, filepath.Join(roReal, "agents", "kitchen.md")); ok {
		t.Error("a read-only share was called writable")
	}
	if _, ok := writableShareHolding(dir, filepath.Join(rwReal+"-other", "kitchen.md")); ok {
		t.Error("a sibling folder counted as inside the share")
	}
}
