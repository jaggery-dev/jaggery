package main

// Skills that keep a file (the Goofy format): the chat adds a line, finishes
// an item or undoes its last change, in the skill's own file in the skill's
// own share. Writes go through the shares, so they need a writable share,
// keep the old version for 30 days and are in `jag files log` under
// "house chat".

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/identity"
	"github.com/jaggery-dev/jaggery/internal/shares"
)

// chatFiles reads and writes files in the shares.
type chatFiles interface {
	// Read returns a file's text; exists is false for no such file.
	Read(ctx context.Context, share, p string) (text string, exists bool, err error)
	Write(ctx context.Context, share, p, text string) error
	Delete(ctx context.Context, share, p string) error
}

// shareFiles is chatFiles through the house's shares.
type shareFiles struct {
	id    *identity.Identity
	store *home.Store
}

var chatFileCaller = fileCaller{App: "house chat"}

func (f shareFiles) Read(ctx context.Context, share, p string) (string, bool, error) {
	resp, _, err := doFiles(ctx, f.id, f.store, shares.Request{Op: shares.OpRead, Share: share, Path: p}, chatFileCaller)
	if err != nil {
		if strings.Contains(err.Error(), "no such file") {
			return "", false, nil
		}
		return "", false, err
	}
	if !resp.Text {
		return "", true, fmt.Errorf("%s isn't a text file", p)
	}
	if resp.Size > int64(len(resp.Data)) {
		return "", true, fmt.Errorf("%s is too big to change safely (over %d KiB)", p, shares.MaxRead>>10)
	}
	return string(resp.Data), true, nil
}

func (f shareFiles) Write(ctx context.Context, share, p, text string) error {
	_, _, err := doFiles(ctx, f.id, f.store, shares.Request{Op: shares.OpWrite, Share: share, Path: p, Data: []byte(text)}, chatFileCaller)
	return err
}

func (f shareFiles) Delete(ctx context.Context, share, p string) error {
	_, _, err := doFiles(ctx, f.id, f.store, shares.Request{Op: shares.OpDelete, Share: share, Path: p}, chatFileCaller)
	return err
}

// chatChange is the chat's last change to a file, for undo_last_change.
type chatChange struct {
	share, path string
	before      string
	existed     bool
	what        string
}

// keepFile answers add_entry, finish_item and undo_last_change.
func (hc *houseChat) keepFile(ctx context.Context, skills []chat.Skill, call chat.ToolCall) string {
	if hc.files == nil {
		return "The house chat can't change files here."
	}
	var in struct {
		Skill, Text, Time, Item string
	}
	_ = json.Unmarshal([]byte(call.Function.Arguments), &in)

	if call.Function.Name == "undo_last_change" {
		hc.mu.Lock()
		last := hc.lastChange
		hc.mu.Unlock()
		if last == nil {
			return "There is no change of the chat's to undo."
		}
		var err error
		if last.existed {
			err = hc.files.Write(ctx, last.share, last.path, last.before)
		} else {
			err = hc.files.Delete(ctx, last.share, last.path)
		}
		if err != nil {
			return "Undoing failed: " + err.Error()
		}
		hc.mu.Lock()
		hc.lastChange = nil
		hc.mu.Unlock()
		return fmt.Sprintf("Undone: %s in %s.", last.what, last.path)
	}

	s, ok := chat.FindSkill(skills, in.Skill)
	if !ok || !s.Keeps() {
		var names []string
		for _, k := range skills {
			if k.Keeps() {
				names = append(names, k.Name)
			}
		}
		return fmt.Sprintf("There is no skill %q that keeps a file. The ones that do: %s.", in.Skill, strings.Join(names, ", "))
	}
	if !s.Writable {
		return fmt.Sprintf("%s is in %s, which is shared read-only, so the chat can't change it. Someone at that machine can share it with --writable.", s.File, s.Share)
	}
	p := path.Clean("/" + s.File)[1:]
	before, existed, err := hc.files.Read(ctx, s.Share, p)
	if err != nil {
		return "Reading " + s.File + " failed: " + err.Error()
	}
	var after, line, what string
	switch call.Function.Name {
	case "add_entry":
		at, err := chat.EntryTime(hc.now(), in.Time)
		if err != nil {
			return err.Error()
		}
		after, line, err = chat.AddEntry(before, s, in.Text, at)
		if err != nil {
			return err.Error()
		}
		what = "added " + line
	case "finish_item":
		after, line, err = chat.FinishItem(before, s, in.Item)
		if err != nil {
			return err.Error()
		}
		what = "finished " + line
		if s.Done == "remove" {
			what = "removed " + line
		}
	}
	if err := hc.files.Write(ctx, s.Share, p, after); err != nil {
		return "Changing " + s.File + " failed: " + err.Error()
	}
	hc.mu.Lock()
	hc.lastChange = &chatChange{share: s.Share, path: p, before: before, existed: existed, what: what}
	hc.mu.Unlock()
	return fmt.Sprintf("Done: %s in %s (%s).", what, s.File, s.Share)
}

// keepingAllowed: tools to change files go only to house models that call
// tools, and only when a keeping skill is in a writable share.
func keepingAllowed(m chatModel, skills []chat.Skill) bool {
	if !canCallTools(m) {
		return false
	}
	for _, s := range skills {
		if s.Keeps() && s.Writable {
			return true
		}
	}
	return false
}
