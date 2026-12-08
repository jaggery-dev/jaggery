package agents

import (
	"fmt"
	"path"
	"strings"
)

// A shares entry is a share's name, for all of it, or a share's name and a
// path inside it, for one file or folder: "family-share/Recipes".

// SplitShare splits an entry into the share and the path inside it; the
// path is empty for the whole share.
func SplitShare(entry string) (share, inside string) {
	share, inside, _ = strings.Cut(entry, "/")
	return share, inside
}

// CleanShareEntry tidies an entry from an agent file, and refuses one that
// would reach outside its share.
func CleanShareEntry(entry string) (string, error) {
	share, inside := SplitShare(strings.TrimSpace(entry))
	if share == "" {
		return "", fmt.Errorf("shares: %q has no share name before the path", entry)
	}
	if inside == "" {
		return share, nil
	}
	if strings.HasPrefix(inside, "/") {
		return "", fmt.Errorf("shares: %q: write the path inside the share without a leading /", entry)
	}
	clean := path.Clean(inside)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("shares: %q reaches outside the share", entry)
	}
	if clean == "." {
		return share, nil
	}
	return share + "/" + clean, nil
}

// Within reports whether p (a path inside a share, "" for its top) is base
// or inside it.
func Within(base, p string) bool {
	return base == "" || p == base || strings.HasPrefix(p, base+"/")
}

// coversShare reports whether one of the entries covers entry: the same
// share, and the entry's path inside one of theirs.
func coversShare(entries []string, entry string) bool {
	share, inside := SplitShare(entry)
	for _, e := range entries {
		s, base := SplitShare(e)
		if s == share && Within(base, inside) {
			return true
		}
	}
	return false
}
