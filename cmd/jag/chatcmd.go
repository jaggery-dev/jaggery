package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/identity"
)

const chatHelp = `usage: jag chat          where the house chat lives, and what it holds
       jag chat here     move the house chat to this machine

The house chat is on the page at jaggery.local: threads the whole house
shares, each with its own model or agent, and memory the house can see,
delete and clear. It lives on one machine, the name holder when first used.
jag chat here copies the threads, memory and saved chats from that machine to
this one; the old machine then deletes its copy.

The chat folder holds memory.md and the saved chats as plain files. Lend it to
the house's agents with jag share add <folder> --name chat (read-only is
recommended: a writable share lets an agent add to what every request
includes).
`

func chatCmd(args []string) error {
	if len(args) == 0 {
		return chatStatus()
	}
	switch args[0] {
	case "here":
		if len(args) != 1 {
			return usagef("usage: jag chat here")
		}
		return chatHere()
	case "-h", "--help", "help":
		fmt.Print(chatHelp)
		return nil
	}
	return usagef("unknown command %q: see `jag chat --help`", args[0])
}

func chatStatus() error {
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	mine := loadChatClaim(dir)
	target, claimed := chatHome(loadHouse(), mine)
	folder := chat.FolderPath(dir)
	if jsonOutput {
		out := map[string]any{"machine": target.Name, "here": target.Self, "in_use": claimed}
		if target.Self {
			threads, _ := chat.LoadThreads(dir)
			turns := 0
			for _, c := range threads {
				turns += len(c.Turns)
			}
			facts, _ := chat.ReadMemory(folder)
			out["threads"], out["turns"], out["facts"], out["folder"], out["model"] = len(threads), turns, len(facts), folder, chat.LoadSettings(dir).Model
		}
		return emitJSON(out)
	}
	switch {
	case !claimed && target.Self:
		fmt.Println("the house chat hasn't been used yet; it starts on this machine (open jaggery.local)")
		return nil
	case !claimed:
		fmt.Printf("the house chat hasn't been used yet; it starts on %s, the name holder\n", target.Name)
		return nil
	case !target.Self:
		fmt.Printf("the house chat lives on %s; move it here with `jag chat here`\n", target.Name)
		return nil
	}
	threads, err := chat.LoadThreads(dir)
	if err != nil && len(threads) == 0 {
		return err
	}
	facts, err := chat.ReadMemory(folder)
	if err != nil {
		return err
	}
	model := chat.LoadSettings(dir).Model
	if model == "" {
		model = "the default (a model from the house)"
	}
	turns := 0
	for _, c := range threads {
		turns += len(c.Turns)
	}
	fmt.Printf("the house chat lives on this machine, since %s\n", mine.Local().Format("2 Jan 2006 15:04"))
	fmt.Printf("model    %s, for new threads\n", model)
	fmt.Printf("threads  %d, %d turns in all\n", len(threads), turns)
	if len(threads) > 0 {
		fmt.Printf("latest   %s, %s\n", threads[0].Title, threads[0].Updated.Local().Format("2 Jan 2006 15:04"))
	}
	fmt.Printf("memory   %d facts\n", len(facts))
	fmt.Printf("folder   %s\n", folder)
	if s, ok := sharedAs(dir, folder); ok {
		mode := "read-only"
		if s.Writable {
			mode = "writable"
		}
		fmt.Printf("shared   as %q, %s\n", s.Name, mode)
	} else {
		fmt.Printf("shared   no; lend it to agents with `jag share add %s --name chat`\n", folder)
	}
	return nil
}

// chatExport is the house chat as one machine hands it to another.
// Conversation is the most recently used thread, with the settings, for a
// machine from before threads, which reads only that.
type chatExport struct {
	Conversation chat.Conversation            `json:"conversation"`
	Threads      map[string]chat.Conversation `json:"threads,omitempty"`
	Settings     *chat.Settings               `json:"settings,omitempty"`
	Memory       string                       `json:"memory"`
	Saved        map[string]string            `json:"saved,omitempty"`
}

const maxChatExport = 64 << 20

// chatExportHandler hands the house chat to an approved machine taking it
// on (jag chat here). Secured port only.
func chatExportHandler(w http.ResponseWriter, r *http.Request) {
	dir, err := identity.StateDir()
	if err != nil || loadChatClaim(dir) == nil {
		chatError(w, http.StatusNotFound, "the house chat isn't on this machine")
		return
	}
	var ex chatExport
	if hc := houseChatHere; hc != nil {
		hc.mu.Lock()
		defer hc.mu.Unlock()
	}
	threads, err := chat.LoadThreads(dir)
	if err != nil {
		chatError(w, http.StatusInternalServerError, err.Error())
		return
	}
	settings := chat.LoadSettings(dir)
	ex.Settings = &settings
	total := 0
	for _, c := range threads {
		raw, _ := json.Marshal(c)
		if total += len(raw); total > maxChatExport {
			chatError(w, http.StatusRequestEntityTooLarge, "the threads and saved chats are over 64 MB: delete some threads, or move saved chats out of the chat folder, first")
			return
		}
		if ex.Threads == nil {
			ex.Threads = map[string]chat.Conversation{}
		}
		ex.Threads[c.ID] = c
	}
	if len(threads) > 0 {
		ex.Conversation = threads[0]
	}
	ex.Conversation.Model, ex.Conversation.Ratios = settings.Model, settings.Ratios
	folder := chat.FolderPath(dir)
	if raw, err := os.ReadFile(filepath.Join(folder, chat.MemoryFile)); err == nil {
		ex.Memory = string(raw)
	}
	entries, _ := os.ReadDir(filepath.Join(folder, chat.SavedDir))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(folder, chat.SavedDir, e.Name()))
		if err != nil {
			continue
		}
		if total += len(raw); total > maxChatExport {
			chatError(w, http.StatusRequestEntityTooLarge, "the threads and saved chats are over 64 MB: delete some threads, or move saved chats out of the chat folder, first")
			return
		}
		if ex.Saved == nil {
			ex.Saved = map[string]string{}
		}
		ex.Saved[e.Name()] = string(raw)
	}
	chatJSON(w, http.StatusOK, ex)
}

// chatHere copies the house chat from the machine holding it and claims it,
// newer than that machine's claim, which then steps down.
func chatHere() error {
	id, err := identity.Load()
	if err != nil {
		return err
	}
	dir, err := identity.StateDir()
	if err != nil {
		return err
	}
	mine := loadChatClaim(dir)
	target, claimed := chatHome(loadHouse(), mine)
	switch {
	case target.Self && claimed:
		fmt.Println("the house chat is already on this machine")
		return nil
	case !claimed:
		if err := writeChatClaim(dir, time.Now()); err != nil {
			return err
		}
		fmt.Println("the house chat now starts on this machine")
		return nil
	case !target.Reachable:
		return fmt.Errorf("the house chat is on %s, which is away: run this again when it's back", target.Name)
	}
	store, err := openStore()
	if err != nil {
		return err
	}
	peer, err := store.Get(target.MachineID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var ex chatExport
	err = peerGet(ctx, id, peer, chatExportPath, func(body io.Reader) error {
		return json.NewDecoder(io.LimitReader(body, 2*maxChatExport)).Decode(&ex)
	})
	if err != nil {
		return fmt.Errorf("copying the house chat from %s: %w", target.Name, err)
	}
	threads, err := importChat(dir, ex)
	if err != nil {
		return fmt.Errorf("copying the house chat from %s: %w", target.Name, err)
	}
	folder := chat.FolderPath(dir)
	if err := writeChatClaim(dir, time.Now()); err != nil {
		return err
	}
	fmt.Printf("the house chat is now on this machine: %d threads, memory and %d saved chats copied from %s, which deletes its copy within a few minutes\n",
		threads, len(ex.Saved), target.Name)
	fmt.Printf("if its chat folder was shared, lend this one instead: jag share add %s --name chat\n", folder)
	return nil
}

// importChat writes the chat another machine handed over: its threads (or,
// from a machine before threads, its conversation as the first thread),
// settings, memory and saved chats. It reports how many threads it wrote.
func importChat(dir string, ex chatExport) (threads int, err error) {
	folder := chat.FolderPath(dir)
	if err := os.MkdirAll(filepath.Join(folder, chat.SavedDir), 0o700); err != nil {
		return threads, err
	}
	if ex.Memory != "" {
		if err := os.WriteFile(filepath.Join(folder, chat.MemoryFile), []byte(ex.Memory), 0o600); err != nil {
			return threads, err
		}
	}
	for name, content := range ex.Saved {
		if name != filepath.Base(name) || !strings.HasSuffix(name, ".md") {
			continue // only plain file names from the other machine
		}
		if err := os.WriteFile(filepath.Join(folder, chat.SavedDir, name), []byte(content), 0o600); err != nil {
			return threads, err
		}
	}
	switch {
	case ex.Threads != nil:
		for id, c := range ex.Threads {
			c.ID = id
			if err := chat.SaveThread(dir, c); err != nil {
				return threads, fmt.Errorf("thread %q: %w", id, err)
			}
			threads++
		}
	case len(ex.Conversation.Turns) > 0:
		// From a machine before threads: its conversation is the first.
		if err := chat.SaveThread(dir, chat.FromConversation(ex.Conversation, time.Now().UTC())); err != nil {
			return threads, err
		}
		threads++
	}
	settings := chat.Settings{Model: ex.Conversation.Model, Ratios: ex.Conversation.Ratios}
	if ex.Settings != nil {
		settings = *ex.Settings
	}
	if err := chat.SaveSettings(dir, settings); err != nil {
		return threads, err
	}
	return threads, nil
}

// chatStepDown deletes this machine's copy of the house chat once another
// machine has taken it on with a newer claim (jag chat here there).
func chatStepDown(dir string) {
	mine := loadChatClaim(dir)
	if mine == nil {
		return
	}
	target, claimed := chatHome(loadHouse(), mine)
	if !claimed || target.Self || !target.Reachable || !target.Inventory.ChatSince.After(*mine) {
		return
	}
	if hc := houseChatHere; hc != nil {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		if len(hc.runs) > 0 {
			return // finish the answers first
		}
		hc.gen++
	}
	folder := chat.FolderPath(dir)
	_ = os.RemoveAll(filepath.Join(folder, chat.SavedDir))
	_ = chat.ClearMemory(folder)
	if err := os.RemoveAll(filepath.Join(dir, chat.ThreadsDir)); err != nil {
		fmt.Printf("house chat: deleting this machine's copy: %v\n", err)
		return
	}
	for _, f := range []string{chat.StateFile, chat.SettingsFile, chatClaimFile} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Printf("house chat: deleting this machine's copy: %v\n", err)
			return
		}
	}
	fmt.Printf("house chat: %s has taken it on; this machine's copy is deleted\n", target.Name)
}
