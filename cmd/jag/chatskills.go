package main

// The house chat's skills: instructions the house writes in files whose
// names contain "skills", in any shared folder (tech-specs/house-chat.md).
// They are read through the shares like any other file, so every read is
// in `jag files log` under "house chat".

import (
	"context"
	"sync"
	"time"

	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/identity"
	"github.com/jaggery-dev/jaggery/internal/shares"
)

const (
	// skillsFresh is how long found skills are used before looking again,
	// so a busy conversation doesn't re-read every Skills file per message.
	skillsFresh = time.Minute
	// maxSkillsFiles is the most Skills files read in the whole house.
	maxSkillsFiles = 20
)

// skillsCache keeps the house's skills between messages.
type skillsCache struct {
	mu     sync.Mutex
	at     time.Time
	skills []chat.Skill
	find   func(ctx context.Context) []chat.Skill
}

func (c *skillsCache) Get(ctx context.Context, now time.Time) []chat.Skill {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || now.Sub(c.at) >= skillsFresh {
		c.skills, c.at = c.find(ctx), now
	}
	return c.skills
}

// findHouseSkills reads every Skills file in the house's online shares.
func findHouseSkills(ctx context.Context, id *identity.Identity, store *home.Store) []chat.Skill {
	dir, err := identity.StateDir()
	if err != nil {
		return nil
	}
	who := fileCaller{App: "house chat"}
	var out []chat.Skill
	files := 0
	for _, hs := range houseShares(dir, loadHouse()) {
		if !hs.Online {
			continue
		}
		found, _, err := doFiles(ctx, id, store, shares.Request{Op: shares.OpSearch, Share: hs.Name, Query: "skills"}, who)
		if err != nil {
			continue
		}
		seen := map[string]bool{}
		for _, m := range found.Matches {
			if m.Line != 0 || seen[m.Path] || !chat.IsSkillsFile(m.Path) || files >= maxSkillsFiles {
				continue
			}
			seen[m.Path] = true
			files++
			read, _, err := doFiles(ctx, id, store, shares.Request{Op: shares.OpRead, Share: hs.Name, Path: m.Path, Length: chat.MaxSkillsFile}, who)
			if err != nil || !read.Text {
				continue
			}
			out = append(out, chat.ParseSkills(string(read.Data), hs.Name+"/"+m.Path, hs.Writable)...)
		}
	}
	return out
}
