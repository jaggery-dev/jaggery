// Package chat is the house chat on the page (tech-specs/house-chat.md): one
// conversation the whole house shares, fitted to the context the model really
// runs with, and memory the house can see, delete and clear.
//
// The package is pure where it can be: it plans a request's slots, builds
// the messages, keeps the conversation and memory on disk, and decides when
// older turns should be summarised. Calling models and serving the page are
// cmd/jag's.
package chat

import (
	"math"
	"sync"
	"unicode/utf8"
)

// UnknownContext is what a model gets until a runtime reports the context it
// runs with: small enough for any runtime's default.
const UnknownContext = 4096

// Budget is how a request's context is shared out, in tokens.
type Budget struct {
	Context int // the context the model runs with
	Reply   int // kept free for the answer
	Memory  int // most memory may take
	Summary int // most the summary of older turns may take
	Skills  int // most the house's skills may take
	Margin  int // kept spare for estimation error and the chat template
	// Ahead is what an agent puts before the chat's messages: its
	// instructions, skills and tools. 0 for a model.
	Ahead int
}

// Plan shares out a context. maxReply caps the reply where the model's
// provider does (0 for no cap). At 8192: 1536 for the reply, 512 for memory,
// 614 for the summary; at 64k and above the limits apply.
func Plan(context, maxReply int) Budget {
	if context <= 0 {
		context = UnknownContext
	}
	b := Budget{
		Context: context,
		Reply:   clamp(context*3/16, 512, 4000),
		Memory:  clamp(context/16, 256, 2000),
		Summary: clamp(context*3/40, 300, 4000),
		Skills:  clamp(context/16, 256, 2000),
		Margin:  clamp(context/20, 128, 2000),
	}
	if maxReply > 0 && maxReply < b.Reply {
		b.Reply = maxReply
	}
	return b
}

// Prompt is what is left for the prompt once the reply and margin, and what
// an agent puts in front, are kept free.
func (b Budget) Prompt() int { return b.Context - b.Reply - b.Margin - b.Ahead }

func clamp(n, lo, hi int) int {
	return max(lo, min(n, hi))
}

// Ratios are characters per token, per model. Jaggery has no tokenizer, so a
// request's size is estimated from its characters, starting cautious and
// corrected by the prompt token counts runtimes return with every answer.
type Ratios struct {
	mu sync.Mutex
	m  map[string]float64
}

const (
	defaultRatio = 3.0
	minRatio     = 2.0
	maxRatio     = 6.0
)

// NewRatios starts from saved ratios (nil for none).
func NewRatios(saved map[string]float64) *Ratios {
	r := &Ratios{m: map[string]float64{}}
	for k, v := range saved {
		if v >= minRatio && v <= maxRatio {
			r.m[k] = v
		}
	}
	return r
}

// Get is the model's characters per token.
func (r *Ratios) Get(model string) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.m[model]; ok {
		return v
	}
	return defaultRatio
}

// Observe corrects the model's ratio from a request of chars characters
// that the runtime counted as tokens. It moves quickly towards caution and
// slowly away from it. A count far below what any tokenizer gives is ignored:
// a runtime that reused a cached prompt counts only the new part.
func (r *Ratios) Observe(model string, chars, tokens int) {
	if chars <= 0 || tokens <= 0 {
		return
	}
	seen := float64(chars) / float64(tokens)
	if seen > maxRatio {
		return
	}
	seen = math.Max(seen, minRatio)
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.m[model]
	if !ok {
		cur = defaultRatio
	}
	if seen < cur {
		cur = (cur + seen) / 2
	} else {
		cur = cur*0.9 + seen*0.1
	}
	r.m[model] = math.Max(minRatio, math.Min(cur, maxRatio))
}

// Snapshot is the ratios to save.
func (r *Ratios) Snapshot() map[string]float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]float64, len(r.m))
	for k, v := range r.m {
		out[k] = v
	}
	return out
}

// perMessage is the chat template's cost per message (role markers), a
// little over what common templates use.
const perMessage = 8

// Tokens estimates text's tokens for a model at ratio characters per token.
func Tokens(text string, ratio float64) int {
	return CharTokens(utf8.RuneCountInString(text), ratio)
}

// CharTokens is the estimated size of chars characters.
func CharTokens(chars int, ratio float64) int {
	if ratio <= 0 {
		ratio = defaultRatio
	}
	return int(math.Ceil(float64(chars) / ratio))
}
