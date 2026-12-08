package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// StateFile is the conversation's file in the state directory. It isn't in
// the chat folder: that folder may be shared, and the conversation is only
// the chat's working state.
const StateFile = "chat-conversation.json"

// Turn is one message in the conversation.
type Turn struct {
	Role    string    `json:"role"` // "user" or "assistant"
	Content string    `json:"content"`
	At      time.Time `json:"at"`
	// Model answered it (assistant turns).
	Model string `json:"model,omitempty"`
	// Stopped: someone pressed Stop, or the answer broke off.
	Stopped bool `json:"stopped,omitempty"`
	// Looked are what the model read in the shared folders for this answer,
	// such as "read_file recipes/pasta.md".
	Looked []string `json:"looked,omitempty"`
	// Tools are the tool calls the answer made and what came back, kept
	// short, so later requests show how it was done.
	Tools []ToolUse `json:"tools,omitempty"`
}

// ToolUse is one tool call and its result as kept in the conversation.
type ToolUse struct {
	Call   ToolCall `json:"call"`
	Result string   `json:"result"`
}

// MaxKeptResult is the most of a tool's result the conversation keeps; a
// file read once isn't carried in every later request.
const MaxKeptResult = 300

// KeptResult is what the conversation keeps of a tool's result.
func KeptResult(result string) string {
	r := []rune(result)
	if len(r) <= MaxKeptResult {
		return result
	}
	return string(r[:MaxKeptResult]) + "… (the rest isn't kept)"
}

// Conversation is the house's one conversation.
type Conversation struct {
	// Model is the house's choice for the next answer; empty for the default.
	Model string `json:"model,omitempty"`
	Turns []Turn `json:"turns"`
	// Summary stands for Turns[:Summarised] in requests; the page still
	// shows every turn.
	Summary    string `json:"summary,omitempty"`
	Summarised int    `json:"summarised,omitempty"`
	// Ratios are characters per token per model, learnt from runtimes.
	Ratios map[string]float64 `json:"ratios,omitempty"`
}

// LoadConversation reads the conversation; no file is an empty one.
func LoadConversation(stateDir string) (Conversation, error) {
	raw, err := os.ReadFile(filepath.Join(stateDir, StateFile))
	if errors.Is(err, os.ErrNotExist) {
		return Conversation{}, nil
	}
	if err != nil {
		return Conversation{}, err
	}
	var c Conversation
	if err := json.Unmarshal(raw, &c); err != nil {
		return Conversation{}, fmt.Errorf("%s: %w", StateFile, err)
	}
	if c.Summarised < 0 || c.Summarised > len(c.Turns) {
		c.Summarised, c.Summary = 0, ""
	}
	return c, nil
}

// SaveConversation writes the conversation, swapped in by rename so a reader
// never sees half a file.
func SaveConversation(stateDir string, c Conversation) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(stateDir, StateFile), raw)
}

// ClearConversation deletes what was said, and the summary of it. The model
// choice and the learnt token ratios stay: they are settings, not content.
func ClearConversation(stateDir string, c Conversation) error {
	path := filepath.Join(stateDir, StateFile)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if c.Model == "" && len(c.Ratios) == 0 {
		return nil
	}
	return SaveConversation(stateDir, Conversation{Model: c.Model, Ratios: c.Ratios})
}

func writeAtomic(path string, raw []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
