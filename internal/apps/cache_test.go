package apps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// fakeApp serves a page that can be changed, and counts the requests it gets.
type fakeApp struct {
	body atomic.Value
	hits atomic.Int32
	addr netip.Addr
	port int
}

func startApp(t *testing.T, body string) *fakeApp {
	t.Helper()
	a := &fakeApp{}
	a.body.Store(body)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.hits.Add(1)
		_, _ = w.Write([]byte(a.body.Load().(string)))
	}))
	t.Cleanup(srv.Close)
	ap := netip.MustParseAddrPort(srv.Listener.Addr().String())
	a.addr, a.port = ap.Addr(), int(ap.Port())
	return a
}

func (a *fakeApp) fingerprint(name string) Fingerprint {
	return Fingerprint{Name: name, Ports: []int{a.port}, Probe: "/", Marker: "<title>" + name + "</title>"}
}

func inDir(dir string) func() (string, error) { return func() (string, error) { return dir, nil } }

func names(list []App) string {
	out := ""
	for _, a := range list {
		out += a.Name + " "
	}
	return out
}

// A program that isn't an app, on a port the catalog has, gets a request when
// the machine first looks and when a person asks, and never in between.
func TestOtherProgramsAreLeftAloneBetweenLooks(t *testing.T) {
	app, other := startApp(t, "<title>Jellyfin</title>"), startApp(t, "not an app")
	catalog := []Fingerprint{app.fingerprint("Jellyfin"), other.fingerprint("Portainer")}
	dir, now := t.TempDir(), time.Now()
	c := Cache{TTL: time.Minute, Catalog: catalog, Dir: inDir(dir)}

	for i := range 10 {
		if got := names(c.Get(context.Background(), app.addr, now.Add(time.Duration(i)*2*time.Minute))); got != "Jellyfin " {
			t.Fatalf("check %d lists %q", i, got)
		}
	}
	if got := other.hits.Load(); got != 1 {
		t.Errorf("the other program got %d requests, want only the first look's", got)
	}
	if got := app.hits.Load(); got != 10 {
		t.Errorf("the app was checked %d times, want 10", got)
	}

	// A restarted agent remembers, so it doesn't look either.
	again := Cache{TTL: time.Minute, Catalog: catalog, Dir: inDir(dir)}
	if got := names(again.Get(context.Background(), app.addr, now.Add(time.Hour))); got != "Jellyfin " {
		t.Errorf("after a restart: %q", got)
	}
	if got := other.hits.Load(); got != 1 {
		t.Errorf("a restart sent the other program a request (%d in all)", got)
	}

	if err := again.Refresh(context.Background(), app.addr, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := other.hits.Load(); got != 2 {
		t.Errorf("asking for a look: %d requests in all, want 2", got)
	}
}

func TestFoundAppsAreCheckedOncePerTTL(t *testing.T) {
	app := startApp(t, "<title>Jellyfin</title>")
	c := Cache{TTL: time.Minute, Catalog: []Fingerprint{app.fingerprint("Jellyfin")}}
	now := time.Now()
	c.Get(context.Background(), app.addr, now)
	c.Get(context.Background(), app.addr, now.Add(30*time.Second))
	if got := app.hits.Load(); got != 1 {
		t.Fatalf("checked %d times within the TTL, want 1", got)
	}
	c.Get(context.Background(), app.addr, now.Add(2*time.Minute))
	if got := app.hits.Load(); got != 2 {
		t.Fatalf("checked %d times after the TTL, want 2", got)
	}
}

// An app that stops leaves the page and comes back without a look.
func TestFoundAppLeavesAndReturns(t *testing.T) {
	app := startApp(t, "<title>Jellyfin</title>")
	c := Cache{TTL: time.Minute, Catalog: []Fingerprint{app.fingerprint("Jellyfin")}, Dir: inDir(t.TempDir())}
	now := time.Now()
	for i, step := range []struct{ body, want string }{
		{"<title>Jellyfin</title>", "Jellyfin "},
		{"starting", ""},
		{"<title>Jellyfin</title>", "Jellyfin "},
	} {
		app.body.Store(step.body)
		if got := names(c.Get(context.Background(), app.addr, now.Add(time.Duration(i)*2*time.Minute))); got != step.want {
			t.Fatalf("step %d lists %q, want %q", i, got, step.want)
		}
	}
}

// A new app waits for a look, which counts at once; what a look no longer
// finds is forgotten.
func TestRefreshFindsNewAppsAndForgetsOldOnes(t *testing.T) {
	first, second := startApp(t, "<title>Jellyfin</title>"), startApp(t, "nothing yet")
	c := Cache{TTL: time.Minute, Catalog: []Fingerprint{first.fingerprint("Jellyfin"), second.fingerprint("Immich")}, Dir: inDir(t.TempDir())}
	ctx, now := context.Background(), time.Now()
	c.Get(ctx, first.addr, now)

	first.body.Store("gone")
	second.body.Store("<title>Immich</title>")
	if got := names(c.Get(ctx, first.addr, now.Add(2*time.Minute))); got != "" {
		t.Fatalf("before the look: %q", got)
	}
	now = now.Add(2*time.Minute + time.Second)
	if err := c.Refresh(ctx, first.addr, now); err != nil {
		t.Fatal(err)
	}
	if got := names(c.Get(ctx, first.addr, now)); got != "Immich " {
		t.Fatalf("after the look: %q", got)
	}
	first.body.Store("<title>Jellyfin</title>")
	if got := names(c.Get(ctx, first.addr, now.Add(2*time.Minute))); got != "Immich " {
		t.Fatalf("a forgotten app came back without a look: %q", got)
	}
}

func TestLooksSecondsApartCountOnce(t *testing.T) {
	app := startApp(t, "<title>Jellyfin</title>")
	c := Cache{TTL: time.Minute, Catalog: []Fingerprint{app.fingerprint("Jellyfin")}}
	now := time.Now()
	for _, after := range []time.Duration{0, time.Second, 4 * time.Second, 6 * time.Second} {
		if err := c.Refresh(context.Background(), app.addr, now.Add(after)); err != nil {
			t.Fatal(err)
		}
	}
	if got := app.hits.Load(); got != 2 {
		t.Fatalf("looked %d times, want 2", got)
	}
}

// A look cut short keeps what was known.
func TestCancelledRefreshKeepsWhatWasFound(t *testing.T) {
	app := startApp(t, "<title>Jellyfin</title>")
	c := Cache{TTL: time.Minute, Catalog: []Fingerprint{app.fingerprint("Jellyfin")}, Dir: inDir(t.TempDir())}
	now := time.Now()
	c.Get(context.Background(), app.addr, now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Refresh(ctx, app.addr, now.Add(time.Minute)); err == nil {
		t.Error("a cancelled look reported no error")
	}
	if got := names(c.Get(context.Background(), app.addr, now.Add(2*time.Minute))); got != "Jellyfin " {
		t.Errorf("after a cancelled look: %q", got)
	}
}

// A damaged file counts as never having looked, and is written again.
func TestDamagedFoundFileIsReplaced(t *testing.T) {
	app, dir := startApp(t, "<title>Jellyfin</title>"), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FoundFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := Cache{TTL: time.Minute, Catalog: []Fingerprint{app.fingerprint("Jellyfin")}, Dir: inDir(dir)}
	if got := names(c.Get(context.Background(), app.addr, time.Now())); got != "Jellyfin " {
		t.Fatalf("lists %q", got)
	}
	f, err := loadFound(dir)
	if err != nil || len(f.Apps) != 1 || f.Apps[0] != (Found{Name: "Jellyfin", Port: app.port}) || f.LookedAt.IsZero() {
		t.Fatalf("saved %+v, %v", f, err)
	}
}
