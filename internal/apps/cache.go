package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Looking for apps means sending a web request to every port in the catalog,
// and whatever else listens there gets it too. Done every minute, it ended a
// program's live connection each time: that program took one connection at a
// time, on a port the catalog has for another app. So the whole catalog is
// tried only once on a new machine, and after that when a person asks
// (Refresh). In between, only the apps already found are checked.

// FoundFile keeps what the last look found, in the state directory, so a
// restarted agent lists its apps without looking again.
const FoundFile = "found-apps.json"

// refreshEvery is the least time between two looks: anyone at home can ask
// for one, and several may ask at once.
const refreshEvery = 5 * time.Second

// Found is one app the last look found: its name in the catalog and the port.
type Found struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

type foundFile struct {
	LookedAt time.Time `json:"looked_at"`
	Apps     []Found   `json:"apps"`
}

// Cache holds this machine's apps. Inventory is collected every few seconds
// for each peer that asks, and apps come and go far more slowly, so the apps
// found are checked at most once per TTL: one that stops leaves the page, and
// comes back when it starts again. A change to the owner's entries counts at
// once, without waiting out the TTL.
type Cache struct {
	TTL     time.Duration
	Catalog []Fingerprint
	// Dir, if set, returns the state directory, where the last look is kept.
	Dir func() (string, error)
	// Custom, if set, returns the owner's entries (jag apps add).
	Custom func() []Custom
	// Names, if set, returns the names the owner gave apps (jag apps name).
	Names func() []Name

	mu     sync.Mutex
	loaded bool
	last   foundFile
	at     time.Time
	addr   netip.Addr
	custom string
	found  []App
}

// Get returns the apps that answer on addr now. Only the first call on a
// machine that has never looked tries the whole catalog.
func (c *Cache) Get(ctx context.Context, addr netip.Addr, now time.Time) []App {
	var custom []Custom
	if c.Custom != nil {
		custom = c.Custom()
	}
	var names []Name
	if c.Names != nil {
		names = c.Names()
	}
	key := fmt.Sprint(custom)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	if addr != c.addr || key != c.custom || c.at.IsZero() || now.Sub(c.at) >= c.TTL {
		var detected []App
		if c.last.LookedAt.IsZero() {
			// A look that can't be saved still counts until the agent stops.
			detected, _ = c.look(ctx, addr, now)
		} else {
			detected = Detect(ctx, addr, only(c.Catalog, c.last.Apps))
		}
		c.found = Merge(detected, custom, func(port int) bool { return PortAnswers(ctx, addr, port) })
		c.addr, c.at, c.custom = addr, now, key
	}
	// Names cost nothing to apply, so a new or removed one shows at once.
	return ApplyNames(c.found, names)
}

// Refresh looks for every app in the catalog on addr. What it finds replaces
// what was found before. A look in the last few seconds counts as this one.
func (c *Cache) Refresh(ctx context.Context, addr netip.Addr, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	if since := now.Sub(c.last.LookedAt); since >= 0 && since < refreshEvery {
		return nil
	}
	_, err := c.look(ctx, addr, now)
	c.at = time.Time{} // the next Get lists what this found
	return err
}

// look tries the whole catalog and keeps what it found. The caller holds mu.
func (c *Cache) look(ctx context.Context, addr netip.Addr, now time.Time) ([]App, error) {
	detected := Detect(ctx, addr, c.Catalog)
	if err := ctx.Err(); err != nil {
		return nil, err // cut short: what it missed may still be there
	}
	c.last = foundFile{LookedAt: now.UTC(), Apps: []Found{}}
	for _, a := range detected {
		c.last.Apps = append(c.last.Apps, Found{Name: a.Name, Port: a.Port})
	}
	if c.Dir == nil {
		return detected, nil
	}
	dir, err := c.Dir()
	if err != nil {
		return detected, err
	}
	return detected, saveFound(dir, c.last)
}

// load reads the last look once. The caller holds mu. A file that can't be
// read counts as never having looked: the next look writes it again.
func (c *Cache) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.Dir == nil {
		return
	}
	if dir, err := c.Dir(); err == nil {
		c.last, _ = loadFound(dir)
	}
}

// only is the part of the catalog that recognises the apps in found, each on
// the port it was found on. An app the catalog no longer has is left out.
func only(catalog []Fingerprint, found []Found) []Fingerprint {
	var out []Fingerprint
	for _, fp := range catalog {
		var ports []int
		for _, f := range found {
			if f.Name == fp.Name {
				ports = append(ports, f.Port)
			}
		}
		if len(ports) > 0 {
			fp.Ports = ports
			out = append(out, fp)
		}
	}
	return out
}

func loadFound(dir string) (foundFile, error) {
	b, err := os.ReadFile(filepath.Join(dir, FoundFile))
	if errors.Is(err, os.ErrNotExist) {
		return foundFile{}, nil
	}
	if err != nil {
		return foundFile{}, err
	}
	var f foundFile
	if err := json.Unmarshal(b, &f); err != nil {
		return foundFile{}, fmt.Errorf("reading %s: %w", FoundFile, err)
	}
	return f, nil
}

func saveFound(dir string, f foundFile) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, FoundFile+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, FoundFile))
}
