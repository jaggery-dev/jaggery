package agents

import (
	"strings"
)

// SkillChars caps the skills put into an agent's instructions: about 2,000
// tokens at four characters a token (tech-specs/house-agents.md). Skills go
// in whole, in the order the agent file names them, until the next one
// wouldn't fit.
const SkillChars = 8000

// Instructions is the system message an agent adds before the app's
// messages: its instructions, then the skills that fit. Left names the
// skills that didn't.
func (c Current) Instructions() (text string, left []string) {
	var b strings.Builder
	b.WriteString(c.Agent.Instructions)
	used := 0
	var fit []Skill
	for _, s := range c.Skills {
		n := len(s.Name) + len(s.Description) + len(s.Body) + 16
		if used+n > SkillChars {
			left = append(left, s.Name)
			continue
		}
		used += n
		fit = append(fit, s)
	}
	if len(fit) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("# Skills\n\nFollow a skill when the request fits its description.")
		for _, s := range fit {
			b.WriteString("\n\n## ")
			b.WriteString(s.Name)
			b.WriteString("\n\n")
			b.WriteString(s.Description)
			if s.Body != "" {
				b.WriteString("\n\n")
				b.WriteString(s.Body)
			}
		}
	}
	return b.String(), left
}
