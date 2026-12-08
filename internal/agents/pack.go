package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// maxFileSize caps an agent or skill file. Instructions longer than this
// wouldn't fit any model's context anyway.
const maxFileSize = 1 << 20

// Pack is what jag agent add reads from one path: its agents, the skills in
// its skills/ folder, and servers a plugin's .mcp.json writes out.
type Pack struct {
	// Name is a plugin's name from .claude-plugin/plugin.json, else empty.
	Name   string
	Root   string
	Agents []Agent
	Skills map[string]Skill
	// Servers come from a plugin's .mcp.json; like servers written out in an
	// agent file, they are not used until a person adds them.
	Servers []InlineServer
}

// Load reads an agent file, a folder with agents/ and skills/ (a Claude Code
// plugin, say), or a folder holding a .claude folder.
func Load(path string) (Pack, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Pack{}, fmt.Errorf("can't read %s: %w", path, err)
	}
	var p Pack
	var files []string
	if !info.IsDir() {
		p.Root = filepath.Dir(path)
		if filepath.Base(p.Root) == "agents" {
			p.Root = filepath.Dir(p.Root)
		}
		files = []string{path}
	} else {
		if p.Root, err = findRoot(path); err != nil {
			return Pack{}, err
		}
		if files, err = filepath.Glob(filepath.Join(p.Root, "agents", "*.md")); err != nil {
			return Pack{}, err
		}
		sort.Strings(files)
		if len(files) == 0 {
			return Pack{}, fmt.Errorf("no agents in %s: put each agent in agents/<name>.md", p.Root)
		}
	}

	if p.Name, err = pluginName(p.Root); err != nil {
		return Pack{}, err
	}
	if p.Skills, err = loadSkills(filepath.Join(p.Root, "skills")); err != nil {
		return Pack{}, err
	}
	if p.Servers, err = loadMCPJSON(filepath.Join(p.Root, ".mcp.json")); err != nil {
		return Pack{}, err
	}

	seen := map[string]string{}
	for _, f := range files {
		data, err := readSmall(f)
		if err != nil {
			return Pack{}, err
		}
		a, err := ParseAgent(f, data)
		if err != nil {
			return Pack{}, err
		}
		if other, dup := seen[a.Name]; dup {
			return Pack{}, fmt.Errorf("two agents are named %q: %s and %s. Rename one", a.Name, other, f)
		}
		seen[a.Name] = f
		for _, s := range a.Skills {
			if _, ok := p.Skills[s]; !ok {
				return Pack{}, &FileError{Path: f, Msg: fmt.Sprintf("asks for the skill %q, which isn't in %s", s, filepath.Join(p.Root, "skills", s, "SKILL.md"))}
			}
		}
		p.Agents = append(p.Agents, a)
	}
	return p, nil
}

// findRoot finds the folder holding agents/ under dir: dir itself (a plugin,
// or a .claude folder given directly) or dir/.claude.
func findRoot(dir string) (string, error) {
	if isDir(filepath.Join(dir, "agents")) {
		return dir, nil
	}
	if c := filepath.Join(dir, ".claude"); isDir(filepath.Join(c, "agents")) {
		return c, nil
	}
	return "", fmt.Errorf("no agents in %s: expected agents/<name>.md there or in %s", dir, filepath.Join(dir, ".claude"))
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func readSmall(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxFileSize {
		return nil, &FileError{Path: path, Msg: fmt.Sprintf("is %d bytes; the most Jaggery reads is %d", info.Size(), maxFileSize)}
	}
	return os.ReadFile(path)
}

// pluginName reads .claude-plugin/plugin.json, only for its name.
func pluginName(root string) (string, error) {
	path := filepath.Join(root, ".claude-plugin", "plugin.json")
	data, err := readSmall(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var m struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return "", &FileError{Path: path, Msg: "isn't valid JSON: " + err.Error()}
	}
	return m.Name, nil
}

// loadSkills reads every skills/<name>/SKILL.md.
func loadSkills(dir string) (map[string]Skill, error) {
	skills := map[string]Skill{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return skills, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name(), "SKILL.md")
		data, err := readSmall(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		s, err := ParseSkill(path, data)
		if err != nil {
			return nil, err
		}
		if other, dup := skills[s.Name]; dup {
			return nil, fmt.Errorf("two skills are named %q: in %s and %s. Rename one", s.Name, other.Dir, s.Dir)
		}
		skills[s.Name] = s
	}
	return skills, nil
}

// loadMCPJSON reads a plugin's .mcp.json: {"mcpServers": {name: {...}}}.
func loadMCPJSON(path string) ([]InlineServer, error) {
	data, err := readSmall(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m struct {
		Servers map[string]struct {
			URL     string `json:"url"`
			Command string `json:"command"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, &FileError{Path: path, Msg: "isn't valid JSON: " + err.Error()}
	}
	var out []InlineServer
	for name, s := range m.Servers {
		out = append(out, InlineServer{Name: name, URL: strings.TrimSpace(s.URL), Command: s.Command})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
