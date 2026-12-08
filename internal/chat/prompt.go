package chat

import (
	"fmt"
	"strings"
)

// Message is one message of an OpenAI-style chat request.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ToolCalls are what an assistant message asked to run; ToolCallID
	// says which call a "tool" message answers.
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// Tool is a function offered to the model, in OpenAI's shape.
type Tool struct {
	Type     string       `json:"type"` // "function"
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters"`
}

// ToolCall is one call the model asked for.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // "function"
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Instructions open every request. They ask for the length a message asks
// for: small models take "briefly" too far and refuse longer requests.
const Instructions = "You are the house chat, an assistant for the people in this home. Several people share this one conversation, so a message may come from anyone in the house.\n" +
	"Do what each message asks, at the length it asks for: when someone asks for a number of words, a story, a list or detail, write it in full. " +
	"When no length is asked for, answer in a few clear sentences. Use plain words."

// AgentInstructions open a request to an agent, after the agent's own: it
// has its instructions, so the chat only says who is asking.
const AgentInstructions = "Several people in this home share this conversation, so a message may come from anyone in the house."

// ToolInstructions follow when the model may read the house's shared
// folders.
const ToolInstructions = "You can read the folders the house shares, with the tools. Use them when a question is about the house's own files or notes: " +
	"list_shares to see the shares, then list_dir or search to find a file, then read_file to read it. " +
	"Every share can be read; read-only only means you can't change it. Answer from what the files say, and name the file."

// Options are what a request carries besides the conversation and memory.
type Options struct {
	// Tools: the request offers tools, whose definitions take ToolTokens.
	Tools      bool
	ToolTokens int
	// Shares are the shared folders' names, so a model knows what exists
	// without asking first.
	Shares []string
	// Skills is the house's skills as SkillsText wrote them.
	Skills string
	// Agent: the request goes to an agent, which brings its own
	// instructions, skills and tools.
	Agent bool
}

// Request is a built request: its messages, the first turn sent word for
// word, and its estimated size.
type Request struct {
	Messages []Message
	// First is the index of the first turn sent word for word. Turns from
	// Summarised up to First are neither sent nor summarised yet: the
	// summary hasn't caught up.
	First  int
	Tokens int
	Chars  int
}

// MemoryFullError says memory doesn't fit the model's slot for it.
type MemoryFullError struct {
	Need, Have, Context int
}

func (e *MemoryFullError) Error() string {
	return fmt.Sprintf("memory is too long for a model with a %s context (about %d tokens; there is room for %d): delete a fact, or pick a model with a bigger context",
		short(e.Context), e.Need, e.Have)
}

// TooLongError says the newest message alone doesn't fit.
type TooLongError struct {
	Need, Have, Context int
}

func (e *TooLongError) Error() string {
	return fmt.Sprintf("the message is too long for a model with a %s context (about %d tokens; there is room for %d): shorten it, or pick a model with a bigger context",
		short(e.Context), e.Need, e.Have)
}

func short(n int) string {
	if n >= 1024 && n%1024 == 0 {
		return fmt.Sprintf("%dk", n/1024)
	}
	return fmt.Sprintf("%d-token", n)
}

// MemoryText is memory as it goes into a request.
func MemoryText(facts []string) string {
	if len(facts) == 0 {
		return ""
	}
	return "Things the house asked you to remember:\n- " + strings.Join(facts, "\n- ")
}

// MemoryTokens is memory's estimated size in a request.
func MemoryTokens(facts []string, ratio float64) int {
	return Tokens(MemoryText(facts), ratio)
}

// Build makes the request for the conversation's next answer: the
// instructions, memory, the summary of older turns, and as many recent turns
// word for word as fit. The newest turn is the person's message.
func Build(c Conversation, facts []string, b Budget, ratio float64, opt Options) (Request, error) {
	mem := MemoryText(facts)
	if n := Tokens(mem, ratio); n > b.Memory {
		return Request{}, &MemoryFullError{Need: n, Have: b.Memory, Context: b.Context}
	}
	summary := fitSummary(c.Summary, b.Summary, ratio)

	system := Instructions
	if opt.Agent {
		system = AgentInstructions
	}
	if opt.Tools {
		system += "\n" + ToolInstructions
		if len(opt.Shares) > 0 {
			system += " The house's shares: " + strings.Join(opt.Shares, ", ") + ". When a question could be about something in them, search them before saying you don't know."
		}
	}
	if mem != "" {
		system += "\n\n" + mem
	}
	if opt.Skills != "" {
		system += "\n\n" + opt.Skills
	}
	if summary != "" {
		system += "\n\nWhat was said earlier in the conversation, summarised:\n" + summary
	}
	used := Tokens(system, ratio) + perMessage + opt.ToolTokens
	room := b.Prompt()

	first := len(c.Turns)
	for i := len(c.Turns) - 1; i >= c.Summarised; i-- {
		n := turnTokens(c.Turns[i], ratio)
		if used+n > room {
			if i == len(c.Turns)-1 {
				return Request{}, &TooLongError{Need: n, Have: max(room-used, 0), Context: b.Context}
			}
			break
		}
		used += n
		first = i
	}

	msgs := []Message{{Role: "system", Content: system}}
	chars := len([]rune(system))
	for _, t := range c.Turns[first:] {
		for _, m := range turnMessages(t) {
			msgs = append(msgs, m)
			chars += len([]rune(m.Content))
		}
	}
	return Request{Messages: msgs, First: first, Tokens: used, Chars: chars}, nil
}

// turnMessages are a turn as the model sees it again. An answer that used
// tools brings its tool calls and their results back with it: without them
// a small model sees "Milk has been added" in the history and learns to say
// so without calling the tool.
func turnMessages(t Turn) []Message {
	if t.Role != "assistant" || len(t.Tools) == 0 {
		return []Message{{Role: t.Role, Content: t.Content}}
	}
	calls := make([]ToolCall, len(t.Tools))
	out := []Message{{Role: "assistant"}}
	for i, x := range t.Tools {
		calls[i] = x.Call
		out = append(out, Message{Role: "tool", Content: x.Result, ToolCallID: x.Call.ID})
	}
	out[0].ToolCalls = calls
	return append(out, Message{Role: "assistant", Content: t.Content})
}

// turnTokens is a turn's size in a request.
func turnTokens(t Turn, ratio float64) int {
	n := 0
	for _, m := range turnMessages(t) {
		n += Tokens(m.Content, ratio) + perMessage
		for _, c := range m.ToolCalls {
			n += Tokens(c.Function.Name+c.Function.Arguments, ratio) + perMessage
		}
	}
	return n
}

// fitSummary keeps a summary within limit tokens, keeping its end: the
// newest part matters most. A summary over its limit is shortened properly
// by the next compaction.
func fitSummary(s string, limit int, ratio float64) string {
	if Tokens(s, ratio) <= limit {
		return s
	}
	r := []rune(s)
	keep := int(float64(limit)*ratio) - 1
	if keep <= 0 {
		return ""
	}
	return "…" + string(r[len(r)-keep:])
}

// Compaction is a step that folds older turns into the summary.
type Compaction struct {
	// Fold are the turns to fold in, Turns[From:Upto]; empty when only the
	// summary needs shortening.
	From, Upto int
}

// keepRecent is how many of the newest turns are never folded, so the
// model always sees the question it was just asked and its own answer.
const keepRecent = 2

// NextCompaction decides whether the conversation needs a summarising step
// before the next request, and which turns it folds. It folds when the turns
// not yet summarised take more than three quarters of the room for turns,
// down to half, so it doesn't run after every answer. One step folds at most
// what fits in one summarising request; the caller repeats until it says no.
func NextCompaction(c Conversation, memTokens int, b Budget, ratio float64) (Compaction, bool) {
	turnRoom := b.Prompt() - Tokens(Instructions, ratio) - memTokens - b.Summary - 2*perMessage
	pending := 0
	for _, t := range c.Turns[c.Summarised:] {
		pending += turnTokens(t, ratio)
	}
	if pending <= turnRoom*3/4 {
		if Tokens(c.Summary, ratio) > b.Summary {
			return Compaction{From: c.Summarised, Upto: c.Summarised}, true
		}
		return Compaction{}, false
	}
	// What one summarising request can take besides the summary so far.
	foldRoom := b.Prompt() - Tokens(summarySystem(b), ratio) - b.Summary - 4*perMessage
	target := turnRoom / 2
	upto, folded := c.Summarised, 0
	for upto < len(c.Turns)-keepRecent && pending > target {
		n := turnTokens(c.Turns[upto], ratio)
		if folded+n > foldRoom && folded > 0 {
			break
		}
		pending -= n
		folded += n
		upto++
	}
	if upto == c.Summarised {
		return Compaction{}, false
	}
	return Compaction{From: c.Summarised, Upto: upto}, true
}

func summarySystem(b Budget) string {
	return fmt.Sprintf("You keep a running summary of a conversation between the people in a home and an assistant. "+
		"Keep names, facts, numbers, decisions and open questions; leave out greetings and small talk. "+
		"Write plain sentences, no headings, in at most %d words.", max(b.Summary/2, 50))
}

// SummaryRequest is the request that folds turns into the summary so far.
// A turn too long for the request on its own is cut to what fits.
func SummaryRequest(summary string, fold []Turn, b Budget, ratio float64) []Message {
	limit := int(float64(b.Prompt()-b.Summary-Tokens(summarySystem(b), ratio)-4*perMessage) * ratio)
	var in strings.Builder
	in.WriteString("Summary so far:\n")
	if summary == "" {
		in.WriteString("(none yet)\n")
	} else {
		in.WriteString(summary + "\n")
	}
	if len(fold) > 0 {
		in.WriteString("\nNewer messages to fold in:\n")
		for _, t := range fold {
			if t.Role == "user" {
				in.WriteString("Asked: ")
			} else {
				in.WriteString("Answered: ")
			}
			text := []rune(strings.TrimSpace(t.Content))
			if limit > 0 && len(text) > limit {
				text = append(text[:limit], '…')
			}
			in.WriteString(string(text) + "\n")
		}
	}
	in.WriteString("\nWrite the new summary.")
	return []Message{{Role: "system", Content: summarySystem(b)}, {Role: "user", Content: in.String()}}
}
