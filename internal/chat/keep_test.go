package chat

import (
	"strings"
	"testing"
	"time"
)

// The Goofy format, as a house writes it.
const goofySkills = "# Goofy Skills\n\nGoofy reads this file.\n\n- **say**: the kind of things you'd say\n\n" +
	"## Baby activity\n\n- say: anything the baby did or had: woke up, slept, fed\n- file: Baby Diary.md\n- add: top\n- line: {date} {time} - {text}\n\n" +
	"## To-do\n\n- say: add to my to-do list; finished a task\n- file: Todo.md\n- add: bottom\n- line: - [ ] {text}\n- done: check\n\n" +
	"## Grocery\n\n- say: we need, we're out of; bought something\n- file: Grocery.md\n- add: bottom\n- line: - {text}\n- done: remove\n"

func TestParseGoofySkills(t *testing.T) {
	got := ParseSkills(goofySkills, "family-share/Goofy Skills.md", true)
	if len(got) != 3 {
		t.Fatalf("got %d: %+v", len(got), got)
	}
	b, todo, g := got[0], got[1], got[2]
	if b.Name != "Baby activity" || b.Description != "anything the baby did or had: woke up, slept, fed" || b.File != "Baby Diary.md" || b.Add != "top" || b.Line != "{date} {time} - {text}" || b.Done != "" || b.Share != "family-share" || b.Body != "" {
		t.Errorf("baby: %+v", b)
	}
	if todo.Done != "check" || todo.Line != "- [ ] {text}" || g.Done != "remove" || !g.Keeps() {
		t.Errorf("todo %+v, grocery %+v", todo, g)
	}
}

func TestEntryTime(t *testing.T) {
	now := time.Date(2026, 11, 24, 0, 10, 0, 0, time.UTC)
	for in, want := range map[string]string{"": "24-Nov 00:10", "00:05": "24-Nov 00:05", "23:30": "23-Nov 23:30", "00:50": "24-Nov 00:50"} {
		at, err := EntryTime(now, in)
		if err != nil || at.Format("02-Jan 15:04") != want {
			t.Errorf("%q: got %s %v, want %s", in, at.Format("02-Jan 15:04"), err, want)
		}
	}
	if _, err := EntryTime(now, "half past"); err == nil {
		t.Error("accepted a time that isn't HH:MM")
	}
}

func TestAddAndFinish(t *testing.T) {
	skills := ParseSkills(goofySkills, "family-share/Goofy Skills.md", true)
	baby, todo, grocery := skills[0], skills[1], skills[2]
	at := time.Date(2026, 11, 24, 19, 5, 0, 0, time.UTC)

	diary := "24-Nov 17:48 - Baby diaper was changed\n24-Nov 13:41 - Baby woke up\n"
	out, line, _ := AddEntry(diary, baby, "Baby slept", at)
	if line != "24-Nov 19:05 - Baby slept" || !strings.HasPrefix(out, line+"\n24-Nov 17:48") {
		t.Errorf("diary, newest first: %q", out)
	}
	out, _, _ = AddEntry("# Diary\n\n24-Nov 17:48 - x\n", baby, "fed", at)
	if !strings.HasPrefix(out, "# Diary\n\n24-Nov 19:05 - fed\n") {
		t.Errorf("top goes under the title: %q", out)
	}
	out, line, _ = AddEntry(" \n- Shampoo\n- Tomato\n\n", grocery, " milk ", at)
	if line != "- milk" || out != " \n- Shampoo\n- Tomato\n- milk\n" {
		t.Errorf("grocery, at the bottom: %q", out)
	}
	if out, _, _ = AddEntry("", todo, "Nursery", at); out != "- [ ] Nursery\n" {
		t.Errorf("a new file: %q", out)
	}

	list := "\n- [ ] Explore tax voucher \n- [x] Nursery done\n- [ ] Nursery \n"
	out, changed, err := FinishItem(list, todo, "nursery")
	if err != nil || changed != "- [x] Nursery" || !strings.Contains(out, "- [x] Nursery \n") || !strings.Contains(out, "- [ ] Explore") {
		t.Errorf("check: %q %q %v", out, changed, err)
	}
	out, changed, err = FinishItem("- Shampoo\n- Tomato\n", grocery, "TOMATO")
	if err != nil || changed != "- Tomato" || out != "- Shampoo\n" {
		t.Errorf("remove: %q %q %v", out, changed, err)
	}
	if _, _, err := FinishItem("- Shampoo\n", grocery, "milk"); err == nil {
		t.Error("finished an item that isn't there")
	}
	if _, _, err := FinishItem("x", baby, "x"); err == nil {
		t.Error("a diary has no items to finish")
	}
}
