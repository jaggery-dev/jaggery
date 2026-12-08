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

	"github.com/jaggery-dev/jaggery/internal/airuntime"
	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/house"
)

// sendIn sends a message and returns the thread it went to, from the
// stream's start event.
func sendIn(t *testing.T, h http.Handler, body string) (chat.ThreadInfo, string) {
	t.Helper()
	rec := chatDo(h, http.MethodPost, "send", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("send %s: %d %s", body, rec.Code, rec.Body)
	}
	return startedThread(t, rec.Body.String()), rec.Body.String()
}

func startedThread(t *testing.T, stream string) chat.ThreadInfo {
	t.Helper()
	for _, block := range strings.Split(stream, "\n\n") {
		if data, ok := strings.CutPrefix(block, "event: start\ndata: "); ok {
			var ev struct {
				Thread chat.ThreadInfo `json:"thread"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatal(err)
			}
			return ev.Thread
		}
	}
	t.Fatalf("no start event in %q", stream)
	return chat.ThreadInfo{}
}

func stateOf(t *testing.T, h http.Handler, thread string) map[string]any {
	t.Helper()
	rec := chatDo(h, http.MethodGet, "state?thread="+thread, "")
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("state: %v: %s", err, rec.Body)
	}
	return out
}

// Two threads, each with its own model, answered at the same time.
func TestHouseChatThreadsAtOnce(t *testing.T) {
	fake := &fakeModel{answer: "Hello, Alex.", prompt: 100}
	machines := []house.Machine{machine("laptop", true, true,
		airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192},
		airuntime.Model{Name: "llama3.2:3b", Loaded: true, ContextTokens: 8192})}
	hc := newHouseChat(t.TempDir(), fake, func() []house.Machine { return machines }, func() []chatProvider { return nil })
	hc.compacted = make(chan struct{}, 100)
	h := hc.handler()

	a, _ := sendIn(t, h, `{"new":true,"model":"qwen3:4b","text":"Plan the weekend"}`)
	<-hc.compacted
	if a.Title != "Plan the weekend" || a.Model != "qwen3:4b" {
		t.Errorf("thread a: %+v", a)
	}

	// a is answering, slowly; a second thread starts and is answered.
	fake.mu.Lock()
	fake.block = make(chan struct{})
	fake.mu.Unlock()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- chatDo(h, http.MethodPost, "send", `{"thread":"`+a.ID+`","text":"And Sunday?"}`) }()
	for {
		hc.mu.Lock()
		busy := hc.runs[a.ID] != nil
		hc.mu.Unlock()
		if busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if rec := chatDo(h, http.MethodPost, "send", `{"thread":"`+a.ID+`","text":"me too"}`); rec.Code != http.StatusConflict {
		t.Errorf("a second question in a busy thread: %d", rec.Code)
	}
	st := stateOf(t, h, a.ID)
	if ans := st["answering"].([]any); len(ans) != 1 || ans[0] != a.ID {
		t.Errorf("answering: %v", ans)
	}
	fake.mu.Lock()
	fake.block = nil
	fake.mu.Unlock()
	b, _ := sendIn(t, h, `{"new":true,"model":"llama3.2:3b","text":"Which bins go out?"}`)
	<-hc.compacted
	if b.ID == a.ID || b.Model != "llama3.2:3b" {
		t.Errorf("thread b: %+v", b)
	}
	chatDo(h, http.MethodPost, "stop", `{"thread":"`+a.ID+`"}`)
	<-done
	<-hc.compacted

	ca, _ := chat.LoadThread(hc.dir, a.ID)
	cb, _ := chat.LoadThread(hc.dir, b.ID)
	if len(ca.Turns) != 4 || ca.Turns[3].Model != "qwen3:4b" || !ca.Turns[3].Stopped {
		t.Errorf("thread a: %+v", ca.Turns)
	}
	if len(cb.Turns) != 2 || cb.Turns[1].Model != "llama3.2:3b" {
		t.Errorf("thread b: %+v", cb.Turns)
	}
	// The list: most recently used first. Stopping a's answer saved it last.
	list := stateOf(t, h, "")["threads"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["id"] != a.ID {
		t.Errorf("list: %v", list)
	}
	if got := stateOf(t, h, b.ID)["model"]; got != "llama3.2:3b" {
		t.Errorf("thread b's model in the state: %v", got)
	}

	// Changing a thread's model leaves the other's alone, and is what new
	// threads start with.
	if rec := chatDo(h, http.MethodPost, "model", `{"thread":"`+b.ID+`","model":"qwen3:4b"}`); rec.Code != http.StatusOK {
		t.Fatalf("model: %d %s", rec.Code, rec.Body)
	}
	<-hc.compacted
	if ca, _ := chat.LoadThread(hc.dir, a.ID); ca.Model != "qwen3:4b" {
		t.Errorf("a's model: %q", ca.Model)
	}
	if s := chat.LoadSettings(hc.dir); s.Model != "qwen3:4b" {
		t.Errorf("new threads' model: %q", s.Model)
	}
	if got := stateOf(t, h, "new"); got["thread"] != nil || len(got["turns"].([]any)) != 0 || got["model"] != "qwen3:4b" {
		t.Errorf("a new thread's state: %v", got)
	}
}

func TestHouseChatFindRenameDelete(t *testing.T) {
	hc, fake, h := testHouseChat(t, 8192)
	a, _ := sendIn(t, h, `{"new":true,"text":"Plan the weekend"}`)
	<-hc.compacted
	sendIn(t, h, `{"thread":"`+a.ID+`","text":"Somewhere by the sea"}`)
	<-hc.compacted
	fake.answer = "Try the Lake District."
	sendIn(t, h, `{"thread":"`+a.ID+`","text":"Or the hills?"}`)
	<-hc.compacted
	fake.answer = "Recycling."
	b, _ := sendIn(t, h, `{"new":true,"text":"Which bins go out?"}`)
	<-hc.compacted

	find := func(q string) []chat.ThreadInfo {
		rec := chatDo(h, http.MethodGet, "threads?q="+q, "")
		var out struct{ Threads []chat.ThreadInfo }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("find %q: %d %s", q, rec.Code, rec.Body)
		}
		return out.Threads
	}
	if got := find("lake+district"); len(got) != 1 || got[0].ID != a.ID {
		t.Errorf("found by a word in its third answer: %+v", got)
	}
	if got := find(""); len(got) != 2 || got[0].ID != b.ID {
		t.Errorf("nothing typed lists them all, newest first: %+v", got)
	}
	if got := find("volcano"); len(got) != 0 {
		t.Errorf("found %+v", got)
	}

	if rec := chatDo(h, http.MethodPost, "rename", `{"thread":"`+a.ID+`","title":"  Weekend  away "}`); rec.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	if c, _ := chat.LoadThread(hc.dir, a.ID); c.Title != "Weekend away" {
		t.Errorf("title: %q", c.Title)
	}
	if rec := chatDo(h, http.MethodPost, "rename", `{"thread":"`+a.ID+`","title":" "}`); rec.Code != http.StatusBadRequest {
		t.Errorf("an empty title: %d", rec.Code)
	}
	if rec := chatDo(h, http.MethodPost, "rename", `{"thread":"20200101-000000-abcdef","title":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("renaming a thread that isn't there: %d", rec.Code)
	}

	// Deleting a thread mid-answer ends the answer, and nothing comes back.
	fake.mu.Lock()
	fake.block = make(chan struct{})
	fake.mu.Unlock()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- chatDo(h, http.MethodPost, "send", `{"thread":"`+a.ID+`","text":"Pack what?"}`) }()
	for {
		hc.mu.Lock()
		busy := hc.runs[a.ID] != nil
		hc.mu.Unlock()
		if busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if rec := chatDo(h, http.MethodPost, "delete", `{"thread":"`+a.ID+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := <-done; !strings.Contains(rec.Body.String(), "the thread was deleted") {
		t.Errorf("the answer to a deleted thread: %s", rec.Body)
	}
	if _, err := os.Stat(filepath.Join(hc.dir, chat.ThreadsDir, a.ID+".json")); !os.IsNotExist(err) {
		t.Errorf("the deleted thread is on disk: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(hc.dir, chat.ThreadsDir, b.ID+".json"))
	if strings.Contains(string(raw), "Lake District") {
		t.Error("another thread holds the deleted one's turns")
	}
	if st := stateOf(t, h, a.ID); st["thread_gone"] != a.ID {
		t.Errorf("a page on the deleted thread: %v", st["thread_gone"])
	}
	if rec := chatDo(h, http.MethodPost, "delete", `{"thread":"`+a.ID+`"}`); rec.Code != http.StatusNotFound {
		t.Errorf("deleting it again: %d", rec.Code)
	}
}

// A page from before threads sends no thread: its messages go to the most
// recently used one, and Clear deletes that one.
func TestHouseChatPagesBeforeThreads(t *testing.T) {
	hc, _, h := testHouseChat(t, 8192)
	first, _ := sendIn(t, h, `{"text":"Plan the weekend"}`)
	<-hc.compacted
	again, _ := sendIn(t, h, `{"text":"And Sunday?"}`)
	<-hc.compacted
	if again.ID != first.ID {
		t.Errorf("a message with no thread started another: %s, %s", first.ID, again.ID)
	}
	st := chatState(t, h)
	if len(st["turns"].([]any)) != 4 {
		t.Errorf("the state with no thread is the latest thread's: %v", st["turns"])
	}
	if rec := chatDo(h, http.MethodPost, "send", `{"thread":"20200101-000000-abcdef","text":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("a thread that isn't there: %d %s", rec.Code, rec.Body)
	}
	if rec := chatDo(h, http.MethodPost, "save", ""); rec.Code != http.StatusOK {
		t.Errorf("save: %d %s", rec.Code, rec.Body)
	}
	chatDo(h, http.MethodPost, "clear", "")
	if list, _ := chat.LoadThreads(hc.dir); len(list) != 0 {
		t.Errorf("clear left %+v", list)
	}
}

// The conversation from before threads becomes the first thread when the
// chat starts.
func TestHouseChatMigrates(t *testing.T) {
	dir := t.TempDir()
	old := chat.Conversation{Model: "qwen3:4b", Turns: []chat.Turn{{Role: "user", Content: "Plan the weekend", At: time.Now().UTC()}, {Role: "assistant", Content: "Sure."}}}
	raw, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(dir, chat.StateFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	machines := []house.Machine{machine("laptop", true, true, airuntime.Model{Name: "qwen3:4b", Loaded: true, ContextTokens: 8192})}
	hc := newHouseChat(dir, &fakeModel{}, func() []house.Machine { return machines }, func() []chatProvider { return nil })
	st := stateOf(t, hc.handler(), "")
	th, _ := st["thread"].(map[string]any)
	if th == nil || th["title"] != "Plan the weekend" || len(st["turns"].([]any)) != 2 || st["model"] != "qwen3:4b" {
		t.Errorf("state: %v", st)
	}
}

// jag chat here: the machine holding the chat hands over every thread, and
// one from before threads still gets the latest as its conversation.
func TestHouseChatHandOver(t *testing.T) {
	from := t.TempDir()
	t.Setenv("JAGGERY_STATE_DIR", from)
	if err := writeChatClaim(from, time.Now()); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 22, 15, 30, 0, 0, time.UTC)
	older := chat.Conversation{ID: chat.NewThreadID(at), Title: "Weekend", Created: at, Updated: at, Turns: []chat.Turn{{Role: "user", Content: "Plan the weekend"}}}
	newer := chat.Conversation{ID: chat.NewThreadID(at), Title: "Bins", Created: at, Updated: at.Add(time.Hour), Model: "qwen3:4b", Turns: []chat.Turn{{Role: "user", Content: "Which bins?"}}}
	for _, c := range []chat.Conversation{older, newer} {
		if err := chat.SaveThread(from, c); err != nil {
			t.Fatal(err)
		}
	}
	_ = chat.SaveSettings(from, chat.Settings{Model: "qwen3:4b", Ratios: map[string]float64{"qwen3:4b": 2.8}})
	if _, err := chat.AddFact(chat.FolderPath(from), "Alex is vegetarian"); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	chatExportHandler(rec, httptest.NewRequest(http.MethodGet, chatExportPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("export: %d %s", rec.Code, rec.Body)
	}
	var ex chatExport
	if err := json.Unmarshal(rec.Body.Bytes(), &ex); err != nil {
		t.Fatal(err)
	}
	if len(ex.Threads) != 2 || ex.Conversation.Turns[0].Content != "Which bins?" || ex.Conversation.Ratios["qwen3:4b"] != 2.8 {
		t.Errorf("export: %d threads, conversation %+v", len(ex.Threads), ex.Conversation)
	}
	// What a machine from before threads reads of it: the latest thread.
	var old struct {
		Conversation struct {
			Model string
			Turns []chat.Turn
		}
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &old)
	if old.Conversation.Model != "qwen3:4b" || len(old.Conversation.Turns) != 1 {
		t.Errorf("an older machine reads %+v", old.Conversation)
	}

	to := t.TempDir()
	n, err := importChat(to, ex)
	if err != nil || n != 2 {
		t.Fatalf("import: %d %v", n, err)
	}
	if got, err := chat.LoadThread(to, older.ID); err != nil || got.Title != "Weekend" {
		t.Errorf("the older thread: %+v %v", got, err)
	}
	if s := chat.LoadSettings(to); s.Model != "qwen3:4b" || s.Ratios["qwen3:4b"] != 2.8 {
		t.Errorf("settings: %+v", s)
	}
	if facts, _ := chat.ReadMemory(chat.FolderPath(to)); len(facts) != 1 {
		t.Errorf("memory: %v", facts)
	}

	// From a machine before threads: its conversation is the first thread.
	to = t.TempDir()
	n, err = importChat(to, chatExport{Conversation: chat.Conversation{Model: "qwen3:4b", Turns: []chat.Turn{{Role: "user", Content: "Hi", At: at}}}})
	if list, _ := chat.LoadThreads(to); err != nil || n != 1 || len(list) != 1 || list[0].Title != "Hi" {
		t.Errorf("from an older machine: %d %v %+v", n, err, list)
	}
	if s := chat.LoadSettings(to); s.Model != "qwen3:4b" {
		t.Errorf("settings from an older machine: %+v", s)
	}
}
