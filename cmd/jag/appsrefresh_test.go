package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/jaggery-dev/jaggery/internal/home"
)

// Asking one machine makes every approved one look; the rest aren't asked.
func TestHouseAppsRefresh(t *testing.T) {
	addrs := []netip.Addr{netip.MustParseAddr("192.0.2.20")}
	key := make([]byte, 32)
	peers := func() ([]home.Peer, error) {
		return []home.Peer{
			{Name: "nas", Trust: home.Approved, PublicKey: key, Addrs: addrs},
			{Name: "laptop", Trust: home.Approved, PublicKey: key, Addrs: addrs},
			{Name: "stranger", Trust: home.Pending, PublicKey: key, Addrs: addrs},
			{Name: "unproven", Trust: home.Approved, Addrs: addrs},
		}, nil
	}
	looked := false
	h := houseAppsRefreshHandler("desktop",
		func(context.Context) error { looked = true; return nil }, peers,
		func(_ context.Context, p home.Peer) error {
			if p.Name == "laptop" {
				return errors.New("asleep")
			}
			return nil
		})
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodPost, houseAppsRefreshPath, nil))

	var got appsRefreshed
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !looked {
		t.Error("this machine didn't look")
	}
	if strings.Join(got.Looked, " ") != "desktop nas" || strings.Join(got.Missed, " ") != "laptop" {
		t.Errorf("got %+v", got)
	}
}

// A machine from before this existed answers 404, and looks by itself.
func TestPostAppsRefresh(t *testing.T) {
	for status, ok := range map[int]bool{
		http.StatusNoContent: true, http.StatusNotFound: true, http.StatusInternalServerError: false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		if err := postAppsRefresh(context.Background(), srv.Client(), srv.URL); (err == nil) != ok {
			t.Errorf("%d: %v", status, err)
		}
		srv.Close()
	}
}

func TestRefreshAppsSaysWhoLooked(t *testing.T) {
	status, body := http.StatusOK, `{"looked":["desktop","nas"],"missed":["laptop"]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != houseAppsRefreshPath {
			t.Errorf("asked %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	was := localAgent
	localAgent = func() string { return srv.URL }
	defer func() { localAgent = was }()

	var out bytes.Buffer
	if err := refreshApps(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"looked for apps on desktop, nas", "couldn't look on laptop"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	status, body = http.StatusNotFound, ""
	if err := refreshApps(&out); err == nil || !strings.Contains(err.Error(), "older") {
		t.Errorf("an older agent: %v", err)
	}
}
