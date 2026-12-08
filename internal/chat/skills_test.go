package chat

import (
	"strings"
	"testing"
)

const houseSkills = `# House skills

Notes before the first skill are ignored.

## Meal planner
Plans a week of dinners for the house.
Ask who's eating, check memory for diets,
then give 7 dinners and one shopping list.

## Bin day
Says which bins go out this week.
Recycling and general alternate weekly.

## Empty one
`

func TestParseSkills(t *testing.T) {
	got := ParseSkills(houseSkills, "jag-share/House Skills.md", true)
	if len(got) != 2 {
		t.Fatalf("got %d skills: %+v", len(got), got)
	}
	m := got[0]
	if m.Name != "Meal planner" || m.Description != "Plans a week of dinners for the house." ||
		!strings.HasPrefix(m.Body, "Ask who's eating") || !strings.HasSuffix(m.Body, "one shopping list.") || m.Source != "jag-share/House Skills.md" || !m.Writable {
		t.Errorf("meal planner: %+v", m)
	}
	// A file without ## headings is one skill, named after the file.
	one := ParseSkills("# Title\n\nTells a bedtime story.\nKeep it under 300 words.\n", "notes/story-skills.md", false)
	if len(one) != 1 || one[0].Name != "story-skills" || one[0].Description != "Tells a bedtime story." || one[0].Body != "Keep it under 300 words." {
		t.Errorf("headingless file: %+v", one)
	}
	if len(ParseSkills("", "a/skills.md", false)) != 0 {
		t.Error("an empty file made a skill")
	}
}

func TestIsSkillsFile(t *testing.T) {
	for p, want := range map[string]bool{
		"House Skills.md": true, "notes/cooking-skills.txt": true, "SKILLS.markdown": true, "skills.md": true,
		"skills.pdf": false, "skillset.md": true, "skill.md": false, "skills/readme.md": false, "README.md": false,
	} {
		if got := IsSkillsFile(p); got != want {
			t.Errorf("%s: got %v", p, got)
		}
	}
}

func TestSkillsText(t *testing.T) {
	skills := ParseSkills(houseSkills, "jag-share/House Skills.md", true)
	full, inline := SkillsText(skills, 512, defaultRatio, true)
	if !inline || !strings.Contains(full, "one shopping list") {
		t.Errorf("skills that fit go in whole: %v %q", inline, full)
	}
	list, inline := SkillsText(skills, 60, defaultRatio, true)
	if inline || !strings.Contains(list, "use_skill") || !strings.Contains(list, "- Meal planner: Plans a week") || strings.Contains(list, "shopping list") {
		t.Errorf("too big: a list for use_skill: %v %q", inline, list)
	}
	if text, _ := SkillsText(skills, 60, defaultRatio, false); text != "" {
		t.Errorf("a model that can't call tools gets no list it can't use: %q", text)
	}
	if s, ok := FindSkill(skills, "bin DAY"); !ok || s.Name != "Bin day" {
		t.Error("finding a skill by name ignores case")
	}
}

// Keeping skills are described with their tools only to a model that can
// call them.
func TestSkillsTextKeeping(t *testing.T) {
	skills := ParseSkills(goofySkills, "family-share/Goofy Skills.md", true)
	with, _ := SkillsText(skills, 2000, defaultRatio, true)
	if !strings.Contains(with, `call add_entry with skill "Grocery"`) || !strings.Contains(with, "undo_last_change") {
		t.Errorf("with tools: %q", with)
	}
	without, _ := SkillsText(skills, 2000, defaultRatio, false)
	if strings.Contains(without, "add_entry") {
		t.Errorf("without tools, no tools named: %q", without)
	}
}
