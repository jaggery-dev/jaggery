package agents

import (
	"reflect"
	"strings"
	"testing"
)

// flatten turns a node into plain Go values for comparing.
func flatten(n *node) any {
	switch n.kind {
	case listNode:
		out := []any{}
		for _, item := range n.list {
			out = append(out, flatten(item))
		}
		return out
	case mapNode:
		out := map[string]any{}
		for k, v := range n.vals {
			out[k] = flatten(v)
		}
		return out
	}
	return n.str
}

func TestFrontMatterReads(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want map[string]any
	}{
		{"plain", "name: kitchen\ndescription: Plans meals.", map[string]any{"name": "kitchen", "description": "Plans meals."}},
		{"comment and blank lines", "# a comment\nname: kitchen  # trailing\n\nmodel: qwen3:8b", map[string]any{"name": "kitchen", "model": "qwen3:8b"}},
		{"colon inside a value", "url: https://mcp.example.com/weather\ndescription: Use when: cooking", map[string]any{"url": "https://mcp.example.com/weather", "description": "Use when: cooking"}},
		{"double quotes", `description: "Says \"hi\"\nthen # not a comment"`, map[string]any{"description": "Says \"hi\"\nthen # not a comment"}},
		{"single quotes", `description: 'it''s fine'`, map[string]any{"description": "it's fine"}},
		{"flow list", "tools: [Read, 'Grep', \"mcp__weather__forecast\"]", map[string]any{"tools": []any{"Read", "Grep", "mcp__weather__forecast"}}},
		{"empty flow list", "tools: []", map[string]any{"tools": []any{}}},
		{"block list", "skills:\n  - meal-plan\n  - grocery", map[string]any{"skills": []any{"meal-plan", "grocery"}}},
		{"block list at the key's indent", "skills:\n- meal-plan\n- grocery", map[string]any{"skills": []any{"meal-plan", "grocery"}}},
		{"nested map", "mcpServers:\n  weather:\n    type: http\n    url: https://mcp.example.com/weather", map[string]any{"mcpServers": map[string]any{"weather": map[string]any{"type": "http", "url": "https://mcp.example.com/weather"}}}},
		{"map in a list item", "mcpServers:\n  - weather\n  - notes:\n      url: http://nas.local:9000/mcp", map[string]any{"mcpServers": []any{"weather", map[string]any{"notes": map[string]any{"url": "http://nas.local:9000/mcp"}}}}},
		{"literal block", "description: |\n  Line one.\n\n  Line two.\nmodel: x", map[string]any{"description": "Line one.\n\nLine two.", "model": "x"}},
		{"folded block", "description: >-\n  Plans meals\n  from recipes.\n\n  New paragraph.", map[string]any{"description": "Plans meals from recipes.\nNew paragraph."}},
		{"plain value over two lines", "description: Plans meals\n  from recipes.", map[string]any{"description": "Plans meals from recipes."}},
		{"empty value", "model:\nname: x", map[string]any{"model": "", "name": "x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, err := parseFrontMatter(strings.Split(c.in, "\n"), 2)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := flatten(n); !reflect.DeepEqual(got, any(c.want)) {
				t.Errorf("got %#v\nwant %#v", got, c.want)
			}
		})
	}
}

func TestFrontMatterRefuses(t *testing.T) {
	cases := []struct {
		name, in string
		line     int
		msg      string
	}{
		{"flow map", "name: x\nhooks: {a: b}", 3, "not supported"},
		{"anchor", "name: &n x", 2, "anchors"},
		{"tag", "name: !str x", 2, "tags"},
		{"duplicate key", "name: x\nname: y", 3, "appears twice"},
		{"not a key", "name: x\njust words", 3, "expected \"key: value\""},
		{"stray indent", "  name: x", 2, "must not be indented"},
		{"unclosed quote", `name: "x`, 2, "not closed"},
		{"unclosed flow list", "tools: [a, b", 2, "must close"},
		{"tab indent", "skills:\n\t- a", 3, "tabs"},
		{"list where key expected", "name: x\n- y", 3, "list item"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseFrontMatter(strings.Split(c.in, "\n"), 2)
			le, ok := err.(*lineError)
			if !ok {
				t.Fatalf("err = %v, want a line error", err)
			}
			if le.line != c.line || !strings.Contains(le.msg, c.msg) {
				t.Errorf("got line %d %q, want line %d containing %q", le.line, le.msg, c.line, c.msg)
			}
		})
	}
}

func TestSplitFrontMatter(t *testing.T) {
	fm, body, first, ok := splitFrontMatter([]byte("\ufeff---\r\nname: x\r\n---\r\nBody.\r\n"))
	if !ok || first != 2 || len(fm) != 1 || fm[0] != "name: x" || strings.TrimSpace(body) != "Body." {
		t.Errorf("got %q %q %d %v", fm, body, first, ok)
	}
	if _, _, _, ok := splitFrontMatter([]byte("# Just Markdown\n")); ok {
		t.Error("a file with no front matter was read as having some")
	}
	if _, _, _, ok := splitFrontMatter([]byte("---\nname: x\n")); ok {
		t.Error("front matter with no closing line was accepted")
	}
}
