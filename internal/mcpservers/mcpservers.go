// Package mcpservers keeps the MCP servers a person added with jag mcp add,
// for the house's agents to use (tech-specs/house-agents.md, M4).
//
// A server is reached over HTTP only. Its tool list is kept when it is
// added, so a server can't widen what agents do by changing its list, and
// only the tools it marks read-only are offered. Headers, such as an API
// key, are kept in a file of their own, readable only by this user.
package mcpservers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// File is the state file, in the state directory.
const File = "mcp.json"

// Tool is one of a server's tools, as it was when the server was added.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	ReadOnly    bool            `json:"read_only"`
	Schema      json.RawMessage `json:"input_schema,omitempty"`
}

// Server is an MCP server added with jag mcp add.
type Server struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// HeaderFile holds the headers sent with every request, in the state
	// directory; empty when there are none.
	HeaderFile string `json:"header_file,omitempty"`
	Tools      []Tool `json:"tools"`
	// Allowed are tools that may change things, allowed by a person with
	// jag mcp allow.
	Allowed []string  `json:"allowed,omitempty"`
	AddedAt time.Time `json:"added_at"`
}

// Offered are the tools agents may be offered: the read-only ones, and
// those a person allowed.
func (s Server) Offered() []Tool {
	var out []Tool
	for _, t := range s.Tools {
		if t.ReadOnly || s.IsAllowed(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

// IsAllowed says whether a person allowed the tool with jag mcp allow.
func (s Server) IsAllowed(tool string) bool {
	for _, a := range s.Allowed {
		if a == tool {
			return true
		}
	}
	return false
}

// Change is how a server's tool list differs from the one kept.
type Change struct {
	Added, Removed []string
	// NowChanges are tools no longer marked read-only; NowReadOnly the
	// reverse. Described are tools whose description or inputs changed.
	NowChanges, NowReadOnly, Described []string
}

// Empty says nothing changed.
func (c Change) Empty() bool {
	return len(c.Added)+len(c.Removed)+len(c.NowChanges)+len(c.NowReadOnly)+len(c.Described) == 0
}

// Compare is how fresh, a server's tools now, differs from the kept list.
func (s Server) Compare(fresh []Tool) Change {
	var c Change
	for _, t := range fresh {
		old, ok := s.Tool(t.Name)
		switch {
		case !ok:
			c.Added = append(c.Added, t.Name)
		case old.ReadOnly && !t.ReadOnly:
			c.NowChanges = append(c.NowChanges, t.Name)
		case !old.ReadOnly && t.ReadOnly:
			c.NowReadOnly = append(c.NowReadOnly, t.Name)
		case old.Description != t.Description || !sameJSON(old.Schema, t.Schema):
			c.Described = append(c.Described, t.Name)
		}
	}
	for _, t := range s.Tools {
		found := false
		for _, f := range fresh {
			found = found || f.Name == t.Name
		}
		if !found {
			c.Removed = append(c.Removed, t.Name)
		}
	}
	return c
}

// sameJSON compares two schemas, ignoring layout: mcp.json keeps them
// indented.
func sameJSON(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return bytes.Equal(a, b)
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

// Refreshed is s with fresh as its kept list. Allowed tools the server no
// longer has are dropped, so a later tool of the same name isn't allowed
// without a person asking again.
func (s Server) Refreshed(fresh []Tool) Server {
	s.Tools = fresh
	var allowed []string
	for _, a := range s.Allowed {
		if _, ok := s.Tool(a); ok {
			allowed = append(allowed, a)
		}
	}
	s.Allowed = allowed
	return s
}

// Tool is one of the server's kept tools, by name.
func (s Server) Tool(name string) (Tool, bool) {
	for _, t := range s.Tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

type file struct {
	Servers []Server `json:"servers"`
}

// ErrNotFound is returned for a server that isn't added.
var ErrNotFound = errors.New("no MCP server")

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// toolRE is what a model runtime accepts as a function's name; a server's
// tool is offered as mcp__<server>__<tool>, at most 64 characters.
var toolRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// CheckName says whether name can name a server.
func CheckName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%q can't name a server: use up to 32 lower case letters, digits and -, such as weather", name)
	}
	return nil
}

// CheckURL accepts an http or https address of a server.
func CheckURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%q isn't an MCP server's address: give its http:// or https:// URL, such as http://homeassistant.local:8123/mcp", raw)
	}
	return u, nil
}

// Usable says whether a tool can be offered to a model under its name.
func Usable(server, tool string) bool {
	return toolRE.MatchString(tool) && len("mcp__"+server+"__"+tool) <= 64
}

// Load reads the servers, by name.
func Load(dir string) ([]Server, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("reading %s: %w", File, err)
	}
	sort.Slice(f.Servers, func(i, j int) bool { return f.Servers[i].Name < f.Servers[j].Name })
	return f.Servers, nil
}

func save(dir string, list []Server) error {
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	b, err := json.MarshalIndent(file{Servers: list}, "", "  ")
	if err != nil {
		return err
	}
	// The state folder may not exist yet: jag up makes it, but a person can
	// add this first.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, File+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, File))
}

// Find is one server, by name.
func Find(dir, name string) (Server, bool) {
	list, err := Load(dir)
	if err != nil {
		return Server{}, false
	}
	for _, s := range list {
		if s.Name == name {
			return s, true
		}
	}
	return Server{}, false
}

// Offered is, per server, the names of the tools agents may be offered.
// Every added server has an entry, empty when none of its tools are.
func Offered(dir string) map[string][]string {
	list, _ := Load(dir)
	out := map[string][]string{}
	for _, s := range list {
		out[s.Name] = []string{}
		for _, t := range s.Offered() {
			out[s.Name] = append(out[s.Name], t.Name)
		}
	}
	return out
}

// Put adds s, or replaces the server with its name.
func Put(dir string, s Server) error {
	list, err := Load(dir)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].Name == s.Name {
			list[i] = s
			return save(dir, list)
		}
	}
	return save(dir, append(list, s))
}

// Remove forgets a server and deletes its header file.
func Remove(dir, name string) error {
	list, err := Load(dir)
	if err != nil {
		return err
	}
	for i, s := range list {
		if s.Name == name {
			if err := save(dir, append(list[:i], list[i+1:]...)); err != nil {
				return err
			}
			if s.HeaderFile != "" {
				_ = os.Remove(filepath.Join(dir, s.HeaderFile))
			}
			return nil
		}
	}
	return fmt.Errorf("%w named %q on this machine: jag mcp lists them", ErrNotFound, name)
}

// ParseHeader reads "Name: value".
func ParseHeader(h string) (name, value string, err error) {
	name, value, ok := strings.Cut(h, ":")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	if !ok || name == "" || value == "" || strings.ContainsAny(name, " \t") || strings.ContainsAny(h, "\r\n") {
		return "", "", fmt.Errorf("%q isn't a header: write it as 'Name: value', such as 'Authorization: Bearer <key>'", redact(h))
	}
	return http.CanonicalHeaderKey(name), value, nil
}

// redact keeps a header's name and hides its value, for messages.
func redact(h string) string {
	if name, _, ok := strings.Cut(h, ":"); ok {
		return strings.TrimSpace(name) + ": ..."
	}
	if len(h) > 12 {
		return h[:4] + "..."
	}
	return h
}

// WriteHeaders keeps a server's headers in their own file, readable only by
// this user, and returns its name. No headers: no file.
func WriteHeaders(dir, server string, headers []string) (string, error) {
	if len(headers) == 0 {
		return "", nil
	}
	var b strings.Builder
	for _, h := range headers {
		name, value, err := ParseHeader(h)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%s: %s\n", name, value)
	}
	name := "mcp-" + server + ".headers"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o600); err != nil {
		return "", err
	}
	return name, os.Chmod(filepath.Join(dir, name), 0o600)
}

// Headers reads a server's headers, refusing a file others can read.
func Headers(dir string, s Server) (http.Header, error) {
	h := http.Header{}
	if s.HeaderFile == "" {
		return h, nil
	}
	path := filepath.Join(dir, s.HeaderFile)
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%s's headers: %w: add the server again with jag mcp add", s.Name, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s's header file %s can be read by others: chmod 600 it", s.Name, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, err := ParseHeader(line)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		h.Add(name, value)
	}
	return h, nil
}

// withHeaders adds a server's headers to every request to it.
type withHeaders struct {
	headers http.Header
	next    http.RoundTripper
}

func (t withHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.headers {
		r.Header[k] = v
	}
	return t.next.RoundTrip(r)
}

// Connect opens a session with a server, as client (who jag files log and
// the server see): "jag mcp", or "agent/kitchen".
func Connect(ctx context.Context, dir string, s Server, client, version string) (*mcp.ClientSession, error) {
	h, err := Headers(dir, s)
	if err != nil {
		return nil, err
	}
	return connect(ctx, s.URL, h, client, version)
}

func connect(ctx context.Context, endpoint string, h http.Header, client, version string) (*mcp.ClientSession, error) {
	hc := &http.Client{Transport: withHeaders{h, http.DefaultTransport}}
	c := mcp.NewClient(&mcp.Implementation{Name: client, Version: version}, nil)
	session, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
	if err != nil {
		return nil, fmt.Errorf("reaching %s: %w", endpoint, err)
	}
	return session, nil
}

// ListTools reaches a server not added yet and lists its tools.
func ListTools(ctx context.Context, endpoint string, headers []string, version string) ([]Tool, error) {
	h := http.Header{}
	for _, raw := range headers {
		name, value, err := ParseHeader(raw)
		if err != nil {
			return nil, err
		}
		h.Add(name, value)
	}
	return listTools(ctx, endpoint, h, version)
}

// ListAgain lists an added server's tools as they are now, with its kept
// headers.
func ListAgain(ctx context.Context, dir string, s Server, version string) ([]Tool, error) {
	h, err := Headers(dir, s)
	if err != nil {
		return nil, err
	}
	return listTools(ctx, s.URL, h, version)
}

func listTools(ctx context.Context, endpoint string, h http.Header, version string) ([]Tool, error) {
	session, err := connect(ctx, endpoint, h, "jag mcp", version)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	var out []Tool
	for t, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("listing %s's tools: %w", endpoint, err)
		}
		schema, _ := json.Marshal(t.InputSchema)
		out = append(out, Tool{Name: t.Name, Description: t.Description, ReadOnly: t.Annotations != nil && t.Annotations.ReadOnlyHint, Schema: schema})
	}
	return out, nil
}
