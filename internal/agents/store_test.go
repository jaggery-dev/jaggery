package agents

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var added = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

func TestAddListRemove(t *testing.T) {
	state, folder := t.TempDir(), t.TempDir()
	write(t, folder, map[string]string{
		"agents/kitchen.md":         "---\nname: kitchen\ndescription: Plans meals.\nmodel: qwen3:8b\nskills: meal-plan\nmcpServers: weather\ntools: Read, mcp__weather__forecast\n---\nHelp.\n",
		"agents/homework.md":        helperFile,
		"skills/meal-plan/SKILL.md": mealPlan,
	})
	p, recs, err := Add(state, folder, added)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Agents) != 2 || len(recs) != 2 {
		t.Fatalf("pack %d agents, %d records", len(p.Agents), len(recs))
	}
	list, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	want := []Record{
		{Name: "homework", Path: folder, File: filepath.Join(folder, "agents", "homework.md"), AddedAt: added},
		{Name: "kitchen", Path: folder, File: filepath.Join(folder, "agents", "kitchen.md"), Servers: []string{"weather"}, Tools: []string{"read_file", "mcp__weather__forecast"}, AddedAt: added},
	}
	if !reflect.DeepEqual(list, want) {
		t.Errorf("records\n%#v\nwant\n%#v", list, want)
	}
	if info, err := os.Stat(filepath.Join(state, File)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("agents.json: %v, %v", info, err)
	}

	infos := Infos(state, map[string][]string{"weather": {"forecast", "alerts"}})
	want0 := Info{Name: "kitchen", Description: "Plans meals.", Model: "qwen3:8b", Skills: []string{"meal-plan"},
		Tools: []string{"read_file"}, Servers: []ServerInfo{{Name: "weather", Tools: []string{"forecast"}}}}
	if len(infos) == 2 && infos[1].PromptChars > 0 {
		want0.PromptChars = infos[1].PromptChars // TestInfoPromptChars checks it
	}
	if len(infos) != 2 || !reflect.DeepEqual(infos[1], want0) {
		t.Errorf("infos %#v", infos)
	}

	if err := Remove(state, "homework"); err != nil {
		t.Fatal(err)
	}
	if _, ok := Find(state, "homework"); ok {
		t.Error("homework still found after remove")
	}
	if _, ok := Find(state, "kitchen"); !ok {
		t.Error("kitchen gone after removing homework")
	}
	if _, err := os.Stat(filepath.Join(folder, "agents", "homework.md")); err != nil {
		t.Errorf("remove touched the file: %v", err)
	}
	if err := Remove(state, "homework"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second remove: %v", err)
	}
}

func TestAddRefusesSameNameFromElsewhere(t *testing.T) {
	state, a, b := t.TempDir(), t.TempDir(), t.TempDir()
	write(t, a, map[string]string{"agents/homework.md": helperFile})
	write(t, b, map[string]string{"agents/homework.md": helperFile})
	if _, _, err := Add(state, a, added); err != nil {
		t.Fatal(err)
	}
	_, _, err := Add(state, b, added)
	if err == nil || !strings.Contains(err.Error(), "jag agent remove homework") {
		t.Errorf("err = %v", err)
	}
	if _, _, err := Add(state, a, added.Add(time.Hour)); err != nil {
		t.Errorf("adding the same folder again: %v", err)
	}
	if r, _ := Find(state, "homework"); !r.AddedAt.Equal(added.Add(time.Hour)) {
		t.Errorf("re-add didn't update the record: %v", r.AddedAt)
	}
}

func TestOpenAsksForMore(t *testing.T) {
	front := func(extra string) string {
		return "---\nname: kitchen\ndescription: Plans meals.\n" + extra + "---\nHelp.\n"
	}
	cases := []struct {
		name, before, after string
		more                []string
	}{
		{"unchanged", "mcpServers: weather\ntools: Read\n", "mcpServers: weather\ntools: Read\n", nil},
		{"narrowed", "mcpServers: weather, notes\ntools: Read, Grep\n", "mcpServers: weather\ntools: Read\n", nil},
		{"new server", "mcpServers: weather\n", "mcpServers: weather, notes\n", []string{"server notes"}},
		{"new tool", "tools: Read\n", "tools: Read, Grep\n", []string{"tool search"}},
		{"tools list dropped", "tools: Read\n", "", []string{"every tool (the file no longer lists its tools)"}},
		{"no tools list before", "", "tools: Read\n", nil},
		{"new share", "shares: recipes\n", "shares: recipes, notes\n", []string{"share notes"}},
		{"shares named after", "", "shares: recipes\n", []string{"share recipes"}},
		{"shares narrowed", "shares: recipes, notes\n", "shares: recipes\n", nil},
		{"narrowed to a file", "shares: family\n", "shares: family/Todo.md\n", nil},
		{"a file to its folder", "shares: family/Recipes/cake.md\n", "shares: family/Recipes\n", []string{"share family/Recipes"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			state, folder := t.TempDir(), t.TempDir()
			write(t, folder, map[string]string{"agents/kitchen.md": front(c.before)})
			if _, _, err := Add(state, folder, added); err != nil {
				t.Fatal(err)
			}
			write(t, folder, map[string]string{"agents/kitchen.md": front(c.after)})
			r, _ := Find(state, "kitchen")
			cur, err := Open(r)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(cur.AsksForMore, c.more) {
				t.Errorf("asks for more %#v, want %#v", cur.AsksForMore, c.more)
			}
		})
	}
}

func TestOpenReadsEdits(t *testing.T) {
	state, folder := t.TempDir(), t.TempDir()
	write(t, folder, map[string]string{"agents/kitchen.md": kitchenFile, "skills/meal-plan/SKILL.md": mealPlan})
	if _, _, err := Add(state, folder, added); err != nil {
		t.Fatal(err)
	}
	write(t, folder, map[string]string{"agents/kitchen.md": strings.Replace(kitchenFile, "Help.", "Answer in French.", 1)})
	r, _ := Find(state, "kitchen")
	cur, err := Open(r)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Agent.Instructions != "Answer in French." || len(cur.Skills) != 1 || cur.Skills[0].Name != "meal-plan" {
		t.Errorf("got %+v", cur)
	}

	write(t, folder, map[string]string{"agents/kitchen.md": strings.Replace(kitchenFile, "name: kitchen", "name: cooking", 1)})
	if _, err := Open(r); err == nil || !strings.Contains(err.Error(), "no longer names the agent") {
		t.Errorf("renamed agent: %v", err)
	}
	if infos := Infos(state, nil); len(infos) != 0 {
		t.Errorf("an agent that can't be opened was offered: %v", infos)
	}
	os.Remove(filepath.Join(folder, "agents", "kitchen.md"))
	if _, err := Open(r); err == nil {
		t.Error("a missing file opened")
	}
}

func TestInstructions(t *testing.T) {
	skill := func(name string, size int) Skill {
		return Skill{Name: name, Description: "Use for " + name + ".", Body: strings.Repeat("x", size)}
	}
	cases := []struct {
		name         string
		instructions string
		skills       []Skill
		want         []string // in order
		left         []string
	}{
		{"instructions only", "Help.", nil, []string{"Help."}, nil},
		{"skills after instructions", "Help.", []Skill{skill("a", 10), skill("b", 10)}, []string{"Help.", "# Skills", "## a", "Use for a.", "## b"}, nil},
		{"skills with no instructions", "", []Skill{skill("a", 10)}, []string{"# Skills", "## a"}, nil},
		{"a skill too big is left out, later ones still fit", "Help.", []Skill{skill("a", 10), skill("big", SkillChars), skill("c", 10)}, []string{"## a", "## c"}, []string{"big"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := Current{Agent: Agent{Instructions: c.instructions}, Skills: c.skills}
			p := cur.Instructions(false)
			text, left := p.Text, p.Left
			at := 0
			for _, w := range c.want {
				i := strings.Index(text[at:], w)
				if i < 0 {
					t.Fatalf("%q not found after position %d in:\n%s", w, at, text)
				}
				at += i + len(w)
			}
			if !reflect.DeepEqual(left, c.left) {
				t.Errorf("left %v, want %v", left, c.left)
			}
			if strings.Contains(text, "## big") {
				t.Error("the skill that didn't fit went in")
			}
		})
	}
}

func TestInstructionsListsSkillsToFetch(t *testing.T) {
	big := Skill{Name: "big", Description: "Use for long plans.", Body: strings.Repeat("x", SkillChars)}
	small := Skill{Name: "small", Description: "Use for short ones.", Body: "Be short."}
	cur := Current{Agent: Agent{Instructions: "Help."}, Skills: []Skill{big, small}}
	p := cur.Instructions(true)
	if !reflect.DeepEqual(p.Fetched, []string{"big"}) || p.Left != nil {
		t.Fatalf("fetched %v, left %v", p.Fetched, p.Left)
	}
	for _, want := range []string{"## small", "Be short.", "use_skill", "- big: Use for long plans."} {
		if !strings.Contains(p.Text, want) {
			t.Errorf("%q missing from:\n%s", want, p.Text)
		}
	}
	if strings.Contains(p.Text, "xxxx") {
		t.Error("the long skill's body went in")
	}
	if s, ok := cur.FindSkill(" BIG "); !ok || s.Name != "big" {
		t.Errorf("FindSkill: %v %v", s.Name, ok)
	}
	if _, ok := cur.FindSkill("none"); ok {
		t.Error("found a skill that isn't there")
	}
}

func TestToolsNeverWidenWhatWasRecorded(t *testing.T) {
	cases := []struct {
		name       string
		recorded   []string // nil: every house tool
		file       []string // nil: no tools field
		disallowed []string
		want       []string
	}{
		{"all", nil, nil, nil, HouseTools},
		{"file narrows", nil, []string{"read_file", "search"}, nil, []string{"read_file", "search"}},
		{"disallowed removes", nil, nil, []string{"search", "use_skill"}, []string{"list_shares", "list_dir", "read_file"}},
		{"recorded caps the file", []string{"read_file"}, []string{"read_file", "search"}, nil, []string{"read_file"}},
		{"recorded caps a file with no tools field", []string{"read_file"}, nil, nil, []string{"read_file"}},
		{"recorded none", []string{}, nil, nil, nil},
		{"file none", nil, []string{}, nil, nil},
		{"servers' tools aren't offered yet", nil, []string{"mcp__weather__forecast", "read_file"}, nil, []string{"read_file"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := Current{Record: Record{Tools: c.recorded}, Agent: Agent{Tools: c.file, Disallowed: c.disallowed}}
			if got := cur.Tools(); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestServerTools(t *testing.T) {
	offered := map[string][]string{"weather": {"forecast", "alerts"}, "notes": {"find"}}
	cases := []struct {
		name             string
		recServers, now  []string
		recTools, tools  []string
		disallowed, want []string
	}{
		{"all of a recorded server", []string{"weather"}, []string{"weather"}, nil, nil, nil, []string{"mcp__weather__forecast", "mcp__weather__alerts"}},
		{"a server named only now isn't used", []string{"weather"}, []string{"weather", "notes"}, nil, nil, nil, []string{"mcp__weather__forecast", "mcp__weather__alerts"}},
		{"a server dropped from the file isn't used", []string{"weather", "notes"}, []string{"notes"}, nil, nil, nil, []string{"mcp__notes__find"}},
		{"tools narrow", []string{"weather"}, []string{"weather"}, nil, []string{"mcp__weather__forecast"}, nil, []string{"mcp__weather__forecast"}},
		{"a server's name stands for its tools", []string{"weather"}, []string{"weather"}, []string{"mcp__weather"}, []string{"mcp__weather"}, nil, []string{"mcp__weather__forecast", "mcp__weather__alerts"}},
		{"recorded tools cap the file", []string{"weather"}, []string{"weather"}, []string{"mcp__weather__alerts"}, []string{"mcp__weather"}, nil, []string{"mcp__weather__alerts"}},
		{"house tools only means no server tools", []string{"weather"}, []string{"weather"}, nil, []string{"read_file"}, nil, nil},
		{"disallowed", []string{"weather"}, []string{"weather"}, nil, nil, []string{"mcp__weather__alerts"}, []string{"mcp__weather__forecast"}},
		{"a server not added on this machine", []string{"garden"}, []string{"garden"}, nil, nil, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := Current{Record: Record{Servers: c.recServers, Tools: c.recTools}, Agent: Agent{Servers: c.now, Tools: c.tools, Disallowed: c.disallowed}}
			if got := cur.ServerTools(offered); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestInfoServers(t *testing.T) {
	rec := Record{Name: "kitchen", Servers: []string{"weather", "home"}, Tools: nil}
	a := Agent{Name: "kitchen", Servers: []string{"weather", "home", "calendar"}, Tools: []string{"mcp__weather"}}
	cur := Current{Record: rec, Agent: a, AsksForMore: moreThan(rec, a)}
	cases := []struct {
		name    string
		offered map[string][]string
		want    []ServerInfo
	}{
		{"none added", nil, []ServerInfo{{Name: "weather", Missing: true}, {Name: "home", Missing: true}}},
		{"weather added", map[string][]string{"weather": {"forecast", "alerts"}},
			[]ServerInfo{{Name: "weather", Tools: []string{"forecast", "alerts"}}, {Name: "home", Missing: true}}},
		{"home added, its tools not named", map[string][]string{"home": {"lights"}},
			[]ServerInfo{{Name: "weather", Missing: true}, {Name: "home"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i := cur.Info(c.offered)
			if !reflect.DeepEqual(i.Servers, c.want) {
				t.Errorf("servers %#v, want %#v", i.Servers, c.want)
			}
			if !reflect.DeepEqual(i.AsksForMore, []string{"server calendar"}) {
				t.Errorf("asks for more %v", i.AsksForMore)
			}
		})
	}
}

func TestShares(t *testing.T) {
	cases := []struct {
		name           string
		file, recorded []string
		want           []string
		all            bool
	}{
		{"named none", nil, nil, nil, true},
		{"named and recorded", []string{"recipes"}, []string{"recipes", "notes"}, []string{"recipes"}, false},
		{"named after it was added", []string{"recipes", "notes"}, []string{"recipes"}, []string{"recipes"}, false},
		{"named, none recorded", []string{"recipes"}, nil, []string{}, false},
		{"shares: with no names", []string{}, nil, []string{}, false},
		{"a file in a recorded share", []string{"family/Todo.md"}, []string{"family"}, []string{"family/Todo.md"}, false},
		{"a share wider than recorded", []string{"family"}, []string{"family/Todo.md"}, []string{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := Current{Record: Record{Shares: c.recorded}, Agent: Agent{Shares: c.file}}
			got, all := cur.Shares()
			if all != c.all || !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %#v, %v; want %#v, %v", got, all, c.want, c.all)
			}
		})
	}
}

func TestSharesField(t *testing.T) {
	for _, c := range []struct {
		front string
		want  []string
	}{
		{"", nil},
		{"shares: recipes, notes\n", []string{"recipes", "notes"}},
		{"shares:\n  - recipes\n", []string{"recipes"}},
		{"shares:\n", []string{}},
	} {
		a, err := ParseAgent("kitchen.md", []byte("---\nname: kitchen\ndescription: Plans meals.\n"+c.front+"---\nHelp.\n"))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(a.Shares, c.want) || len(a.Unused) != 0 {
			t.Errorf("%q: shares %#v, unused %v", c.front, a.Shares, a.Unused)
		}
	}
}

func TestCleanShareEntry(t *testing.T) {
	for _, c := range []struct{ in, want, err string }{
		{"recipes", "recipes", ""},
		{"family/Recipes/", "family/Recipes", ""},
		{"family/./Recipes//cake.md", "family/Recipes/cake.md", ""},
		{"family/.", "family", ""},
		{"family/Recipes/../Todo.md", "family/Todo.md", ""},
		{"family/../other", "", "outside the share"},
		{"family//etc", "", "without a leading /"},
		{"/Todo.md", "", "no share name"},
	} {
		got, err := CleanShareEntry(c.in)
		if got != c.want || (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%q: %q, %v", c.in, got, err)
		}
	}
}

func TestWrites(t *testing.T) {
	w := []string{"read_file", WriteFile}
	cases := []struct {
		name     string
		recTools []string
		tools    []string
		dis      []string
		shares   []string
		want     bool
	}{
		{"named and recorded, with shares", w, w, nil, []string{"family/Todo.md"}, true},
		{"no tools list", nil, nil, nil, []string{"family/Todo.md"}, false},
		{"all shares", w, w, nil, nil, false},
		{"no shares", w, w, nil, []string{}, false},
		{"named after it was added", []string{"read_file"}, w, nil, []string{"family"}, false},
		{"disallowed", w, w, []string{WriteFile}, []string{"family"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := Current{Record: Record{Tools: c.recTools, Shares: c.shares}, Agent: Agent{Tools: c.tools, Disallowed: c.dis, Shares: c.shares}}
			if got := cur.Writes(); got != c.want {
				t.Errorf("writes %v, want %v", got, c.want)
			}
			if got := slices.Contains(cur.Tools(), WriteFile); got != c.want {
				t.Errorf("write_file in tools %v, want %v", got, c.want)
			}
		})
	}
	for _, name := range []string{"Write", "Edit", "MultiEdit"} {
		a, err := ParseAgent("a.md", []byte("---\nname: a\ndescription: A.\ntools: Read, "+name+"\n---\nHi.\n"))
		if err != nil || !reflect.DeepEqual(a.Tools, []string{"read_file", WriteFile}) {
			t.Errorf("%s: %v, %v", name, a.Tools, err)
		}
	}
}

func TestInfoPromptChars(t *testing.T) {
	cur := Current{Agent: Agent{Name: "kitchen", Instructions: "Plan the week's meals."},
		Skills: []Skill{{Name: "shopping", Description: "Keeps the list", Body: "Add items at the bottom."}}}
	i := cur.Info(nil)
	if want := len([]rune(cur.Instructions(true).Text)); i.PromptChars != want || want <= len("Plan the week's meals.") {
		t.Errorf("prompt chars %d, want %d with the skill", i.PromptChars, want)
	}
}

func TestAsks(t *testing.T) {
	ask := []string{"read_file", AskAgent}
	cases := []struct {
		name            string
		recTools, tools []string
		recNamed, named []string
		dis             []string
		want            []string
		wantAll, wantOK bool
	}{
		{"every agent", ask, ask, nil, nil, nil, nil, true, true},
		{"named", ask, ask, []string{"kitchen", "home"}, []string{"kitchen", "home"}, nil, []string{"kitchen", "home"}, false, true},
		{"narrowed after it was added", ask, ask, nil, []string{"kitchen"}, nil, []string{"kitchen"}, false, true},
		{"one named after it was added", ask, ask, []string{"kitchen"}, []string{"kitchen", "home"}, nil, []string{"kitchen"}, false, true},
		{"every agent after it was added", ask, ask, []string{"kitchen"}, nil, nil, []string{"kitchen"}, false, true},
		{"no tools list", nil, nil, nil, nil, nil, nil, false, false},
		{"named after it was added", []string{"read_file"}, ask, nil, nil, nil, nil, false, false},
		{"disallowed", ask, ask, nil, nil, []string{AskAgent}, nil, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := Current{Record: Record{Tools: c.recTools, Agents: c.recNamed}, Agent: Agent{Tools: c.tools, Agents: c.named, Disallowed: c.dis}}
			names, all, ok := cur.Asks()
			if ok != c.wantOK || all != c.wantAll || (ok && !all && !reflect.DeepEqual(names, c.want)) {
				t.Errorf("asks %v all %v ok %v", names, all, ok)
			}
			if got := slices.Contains(cur.Tools(), AskAgent); got != c.wantOK {
				t.Errorf("ask_agent in tools %v", got)
			}
		})
	}
	for _, c := range []struct {
		tools  string
		agents []string
	}{
		{"Read, Agent", nil},
		{"Agent(kitchen, home), Read", []string{"kitchen", "home"}},
		{"Task(kitchen)", []string{"kitchen"}},
		{"ask_agent", nil},
		{"Agent(kitchen), Agent", nil},
	} {
		a, err := ParseAgent("a.md", []byte("---\nname: a\ndescription: A.\ntools: "+c.tools+"\n---\nHi.\n"))
		if err != nil || !slices.Contains(a.Tools, AskAgent) || !reflect.DeepEqual(a.Agents, c.agents) || len(a.Notes) > 0 {
			t.Errorf("%s: tools %v agents %v notes %v %v", c.tools, a.Tools, a.Agents, a.Notes, err)
		}
	}
	// Asking for an agent beyond those named when it was added shows.
	r := Record{Tools: ask, Agents: []string{"kitchen"}}
	if more := moreThan(r, Agent{Tools: ask, Agents: []string{"kitchen", "home"}}); !reflect.DeepEqual(more, []string{"agent home"}) {
		t.Errorf("more: %v", more)
	}
	if more := moreThan(r, Agent{Tools: ask}); len(more) != 1 || !strings.HasPrefix(more[0], "every agent") {
		t.Errorf("more: %v", more)
	}
}
