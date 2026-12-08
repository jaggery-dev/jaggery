package agents

import (
	"fmt"
	"strings"
)

// The front matter reader reads the part of YAML that agent and skill files
// use: "key: value", nested blocks by indentation, "- item" lists, flow lists
// like "[a, b]", quoted strings, and "|" and ">" blocks. Anything else
// (anchors, tags, flow maps) is refused with its line number rather than
// guessed at. It is not a YAML library, on purpose: see "Standard library
// first" in AGENTS.md.

type nodeKind int

const (
	scalarNode nodeKind = iota
	listNode
	mapNode
)

type node struct {
	kind nodeKind
	str  string
	list []*node
	keys []string // map keys in file order
	vals map[string]*node
	line int // 1-based line in the file
}

// lineError is a problem at one line of the file.
type lineError struct {
	line int
	msg  string
}

func (e *lineError) Error() string { return fmt.Sprintf("line %d: %s", e.line, e.msg) }

// splitFrontMatter returns the front matter's lines, the body after it, and
// the line number the front matter starts on. ok is false when the file has
// no front matter.
func splitFrontMatter(data []byte) (fm []string, body string, first int, ok bool) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], " \t") != "---" {
		return nil, "", 0, false
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], " \t") == "---" {
			return lines[1:i], strings.Join(lines[i+1:], "\n"), 2, true
		}
	}
	return nil, "", 0, false
}

type fmParser struct {
	lines []string
	first int // file line number of lines[0]
	pos   int
}

// parseFrontMatter reads front matter lines into a map node.
func parseFrontMatter(lines []string, first int) (*node, error) {
	p := &fmParser{lines: append([]string(nil), lines...), first: first}
	for i, l := range p.lines {
		lead := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		if strings.Contains(lead, "\t") && strings.TrimSpace(l) != "" {
			return nil, p.errAt(i, "indent with spaces, not tabs")
		}
	}
	i, ind, ok := p.peek()
	if !ok {
		return &node{kind: mapNode, vals: map[string]*node{}}, nil
	}
	if ind != 0 {
		return nil, p.errAt(i, "the first key must not be indented")
	}
	n, err := p.parseMap(0)
	if err != nil {
		return nil, err
	}
	if i, _, ok := p.peek(); ok {
		return nil, p.errAt(i, "indented further than the key above it can take")
	}
	return n, nil
}

func (p *fmParser) errAt(i int, msg string) error {
	return &lineError{line: p.first + i, msg: msg}
}

// peek finds the next line with content, skipping blanks and comments.
func (p *fmParser) peek() (i, indent int, ok bool) {
	for i = p.pos; i < len(p.lines); i++ {
		t := strings.TrimLeft(p.lines[i], " ")
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		p.pos = i
		return i, len(p.lines[i]) - len(t), true
	}
	p.pos = len(p.lines)
	return 0, 0, false
}

func (p *fmParser) text(i int) string {
	return stripComment(strings.TrimSpace(p.lines[i]))
}

func (p *fmParser) parseMap(ind int) (*node, error) {
	m := &node{kind: mapNode, vals: map[string]*node{}}
	for {
		i, li, ok := p.peek()
		if !ok || li < ind {
			return m, nil
		}
		if li > ind {
			return nil, p.errAt(i, "indented further than the key above it can take")
		}
		t := p.text(i)
		if t == "-" || strings.HasPrefix(t, "- ") {
			return nil, p.errAt(i, "a list item where a key was expected")
		}
		key, val, isKey := splitKey(t)
		if !isKey {
			return nil, p.errAt(i, fmt.Sprintf("expected \"key: value\", found %q", t))
		}
		if _, dup := m.vals[key]; dup {
			return nil, p.errAt(i, fmt.Sprintf("%q appears twice", key))
		}
		if m.line == 0 {
			m.line = p.first + i
		}
		p.pos = i + 1
		v, err := p.parseValue(i, ind, val)
		if err != nil {
			return nil, err
		}
		m.keys = append(m.keys, key)
		m.vals[key] = v
	}
}

// parseValue reads what follows "key:" on line i, whose key is at indent ind.
func (p *fmParser) parseValue(i, ind int, val string) (*node, error) {
	line := p.first + i
	switch {
	case val == "":
		j, lj, ok := p.peek()
		if !ok {
			return &node{kind: scalarNode, line: line}, nil
		}
		t := p.text(j)
		isItem := t == "-" || strings.HasPrefix(t, "- ")
		if lj > ind || (lj == ind && isItem) {
			if isItem {
				return p.parseList(lj)
			}
			return p.parseMap(lj)
		}
		return &node{kind: scalarNode, line: line}, nil
	case isBlockIndicator(val):
		return p.parseBlockScalar(i, ind, val[0] == '|')
	}
	n, err := parseScalar(val, line)
	if err != nil {
		return nil, err
	}
	if n.kind == scalarNode && !strings.HasPrefix(val, "\"") && !strings.HasPrefix(val, "'") {
		// A plain value may go on over more indented lines; they fold into one.
		for {
			j, lj, ok := p.peek()
			if !ok || lj <= ind {
				break
			}
			n.str += " " + p.text(j)
			p.pos = j + 1
		}
	}
	return n, nil
}

func (p *fmParser) parseList(ind int) (*node, error) {
	l := &node{kind: listNode}
	for {
		i, li, ok := p.peek()
		if !ok || li < ind {
			return l, nil
		}
		t := p.text(i)
		if li > ind {
			return nil, p.errAt(i, "indented further than the list item above it can take")
		}
		if t != "-" && !strings.HasPrefix(t, "- ") {
			return l, nil
		}
		if l.line == 0 {
			l.line = p.first + i
		}
		rest := strings.TrimLeft(strings.TrimPrefix(t, "-"), " ")
		if rest == "" {
			p.pos = i + 1
			j, lj, ok := p.peek()
			if !ok || lj <= ind {
				l.list = append(l.list, &node{kind: scalarNode, line: p.first + i})
				continue
			}
			jt := p.text(j)
			var item *node
			var err error
			if jt == "-" || strings.HasPrefix(jt, "- ") {
				item, err = p.parseList(lj)
			} else {
				item, err = p.parseMap(lj)
			}
			if err != nil {
				return nil, err
			}
			l.list = append(l.list, item)
			continue
		}
		if _, _, isKey := splitKey(rest); isKey {
			// "- name: x" starts a map; continue it as if the "- " were spaces.
			col := strings.Index(p.lines[i], rest)
			p.lines[i] = strings.Repeat(" ", col) + p.lines[i][col:]
			item, err := p.parseMap(col)
			if err != nil {
				return nil, err
			}
			l.list = append(l.list, item)
			continue
		}
		item, err := parseScalar(rest, p.first+i)
		if err != nil {
			return nil, err
		}
		if item.kind != scalarNode {
			return nil, p.errAt(i, "a list inside a list item; write the items one per line")
		}
		l.list = append(l.list, item)
		p.pos = i + 1
	}
}

func isBlockIndicator(v string) bool {
	switch v {
	case "|", "|-", "|+", ">", ">-", ">+":
		return true
	}
	return false
}

// parseBlockScalar reads the lines of a "|" or ">" block under line i.
func (p *fmParser) parseBlockScalar(i, ind int, literal bool) (*node, error) {
	var raw []string
	j := i + 1
	for ; j < len(p.lines); j++ {
		l := p.lines[j]
		t := strings.TrimLeft(l, " ")
		if t != "" && len(l)-len(t) <= ind {
			break
		}
		raw = append(raw, l)
	}
	p.pos = j
	cut := -1
	for _, l := range raw {
		t := strings.TrimLeft(l, " ")
		if t == "" {
			continue
		}
		if c := len(l) - len(t); cut < 0 || c < cut {
			cut = c
		}
	}
	var out []string
	for _, l := range raw {
		if len(l) >= cut && cut >= 0 {
			out = append(out, strings.TrimRight(l[cut:], " "))
		} else {
			out = append(out, "")
		}
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if literal {
		return &node{kind: scalarNode, str: strings.Join(out, "\n"), line: p.first + i}, nil
	}
	var b strings.Builder
	for k, l := range out {
		// Lines fold into one with spaces; a blank line is a line break.
		switch {
		case k == 0:
		case l == "":
			b.WriteString("\n")
			continue
		case out[k-1] != "":
			b.WriteString(" ")
		}
		b.WriteString(l)
	}
	return &node{kind: scalarNode, str: b.String(), line: p.first + i}, nil
}

// splitKey splits "key: value" or "key:". A colon must be followed by a space
// or end the line, so "https://example.com" is not a key.
func splitKey(t string) (key, val string, ok bool) {
	if t == "" || strings.ContainsAny(t[:1], "\"'[{") {
		return "", "", false
	}
	for i := 0; i < len(t); i++ {
		if t[i] != ':' {
			continue
		}
		if i+1 == len(t) || t[i+1] == ' ' {
			key = strings.TrimSpace(t[:i])
			if key == "" || strings.ContainsAny(key, " \t") {
				return "", "", false
			}
			return key, strings.TrimSpace(t[i+1:]), true
		}
	}
	return "", "", false
}

// stripComment removes a " #" comment that is outside quotes.
func stripComment(t string) string {
	var quote byte
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			if i == 0 || t[i-1] == ' ' || t[i-1] == '[' || t[i-1] == ',' {
				quote = c
			}
		case c == '#' && (i == 0 || t[i-1] == ' '):
			return strings.TrimRight(t[:i], " ")
		}
	}
	return t
}

func parseScalar(v string, line int) (*node, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return &node{kind: scalarNode, line: line}, nil
	}
	switch v[0] {
	case '[':
		if !strings.HasSuffix(v, "]") {
			return nil, &lineError{line, "a list in [ ] must close on the same line"}
		}
		l := &node{kind: listNode, line: line}
		inner := strings.TrimSpace(v[1 : len(v)-1])
		if inner == "" {
			return l, nil
		}
		parts, err := splitFlow(inner, line)
		if err != nil {
			return nil, err
		}
		for _, part := range parts {
			item, err := parseScalar(part, line)
			if err != nil {
				return nil, err
			}
			if item.kind != scalarNode {
				return nil, &lineError{line, "a list inside a list is not supported"}
			}
			l.list = append(l.list, item)
		}
		return l, nil
	case '"', '\'':
		s, rest, err := unquote(v, line)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(rest) != "" {
			return nil, &lineError{line, fmt.Sprintf("text after the closing quote: %q", rest)}
		}
		return &node{kind: scalarNode, str: s, line: line}, nil
	case '{':
		return nil, &lineError{line, "maps in { } are not supported; write one \"key: value\" per line"}
	case '&', '*':
		return nil, &lineError{line, "anchors and aliases (& and *) are not supported"}
	case '!':
		return nil, &lineError{line, "tags (!) are not supported"}
	case '@', '`', '%':
		return nil, &lineError{line, fmt.Sprintf("a value can't start with %q unless it is quoted", v[:1])}
	}
	return &node{kind: scalarNode, str: v, line: line}, nil
}

// splitFlow splits the inside of "[a, 'b, c']" on commas outside quotes.
func splitFlow(s string, line int) ([]string, error) {
	var parts []string
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '[' || c == '{':
			return nil, &lineError{line, "a list inside a list is not supported"}
		case c == ',':
			parts = append(parts, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	if quote != 0 {
		return nil, &lineError{line, "a quote is not closed"}
	}
	parts = append(parts, strings.TrimSpace(s[start:]))
	return parts, nil
}

// unquote reads a quoted string at the start of v and returns what follows.
func unquote(v string, line int) (string, string, error) {
	q := v[0]
	var b strings.Builder
	for i := 1; i < len(v); i++ {
		c := v[i]
		if q == '\'' && c == '\'' {
			if i+1 < len(v) && v[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			return b.String(), v[i+1:], nil
		}
		if q == '"' && c == '"' {
			return b.String(), v[i+1:], nil
		}
		if q == '"' && c == '\\' && i+1 < len(v) {
			i++
			switch v[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case '"', '\\', '/':
				b.WriteByte(v[i])
			default:
				b.WriteByte('\\')
				b.WriteByte(v[i])
			}
			continue
		}
		b.WriteByte(c)
	}
	return "", "", &lineError{line, "a quote is not closed"}
}

// names returns a node as a list of strings: a list of plain items, or one
// value with items separated by commas, as Claude Code writes "tools".
func (n *node) names() ([]string, error) {
	if n == nil {
		return nil, nil
	}
	var out []string
	switch n.kind {
	case scalarNode:
		for _, s := range strings.Split(n.str, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	case listNode:
		for _, item := range n.list {
			if item.kind != scalarNode {
				return nil, &lineError{item.line, "expected a name, found a nested block"}
			}
			if s := strings.TrimSpace(item.str); s != "" {
				out = append(out, s)
			}
		}
	default:
		return nil, &lineError{n.line, "expected a list of names"}
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// scalar returns a node's text, refusing a list or map.
func (n *node) scalar() (string, error) {
	if n == nil {
		return "", nil
	}
	if n.kind != scalarNode {
		return "", &lineError{n.line, "expected one value, found a list or block"}
	}
	return n.str, nil
}
