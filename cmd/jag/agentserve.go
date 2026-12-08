package main

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jaggery-dev/jaggery/internal/activity"
	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/discovery"
	"github.com/jaggery-dev/jaggery/internal/home"
	"github.com/jaggery-dev/jaggery/internal/house"
	"github.com/jaggery-dev/jaggery/internal/identity"
	"github.com/jaggery-dev/jaggery/internal/router"
)

// agentPrefix starts the model name apps use for an agent: agent/kitchen.
// Ollama's names use ":" and hosted providers can't be named "agent", so it
// can't clash.
const agentPrefix = "agent/"

// agentModels are the house's agents for /v1/models: this machine's, then
// each reachable peer's, once per name.
func agentModels(snap house.Snapshot) []router.MergedModel {
	var out []router.MergedModel
	seen := map[string]bool{}
	add := func(name, machine string) {
		if seen[name] {
			return
		}
		seen[name] = true
		out = append(out, router.MergedModel{ID: agentPrefix + name, Object: "model", OwnedBy: "jaggery agent on " + machine})
	}
	if dir, err := identity.StateDir(); err == nil {
		for _, i := range agents.Infos(dir, nil) {
			add(i.Name, snap.Self.Name)
		}
	}
	for _, m := range sortedPeers(snap) {
		if !m.Reachable || m.Incompatible {
			continue
		}
		for _, i := range m.Inventory.Agents {
			add(i.Name, m.Name)
		}
	}
	return out
}

func sortedPeers(snap house.Snapshot) []house.Machine {
	peers := append([]house.Machine(nil), snap.Peers...)
	sort.Slice(peers, func(i, j int) bool { return peers[i].Name < peers[j].Name })
	return peers
}

// serveAgentRequest answers a chat request for agent/<name>: here, if the
// agent was added on this machine, else on the machine that has it.
func serveAgentRequest(w http.ResponseWriter, r *http.Request, name string, body []byte, entry activity.Entry, chat chatServer, id *identity.Identity, store *home.Store) {
	entry.Agent = name
	entry.Model = "" // the agent's model, once it is known
	if dir, err := identity.StateDir(); err == nil {
		if rec, ok := agents.Find(dir, name); ok {
			serveAgentHere(w, r, rec, body, entry, chat)
			return
		}
	}
	snap := loadHouse()
	for _, m := range sortedPeers(snap) {
		if !m.Reachable || m.Incompatible || !hasAgent(m, name) {
			continue
		}
		start := time.Now()
		meter := newSpeedMeter(w)
		err := forwardAgent(r, meter, id, store, m.MachineID, body)
		entry.ServedBy = m.Name
		entry.DurationMS = time.Since(start).Milliseconds()
		entry.Status = meter.status
		if err != nil {
			if meter.status == 0 {
				writeAPIError(w, http.StatusBadGateway, fmt.Sprintf("agent/%s is on %s, which didn't answer: %v. Check it with jag ping %s", name, m.Name, err, m.Name))
			}
			entry.Status = http.StatusBadGateway
		} else if entry.Status == 0 {
			entry.Status = http.StatusOK
		}
		activityRec.record(r, entry)
		return
	}
	status, msg := http.StatusNotFound, fmt.Sprintf("no agent named %q in the house: jag agent lists them", name)
	for _, m := range snap.Peers {
		if hasAgent(m, name) {
			status, msg = http.StatusServiceUnavailable, fmt.Sprintf("agent/%s is on %s, which is away: check it with jag ping %s", name, m.Name, m.Name)
		}
	}
	writeAPIError(w, status, msg)
	entry.Status = status
	activityRec.record(r, entry)
}

func hasAgent(m house.Machine, name string) bool {
	for _, a := range m.Inventory.Agents {
		if a.Name == name {
			return true
		}
	}
	return false
}

// chatServer serves a chat request for a model, the way ai.local does for
// any app: a hosted model, a group, or a model in the house.
type chatServer func(w http.ResponseWriter, r *http.Request, body []byte, entry activity.Entry)

// serveAgentHere runs an agent added on this machine: its instructions and
// skills go before the app's messages, and the request goes on to the
// agent's model.
func serveAgentHere(w http.ResponseWriter, r *http.Request, rec agents.Record, body []byte, entry activity.Entry, chatTo chatServer) {
	fail := func(status int, msg string) {
		writeAPIError(w, status, msg)
		entry.Status = status
		activityRec.record(r, entry)
	}
	cur, err := agents.Open(rec)
	if err != nil {
		fail(http.StatusInternalServerError, fmt.Sprintf("agent/%s can't be read: %v", rec.Name, err))
		return
	}
	snap := loadHouse()
	model := cur.Agent.Model
	if model == "" {
		var ok bool
		if model, ok = defaultAgentModel(snap); !ok {
			fail(http.StatusServiceUnavailable, fmt.Sprintf("agent/%s uses the house's default model, and the house has no approved chat model: approve one with jag models approve <name>, or name a model in %s", rec.Name, rec.File))
			return
		}
	}
	// Tools only for a model the house knows can call them; any other gets
	// the instructions and the skills that fit, as an app would send them.
	m, known := agentModelInfo(snap, model)
	callsTools := known && agentCanCallTools(m)
	prompt := cur.Instructions(callsTools && slices.Contains(cur.Tools(), agents.UseSkill))
	var tools *agentTools
	if callsTools {
		tools = openAgentTools(r, cur, m, prompt.Fetched)
		if tools != nil {
			tools.app = requestApp(r)
		}
	}
	text := prompt.Text
	if n := tools.note(agentShareNames(snap)); n != "" {
		text = strings.TrimSpace(text + "\n\n" + n)
	}
	out, status, err := agentBody(body, model, text)
	if err != nil {
		if tools != nil {
			tools.close()
		}
		fail(status, fmt.Sprintf("agent/%s: %v", rec.Name, err))
		return
	}
	entry.Model = model
	if tools != nil {
		agentRounds(w, r, out, entry, chatTo, tools, chat.Plan(m.Context, m.MaxReply))
		return
	}
	chatTo(w, r, out, entry)
}

// agentShareNames are the house's shared folders, for an agent's note on
// its tools.
func agentShareNames(snap house.Snapshot) []string {
	dir, err := identity.StateDir()
	if err != nil {
		return nil
	}
	var names []string
	for _, s := range houseShares(dir, snap) {
		names = append(names, s.Name)
	}
	return names
}

// agentBody rewrites an app's chat request for an agent: the agent's model,
// and its instructions as the first system message, before the app's own.
// Everything else the app sent is kept as it was.
func agentBody(body []byte, model, instructions string) ([]byte, int, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("the request isn't JSON: %v", err)
	}
	for _, key := range []string{"tools", "functions"} {
		if raw, ok := req[key]; ok {
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
				return nil, http.StatusBadRequest, fmt.Errorf("an agent doesn't take the app's tools: send the request without tools, or pick a model directly")
			}
		}
	}
	var msgs []json.RawMessage
	if err := json.Unmarshal(req["messages"], &msgs); err != nil || len(msgs) == 0 {
		return nil, http.StatusBadRequest, fmt.Errorf("the request has no messages")
	}
	if instructions != "" {
		sys, _ := json.Marshal(map[string]string{"role": "system", "content": instructions})
		msgs = append([]json.RawMessage{sys}, msgs...)
	}
	req["messages"], _ = json.Marshal(msgs)
	req["model"], _ = json.Marshal(model)
	out, err := json.Marshal(req)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	return out, 0, nil
}

// defaultAgentModel is the model an agent with no model of its own uses: an
// approved chat model already loaded somewhere in the house (the smallest,
// if several are), else the smallest approved one.
func defaultAgentModel(snap house.Snapshot) (string, bool) {
	type option struct {
		name   string
		loaded bool
		size   uint64
	}
	var opts []option
	for _, m := range approvedOnly(snap.All(), approvalList) {
		if !m.Self && (!m.Reachable || m.Incompatible) {
			continue
		}
		for _, rt := range m.Inventory.Runtimes {
			for _, mo := range rt.Models {
				if mo.Pending || !chatCapable(mo.Capabilities) {
					continue
				}
				size := mo.SizeBytes
				if size == 0 {
					size = ^uint64(0) // unknown sorts last
				}
				opts = append(opts, option{mo.Name, mo.Loaded, size})
			}
		}
	}
	if len(opts) == 0 {
		return "", false
	}
	sort.Slice(opts, func(i, j int) bool {
		a, b := opts[i], opts[j]
		if a.loaded != b.loaded {
			return a.loaded
		}
		if a.size != b.size {
			return a.size < b.size
		}
		return a.name < b.name
	})
	return opts[0].name, true
}

// chatCapable: the runtime says the model completes text, or doesn't say.
func chatCapable(caps []string) bool {
	return len(caps) == 0 || contains(caps, "completion")
}

// forwardAgent sends an app's request for an agent to the machine that has
// it, over mutual TLS, and streams the answer back.
func forwardAgent(r *http.Request, w http.ResponseWriter, id *identity.Identity, store *home.Store, machineID string, body []byte) error {
	peer, err := store.Get(machineID)
	if err != nil {
		return err
	}
	if peer.Trust != home.Approved || !peer.Verified() || len(peer.Addrs) == 0 {
		return fmt.Errorf("%s is not a reachable approved machine", peer.Name)
	}
	client, err := peerHTTPClient(id, ed25519.PublicKey(peer.PublicKey), 0)
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(peer.Addrs[0].String(), strconv.Itoa(discovery.SecurePort))
	return proxyStreamWith(r.Context(), client, w, "https://"+addr+"/v1/agent", body)
}

// agentPeerHandler is the far end of forwardAgent, on the secured listener:
// an approved machine passes on an app's request for an agent added here.
func agentPeerHandler(chat chatServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "reading request")
			return
		}
		name, ok := strings.CutPrefix(apiChat.model(body), agentPrefix)
		dir, derr := identity.StateDir()
		var rec agents.Record
		if ok && derr == nil {
			rec, ok = agents.Find(dir, name)
		}
		if !ok || derr != nil {
			writeAPIError(w, http.StatusNotFound, fmt.Sprintf("no agent named %q on this machine", name))
			return
		}
		entry := activity.Entry{At: time.Now().UTC(), Stream: apiChat.streamed(body), Agent: name}
		serveAgentHere(w, r, rec, body, entry, chat)
	}
}
