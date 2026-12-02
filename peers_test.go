package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	probeEvery = 150 * time.Millisecond
	heartbeatEvery = 150 * time.Millisecond
	sessionTimeout = 900 * time.Millisecond
	pollEvery = 40 * time.Millisecond
	os.Exit(m.Run())
}

type node struct {
	*p2p
	ks     keyStore
	cfgDir string
	dir    string
	name   string
}

// newNode starts an app instance with its own key, settings and folder,
// reading paired devices from cfgDir like a real restart would.
func newNode(t *testing.T, name string, ks keyStore, cfgDir, dir string) *node {
	t.Helper()
	cfgPath := filepath.Join(cfgDir, "config.json")
	var cfg config
	if b, err := os.ReadFile(cfgPath); err == nil {
		json.Unmarshal(b, &cfg)
	}
	a := &app{dir: dir, devices: map[string]*device{}, cfgPath: cfgPath, peers: cfg.Peers}
	p, err := startP2P(a, ks, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	p.name = name
	a.p2p = p
	t.Cleanup(p.close)
	return &node{p, ks, cfgDir, dir, name}
}

func fresh(t *testing.T, name string) *node {
	return newNode(t, name, &memKeyStore{}, t.TempDir(), t.TempDir())
}

func (n *node) addr() string { return fmt.Sprintf("127.0.0.1:%d", n.port) }

// restart closes the node and starts it again with the same key and settings
// on a new port (as if its IP address changed).
func (n *node) restart(t *testing.T) *node {
	n.close()
	return newNode(t, n.name, n.ks, n.cfgDir, n.dir)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

// see makes a discover b (what an mDNS result does).
func see(t *testing.T, a, b *node) {
	t.Helper()
	a.candidate(b.id.ID, []string{b.addr()})
	waitFor(t, a.name+" sees "+b.name, func() bool { return a.device(b.id.ID) != nil && a.device(b.id.ID).Online })
}

func (p *p2p) device(id string) *deviceView {
	for _, d := range p.view()["devices"].([]deviceView) {
		if d.ID == id {
			return &d
		}
	}
	return nil
}

func (p *p2p) req(id string) *pairReq {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.reqs[id]; r != nil {
		c := *r
		return &c
	}
	return nil
}

func (p *p2p) state(id string) string {
	if r := p.req(id); r != nil {
		return r.State
	}
	return ""
}

func (p *p2p) incomingFrom(peer string) *pairReq {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.activeIncomingLocked(peer); r != nil {
		c := *r
		return &c
	}
	return nil
}

// pair runs the whole flow with a as sender and b as receiver.
func pair(t *testing.T, a, b *node) {
	t.Helper()
	see(t, a, b)
	req, incoming, err := a.startPair(b.id.ID)
	if err != nil || incoming {
		t.Fatalf("startPair: %v %v", err, incoming)
	}
	waitFor(t, "request shown on receiver", func() bool { return b.state(req) == "pending" })
	waitFor(t, "sender waiting", func() bool { return a.state(req) == "waiting" })
	if a.device(b.id.ID).Status != "Waiting for approval" || b.device(a.id.ID) != nil && b.device(a.id.ID).Status != "Wants to pair" {
		t.Fatalf("statuses: %q", a.device(b.id.ID).Status)
	}
	ca, cb := a.req(req).Code, b.req(req).Code
	if len(ca) != 6 || ca != cb {
		t.Fatalf("codes differ: %q vs %q", ca, cb)
	}
	if b.req(req).Name != a.name {
		t.Fatalf("receiver sees name %q", b.req(req).Name)
	}
	if err := a.pairAction(req, "confirm"); err == nil {
		t.Fatal("sender confirmed before acceptance")
	}
	if err := b.pairAction(req, "accept"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "sender sees acceptance", func() bool { return a.state(req) == "accepted" })
	if a.isPaired(b.id.ID) || b.isPaired(a.id.ID) {
		t.Fatal("paired before the sender confirmed the code")
	}
	if err := a.pairAction(req, "confirm"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "both paired", func() bool { return a.isPaired(b.id.ID) && b.isPaired(a.id.ID) })
	waitFor(t, "both requests done", func() bool { return a.state(req) == "paired" && b.state(req) == "paired" })
}

func TestPairConnectAndSend(t *testing.T) {
	mac, win := fresh(t, "Studio Mac"), fresh(t, "OFFICE-PC")
	pair(t, mac, win)
	if s := mac.device(win.id.ID).Status; s != "Paired" {
		t.Fatalf("mac shows %q, want Paired (not Connected before a session)", s)
	}
	if mac.connected(win.id.ID) {
		t.Fatal("pairing alone must not open a session")
	}
	if entries, _ := os.ReadDir(win.dir); len(entries) != 0 {
		t.Fatal("pairing alone must not transfer files")
	}
	if err := mac.connect(win.id.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "both connected", func() bool {
		return mac.device(win.id.ID).Status == "Connected" && win.device(mac.id.ID) != nil && win.device(mac.id.ID).Status == "Connected"
	})
	// Session stays up on heartbeats.
	time.Sleep(2 * sessionTimeout)
	if !mac.connected(win.id.ID) || !win.connected(mac.id.ID) {
		t.Fatal("session dropped despite heartbeats")
	}
	data := bytes.Repeat([]byte("wifi"), 300000)
	saved, err := mac.sendFile(win.id.ID, "report.pdf", int64(len(data)), bytes.NewReader(data))
	if err != nil || saved != "report.pdf" {
		t.Fatalf("send: %q %v", saved, err)
	}
	got, err := os.ReadFile(filepath.Join(win.dir, "report.pdf"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("received file differs: %v", err)
	}
	// And back the other way, same name: kept side by side.
	saved, err = win.sendFile(mac.id.ID, "report.pdf", 3, strings.NewReader("abc"))
	if err != nil || saved != "report.pdf" {
		t.Fatalf("reverse send: %q %v", saved, err)
	}
	mac.disconnect(win.id.ID)
	waitFor(t, "both disconnected", func() bool { return !mac.connected(win.id.ID) && !win.connected(mac.id.ID) })
	if _, err := mac.sendFile(win.id.ID, "x.txt", 1, strings.NewReader("x")); err == nil {
		t.Fatal("sent without a session")
	}
	if s := win.device(mac.id.ID).Status; s != "Paired" {
		t.Fatalf("after disconnect: %q", s)
	}
}

func TestDeclineThenRetry(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	see(t, a, b)
	req, _, _ := a.startPair(b.id.ID)
	waitFor(t, "pending", func() bool { return b.state(req) == "pending" })
	if err := b.pairAction(req, "decline"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "sender sees decline", func() bool { return a.state(req) == "declined" })
	if err := b.pairAction(req, "accept"); err == nil {
		t.Fatal("accepted a declined request")
	}
	if a.isPaired(b.id.ID) || b.isPaired(a.id.ID) {
		t.Fatal("paired after decline")
	}
	pair(t, a, b) // retry works
}

func TestSenderCancels(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	see(t, a, b)
	req, _, _ := a.startPair(b.id.ID)
	waitFor(t, "pending", func() bool { return b.state(req) == "pending" })
	if err := a.pairAction(req, "cancel"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "receiver sees cancel", func() bool { return b.state(req) == "cancelled" })
	if err := b.pairAction(req, "accept"); err == nil {
		t.Fatal("accepted a cancelled request")
	}
	if a.isPaired(b.id.ID) || b.isPaired(a.id.ID) {
		t.Fatal("paired after cancel")
	}
}

func TestCancelAfterAcceptance(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	see(t, a, b)
	req, _, _ := a.startPair(b.id.ID)
	waitFor(t, "pending", func() bool { return b.state(req) == "pending" })
	b.pairAction(req, "accept")
	waitFor(t, "accepted", func() bool { return a.state(req) == "accepted" })
	a.pairAction(req, "cancel") // e.g. the codes didn't match
	waitFor(t, "receiver sees cancel", func() bool { return b.state(req) == "cancelled" })
	if a.isPaired(b.id.ID) || b.isPaired(a.id.ID) {
		t.Fatal("paired after the sender rejected the code")
	}
}

func TestTimeout(t *testing.T) {
	old := pairTimeout
	pairTimeout = 400 * time.Millisecond
	defer func() { pairTimeout = old }()
	a, b := fresh(t, "A"), fresh(t, "B")
	see(t, a, b)
	req, _, _ := a.startPair(b.id.ID)
	waitFor(t, "pending", func() bool { return b.state(req) == "pending" })
	waitFor(t, "both expired", func() bool { b.view(); return a.state(req) == "expired" && b.state(req) == "expired" })
	if err := b.pairAction(req, "accept"); err == nil {
		t.Fatal("accepted an expired request")
	}
	pairTimeout = old
	pair(t, a, b) // retry works
}

func TestConfirmTimeout(t *testing.T) {
	old := confirmTimeout
	confirmTimeout = 300 * time.Millisecond
	defer func() { confirmTimeout = old }()
	a, b := fresh(t, "A"), fresh(t, "B")
	see(t, a, b)
	req, _, _ := a.startPair(b.id.ID)
	waitFor(t, "pending", func() bool { return b.state(req) == "pending" })
	b.pairAction(req, "accept")
	waitFor(t, "both expired", func() bool { b.view(); return a.state(req) == "expired" && b.state(req) == "expired" })
	if a.isPaired(b.id.ID) || b.isPaired(a.id.ID) {
		t.Fatal("paired without confirmation")
	}
}

func TestSimultaneousRequests(t *testing.T) {
	for i := 0; i < 5; i++ {
		a, b := fresh(t, "A"), fresh(t, "B")
		see(t, a, b)
		see(t, b, a)
		var ra, rb string
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); ra, _, _ = a.startPair(b.id.ID) }()
		go func() { defer wg.Done(); rb, _, _ = b.startPair(a.id.ID) }()
		wg.Wait()
		// Exactly one request survives and is shown on the other side.
		var winner string
		waitFor(t, "one request wins", func() bool {
			sa, sb := a.state(ra), b.state(rb)
			switch {
			case a.state(ra) == "waiting" && b.state(ra) == "pending" && sb != "sending" && sb != "waiting":
				winner = ra
			case b.state(rb) == "waiting" && a.state(rb) == "pending" && sa != "sending" && sa != "waiting":
				winner = rb
			default:
				return false
			}
			return true
		})
		sender, receiver := a, b
		if winner == rb {
			sender, receiver = b, a
		}
		// The loser's own request ended; the winner's is the only pending one.
		if receiver.incomingFrom(sender.id.ID).ID != winner {
			t.Fatal("receiver has the wrong incoming request")
		}
		receiver.pairAction(winner, "accept")
		waitFor(t, "accepted", func() bool { return sender.state(winner) == "accepted" })
		sender.pairAction(winner, "confirm")
		waitFor(t, "both paired", func() bool { return a.isPaired(b.id.ID) && b.isPaired(a.id.ID) })
		a.close()
		b.close()
	}
}

func TestRequestWhenOtherSideAlreadyAsked(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	see(t, a, b)
	see(t, b, a)
	req, _, _ := a.startPair(b.id.ID)
	waitFor(t, "pending", func() bool { return b.state(req) == "pending" })
	got, incoming, err := b.startPair(a.id.ID)
	if err != nil || !incoming || got != req {
		t.Fatalf("expected the existing incoming request, got %q %v %v", got, incoming, err)
	}
}

func TestDuplicateRequests(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	see(t, a, b)
	r1, _, _ := a.startPair(b.id.ID)
	r2, _, _ := a.startPair(b.id.ID) // double click
	if r1 != r2 {
		t.Fatal("second click sent a second request")
	}
	waitFor(t, "pending", func() bool { return b.state(r1) == "pending" })
	// The sender restarts and asks again: the stale request is replaced.
	a2 := a.restart(t)
	see(t, a2, b)
	r3, _, _ := a2.startPair(b.id.ID)
	waitFor(t, "new pending", func() bool { return b.state(r3) == "pending" })
	if b.state(r1) != "cancelled" {
		t.Fatalf("old request is %q", b.state(r1))
	}
	n := 0
	for _, r := range b.view()["requests"].([]reqView) {
		if !r.Outgoing && (r.State == "pending") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d pending requests shown", n)
	}
}

func TestDuplicateNames(t *testing.T) {
	me := fresh(t, "Me")
	x, y := fresh(t, "Office PC"), fresh(t, "Office PC")
	see(t, me, x)
	see(t, me, y)
	// Advertised twice (two interfaces): still one entry.
	me.candidate(x.id.ID, []string{x.addr()})
	me.candidate(me.id.ID, []string{me.addr()}) // ourselves: ignored
	time.Sleep(100 * time.Millisecond)
	devs := me.view()["devices"].([]deviceView)
	if len(devs) != 2 || devs[0].ID == devs[1].ID || devs[0].Short == devs[1].Short {
		t.Fatalf("devices: %+v", devs)
	}
	pair(t, me, y)
	if me.device(x.id.ID).Paired || !me.device(y.id.ID).Paired {
		t.Fatal("paired the wrong one of two same-named devices")
	}
}

func TestSpoofedIdentityRejected(t *testing.T) {
	me, real, impostor := fresh(t, "Me"), fresh(t, "Real"), fresh(t, "Real")
	pair(t, me, real)
	// The impostor advertises the real device's ID at its own address.
	if _, err := me.hello(real.id.ID, impostor.addr()); err == nil {
		t.Fatal("impostor passed the identity check")
	}
	real.close()
	me.mu.Lock()
	me.found = map[string]*foundPeer{}
	me.paired[real.id.ID].Addrs = []string{impostor.addr()}
	me.mu.Unlock()
	if err := me.connect(real.id.ID); err == nil {
		t.Fatal("connected to an impostor")
	}
	// The impostor can't act on someone else's request either.
	ctx := context.Background()
	impostor.mu.Lock()
	impostor.found[me.id.ID] = &foundPeer{ID: me.id.ID, Addrs: []string{me.addr()}}
	impostor.mu.Unlock()
	if err := impostor.call(ctx, me.id.ID, "POST", "/p2p/session", nil, nil); statusOf(err) != 403 {
		t.Fatalf("impostor session: %v", err)
	}
}

func TestReplayAndCommitment(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	pair(t, a, b)
	var req string
	a.mu.Lock()
	for id, r := range a.reqs {
		if r.Outgoing {
			req = id
		}
	}
	a.mu.Unlock()
	ctx := context.Background()
	// Replaying the confirmation, or the original request ID, creates nothing new.
	if err := a.call(ctx, b.id.ID, "POST", "/p2p/pair/"+req+"/confirm", nil, nil); err == nil {
		t.Fatal("confirm replay accepted")
	}
	err := a.call(ctx, b.id.ID, "POST", "/p2p/pair", map[string]string{"req": req, "name": "A", "os": "darwin", "commit": strings.Repeat("ab", 32)}, nil)
	if statusOf(err) != 409 {
		t.Fatalf("reused request ID: %v", err)
	}
	// A reveal that doesn't match the commitment is refused.
	c := fresh(t, "C")
	see(t, c, b)
	r2 := randHex(16)
	var resp struct{ NB string }
	if err := c.call(ctx, b.id.ID, "POST", "/p2p/pair", map[string]string{"req": r2, "name": "C", "os": "windows", "commit": strings.Repeat("cd", 32)}, &resp); err != nil {
		t.Fatal(err)
	}
	if err := c.call(ctx, b.id.ID, "POST", "/p2p/pair/"+r2+"/reveal", map[string]string{"na": strings.Repeat("00", 32)}, nil); statusOf(err) != 400 {
		t.Fatalf("bad reveal: %v", err)
	}
	if b.state(r2) == "pending" {
		t.Fatal("request shown despite a bad commitment")
	}
}

func TestReconnectAfterRestartAndAddressChange(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	pair(t, a, b)
	oldAddr := b.addr()

	// B restarts on another port (new address). Pairing is kept on both sides.
	b2 := b.restart(t)
	if b2.addr() == oldAddr || b2.id.ID != b.id.ID {
		t.Fatal("restart didn't change the address or kept a different identity")
	}
	if !b2.isPaired(a.id.ID) {
		t.Fatal("pairing lost after restart")
	}
	// B checks its saved peers at start, so A learns B's new address from
	// that verified connection (mDNS would also report it). A then
	// reconnects without a new pair request.
	waitFor(t, "A learned B's new address", func() bool {
		ad := a.addrsFor(b2.id.ID)
		return len(ad) > 0 && ad[0] == b2.addr() && a.device(b.id.ID).Status == "Paired"
	})
	if err := a.connect(b2.id.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "connected", func() bool { return a.connected(b2.id.ID) && b2.connected(a.id.ID) })
	if _, err := a.sendFile(b2.id.ID, "after-move.txt", 2, strings.NewReader("ok")); err != nil {
		t.Fatal(err)
	}

	// A restarts too; B reconnects to it (B learns nothing new is needed).
	a2 := a.restart(t)
	if !a2.isPaired(b2.id.ID) {
		t.Fatal("pairing lost after A restart")
	}
	waitFor(t, "A2 finds B via saved address", func() bool { d := a2.device(b2.id.ID); return d != nil && d.Online })
	b2.mu.Lock()
	b2.found = map[string]*foundPeer{} // B only knows A's old address
	b2.mu.Unlock()
	// A2 reaches B first, so B learns A2's new address from that connection.
	if err := a2.connect(b2.id.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "B learned A2's address", func() bool { return b2.addrsFor(a2.id.ID)[0] == a2.addr() })
	if _, err := b2.sendFile(a2.id.ID, "back.txt", 1, strings.NewReader("k")); err != nil {
		t.Fatal(err)
	}
}

func TestUnpair(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	pair(t, a, b)
	a.connect(b.id.ID)
	waitFor(t, "connected", func() bool { return b.connected(a.id.ID) })
	a.unpair(b.id.ID)
	if a.isPaired(b.id.ID) {
		t.Fatal("still paired here")
	}
	waitFor(t, "B forgot A", func() bool { return !b.isPaired(a.id.ID) && !b.connected(a.id.ID) })
	if err := b.connect(a.id.ID); err == nil {
		t.Fatal("connect after unpair")
	}
	ctx := context.Background()
	if err := b.call(ctx, a.id.ID, "POST", "/p2p/session", nil, nil); statusOf(err) != 403 {
		t.Fatalf("session after unpair: %v", err)
	}
	if notes := b.view()["notices"].([]notice); len(notes) == 0 || !strings.Contains(notes[0].Text, "removed the pairing") {
		t.Fatalf("no notice: %v", notes)
	}
	pair(t, b, a) // fresh approval works, either direction
}

func TestUnpairWhileOtherOffline(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	pair(t, a, b)
	b.close()
	a.unpair(b.id.ID)
	b2 := b.restart(t)
	if !b2.isPaired(a.id.ID) {
		t.Fatal("B should still think it's paired")
	}
	// B tries to reconnect: A refuses, and B drops the stale pairing.
	if err := b2.connect(a.id.ID); err == nil || !strings.Contains(err.Error(), "new pair request") {
		t.Fatalf("connect: %v", err)
	}
	if b2.isPaired(a.id.ID) {
		t.Fatal("stale pairing kept")
	}
	// The saved file agrees.
	b3 := b2.restart(t)
	if b3.isPaired(a.id.ID) {
		t.Fatal("stale pairing came back after restart")
	}
}

func TestOfflineDetection(t *testing.T) {
	a, b := fresh(t, "A"), fresh(t, "B")
	see(t, a, b)
	b.close()
	waitFor(t, "unpaired device disappears", func() bool { return a.device(b.id.ID) == nil })

	c, d := fresh(t, "C"), fresh(t, "D")
	pair(t, c, d)
	c.connect(d.id.ID)
	waitFor(t, "connected", func() bool { return c.connected(d.id.ID) })
	d.close() // tells C the session ended
	waitFor(t, "paired device shown offline", func() bool { return c.device(d.id.ID).Status == "Offline" })
}

func TestIdentityStorage(t *testing.T) {
	ks := fileKeyStore{path: filepath.Join(t.TempDir(), "k", "device-key.der")}
	i1, err := loadIdentity(ks)
	if err != nil {
		t.Fatal(err)
	}
	i2, err := loadIdentity(ks)
	if err != nil || i1.ID != i2.ID {
		t.Fatal("identity changed between loads")
	}
	if fi, _ := os.Stat(ks.path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v", fi.Mode().Perm())
	}
	// A broken store must not silently mint a new identity.
	if _, err := loadIdentity(brokenStore{}); err == nil {
		t.Fatal("expected an error")
	}
}

type brokenStore struct{}

func (brokenStore) Load() ([]byte, error) { return nil, fmt.Errorf("access denied") }
func (brokenStore) Save([]byte) error     { return nil }

func TestPairCodeBinding(t *testing.T) {
	ni, nr := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	base := pairCode("i", "r", "q", ni, nr)
	for _, other := range []string{pairCode("x", "r", "q", ni, nr), pairCode("i", "x", "q", ni, nr), pairCode("i", "r", "x", ni, nr), pairCode("r", "i", "q", ni, nr)} {
		if other == base {
			t.Fatal("code doesn't depend on every input")
		}
	}
}
