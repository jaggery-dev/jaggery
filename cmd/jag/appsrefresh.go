package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jaggery-dev/jaggery/internal/discovery"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/identity"
)

const (
	// houseAppsRefreshPath is what the page's button and jag apps refresh
	// call: every machine in the house looks for its apps.
	houseAppsRefreshPath = "/v1/house/apps/refresh"
	// appsRefreshPath asks one approved machine to look for its own.
	appsRefreshPath = "/v1/apps/refresh"

	// appsRefreshWait is how long one machine gets to answer, all its
	// addresses together. A look takes 2 s, and may wait for a check that is
	// already running; an address that doesn't answer gets appsRefreshDial.
	appsRefreshWait = 12 * time.Second
	appsRefreshDial = 6 * time.Second
)

// appsRefreshed says which machines looked for apps, by name.
type appsRefreshed struct {
	Looked []string `json:"looked"`
	Missed []string `json:"missed"`
}

// refreshOwnApps looks for apps on this machine.
func refreshOwnApps(ctx context.Context) error {
	addr, ok := lanAddr()
	if !ok {
		return fmt.Errorf("this machine has no address on the home network; run jag doctor")
	}
	return appCache.Refresh(ctx, addr, time.Now())
}

// appsRefreshHandler answers an approved machine that asks this one to look.
func appsRefreshHandler(look func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := look(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// houseAppsRefreshHandler looks on this machine and asks every approved one to
// do the same. It is open to the home network like the rest of the page: it
// changes nothing but what the page lists, and looks seconds apart count once.
func houseAppsRefreshHandler(name string, look func(context.Context) error, peers func() ([]home.Peer, error), ask func(context.Context, home.Peer) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out := appsRefreshed{Looked: []string{}, Missed: []string{}}
		var (
			mu sync.Mutex
			wg sync.WaitGroup
		)
		run := func(name string, f func() error) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := f()
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					out.Missed = append(out.Missed, name)
					return
				}
				out.Looked = append(out.Looked, name)
			}()
		}
		run(name, func() error { return look(r.Context()) })
		list, err := peers()
		if err != nil {
			wg.Wait()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for _, p := range list {
			if p.Trust != home.Approved || !p.Verified() || len(p.Addrs) == 0 {
				continue
			}
			run(p.Name, func() error {
				ctx, cancel := context.WithTimeout(r.Context(), appsRefreshWait)
				defer cancel()
				return ask(ctx, p)
			})
		}
		wg.Wait()
		sort.Strings(out.Looked)
		sort.Strings(out.Missed)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}
}

// askAppsRefresh asks peer to look for its apps, at each of its addresses
// until one answers.
func askAppsRefresh(ctx context.Context, id *identity.Identity, peer home.Peer) error {
	client, err := peerHTTPClient(id, ed25519.PublicKey(peer.PublicKey), 0)
	if err != nil {
		return err
	}
	for _, a := range peer.Addrs {
		url := "https://" + net.JoinHostPort(a.String(), strconv.Itoa(discovery.SecurePort)) + appsRefreshPath
		if err = postAppsRefresh(ctx, client, url); err == nil {
			return nil
		}
	}
	return err
}

func postAppsRefresh(ctx context.Context, client *http.Client, url string) error {
	ctx, cancel := context.WithTimeout(ctx, appsRefreshDial)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer drainClose(resp)
	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusNotFound:
		return nil // from before this existed: it looks every minute by itself
	}
	return fmt.Errorf("asking for a look for apps: %s", resp.Status)
}

// refreshApps is jag apps refresh, through the local agent.
func refreshApps(out io.Writer) error {
	client := &http.Client{Timeout: time.Minute}
	resp, err := client.Post(localAgent()+houseAppsRefreshPath, "application/json", nil)
	if err != nil {
		return errNotRunning(err)
	}
	defer drainClose(resp)
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("the agent running here is older than this command; restart it: jag update, or stop jag up and start it again")
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return fmt.Errorf("the agent couldn't look for apps: %s", strings.TrimSpace(string(msg)))
	}
	var done appsRefreshed
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&done); err != nil {
		return fmt.Errorf("reading the agent's answer: %w", err)
	}
	if len(done.Looked) > 0 {
		fmt.Fprintf(out, "looked for apps on %s\n", strings.Join(done.Looked, ", "))
	}
	if len(done.Missed) > 0 {
		fmt.Fprintf(out, "couldn't look on %s; is it on? (jag peers)\n", strings.Join(done.Missed, ", "))
	}
	fmt.Fprintln(out, "every page in the house shows what was found within a minute: jag apps")
	return nil
}
