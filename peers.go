package main

// Computer-to-computer pairing (Mac <-> Windows, Mac <-> Mac, PC <-> PC).
//
// Every install has a device key (identity.go). Apps find each other with
// mDNS/DNS-SD (discovery.go) and talk only over mutual TLS on their own port,
// separate from the plain-HTTP port phones use. A peer is identified by the
// fingerprint of the key it proves it holds in the TLS handshake, never by its
// name or address, and is untrusted until paired.
//
// Pairing (initiator I, responder R, both over the same mutual-TLS identities):
//
//	I -> R  POST /p2p/pair           {req, name, os, commit = SHA256(req|nI)}
//	R -> I                           {nR}
//	I -> R  POST /p2p/pair/req/reveal {nI}         R checks the commitment
//	both show code = SHA256(idI|idR|req|nI|nR) as 6 digits
//	R's user checks the code and clicks Accept     (or Decline)
//	I polls GET /p2p/pair/req -> "accepted"; I's user confirms the same code
//	I -> R  POST /p2p/pair/req/confirm             both save the other's ID
//
// The commitment stops a man in the middle from choosing keys or nonces that
// make the two codes match. Approval is bound to the request ID, the peer's
// key fingerprint (checked on every call) and the code; requests are single
// use and expire, so an old or replayed request cannot create trust.
//
// After pairing, either side can open a session (POST /p2p/session); both
// then exchange heartbeats and show "Connected" while they keep arriving.
// Files are sent over that connection with POST /p2p/upload.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Timings (variables so tests can shorten them).
var (
	pairTimeout    = 2 * time.Minute  // to accept a request
	confirmTimeout = 60 * time.Second // for the sender to confirm after acceptance
	heartbeatEvery = 4 * time.Second
	sessionTimeout = 13 * time.Second // no heartbeat for this long: not connected
	probeEvery     = 6 * time.Second  // how often discovered devices are checked
	pollEvery      = time.Second      // sender polling the request state
	keepEnded      = 60 * time.Second // finished requests stay visible this long
)

const maxIncoming = 8 // pending pair requests at once (spam guard)

type pairedPeer struct {
	ID     string   `json:"id"` // SHA-256 of the peer's public key
	Name   string   `json:"name"`
	OS     string   `json:"os"`
	Addrs  []string `json:"addrs"` // last known host:port, best first
	Paired int64    `json:"paired"`
}

// foundPeer is a device seen on the network whose TLS identity matched.
type foundPeer struct {
	ID, Name, OS string
	Addrs        []string
	Seen         time.Time
	fails        int
}

type session struct {
	lastOK time.Time
	cancel context.CancelFunc
}

type pairReq struct {
	ID       string
	Peer     string // device ID of the other side, verified by TLS
	Name, OS string
	Outgoing bool
	State    string
	Code     string
	Err      string
	Created  time.Time
	Expires  time.Time
	Ended    time.Time

	na, nb, commit []byte
	ctx            context.Context
	cancel         context.CancelFunc
	confirm        chan struct{}
}

func (r *pairReq) active() bool {
	switch r.State {
	case "sending", "waiting", "new", "pending", "accepted":
		return true
	}
	return false
}

type notice struct {
	N    int    `json:"n"`
	Text string `json:"text"`
}

type p2p struct {
	a        *app
	id       *identity
	name     string
	osName   string
	port     int
	srv      *http.Server
	mdns     bool
	done     chan struct{}
	discDone chan struct{} // closed when discovery has stopped

	mu         sync.Mutex
	paired     map[string]*pairedPeer
	found      map[string]*foundPeer
	verifying  map[string]bool
	sessions   map[string]*session
	reqs       map[string]*pairReq
	notices    []notice
	noticeN    int
	discState  string // searching, ready, unavailable
	discErr    string
	refreshCh  chan struct{}
	transports map[string]*http.Transport
}

// startP2P loads the device key, listens for peers on port (or any free port)
// and, with mdns, advertises and browses the local network.
func startP2P(a *app, ks keyStore, port int, mdns bool) (*p2p, error) {
	id, err := loadIdentity(ks)
	if err != nil {
		return nil, fmt.Errorf("cannot load this device's key: %w", err)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		if ln, err = net.Listen("tcp", "0.0.0.0:0"); err != nil {
			return nil, err
		}
	}
	p := &p2p{
		a: a, id: id, name: displayName(), osName: runtime.GOOS, mdns: mdns,
		port:      ln.Addr().(*net.TCPAddr).Port,
		done:      make(chan struct{}),
		paired:    map[string]*pairedPeer{},
		found:     map[string]*foundPeer{},
		verifying: map[string]bool{},
		sessions:  map[string]*session{},
		reqs:      map[string]*pairReq{},
		refreshCh: make(chan struct{}, 1),
		discState: "ready", transports: map[string]*http.Transport{},
	}
	a.mu.Lock()
	for _, pp := range a.peers {
		c := pp
		p.paired[c.ID] = &c
	}
	a.mu.Unlock()

	p.srv = &http.Server{
		Handler:           p.routes(),
		ReadHeaderTimeout: 15 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0), // TLS probes from other software
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{id.Cert},
			ClientAuth:   tls.RequireAnyClientCert, // identity checked by fingerprint
			MinVersion:   tls.VersionTLS13,
		},
	}
	go p.srv.ServeTLS(ln, "", "")
	go p.probeLoop()
	p.discDone = make(chan struct{})
	if mdns {
		p.discState = "searching"
		go func() { defer close(p.discDone); p.runDiscovery() }()
	} else {
		close(p.discDone)
	}
	log.Printf("Device ID %s, pairing port %d", id.ID[:16], p.port)
	return p, nil
}

func (p *p2p) close() {
	select {
	case <-p.done:
		return
	default:
	}
	close(p.done)
	// Tell connected computers we're going, so they show it offline at once.
	p.mu.Lock()
	var open []string
	for id := range p.sessions {
		open = append(open, id)
	}
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, id := range open {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
			defer cancel()
			p.call(ctx, id, "POST", "/p2p/session/close?leaving=1", nil, nil)
		}(id)
	}
	wg.Wait()
	select { // mDNS goodbye
	case <-p.discDone:
	case <-time.After(time.Second):
	}
	p.srv.Close()
	p.mu.Lock()
	for _, s := range p.sessions {
		s.cancel()
	}
	for _, r := range p.reqs {
		if r.cancel != nil {
			r.cancel()
		}
	}
	for _, t := range p.transports {
		t.CloseIdleConnections()
	}
	p.mu.Unlock()
}

// displayName is the name other computers see: the Mac's Computer Name, or
// the Windows PC name.
func displayName() string {
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("scutil", "--get", "ComputerName").Output(); err == nil {
			if n := strings.TrimSpace(string(out)); n != "" {
				return cleanName(n, "Mac")
			}
		}
	}
	return cleanName(pcName(), "PC")
}

func cleanName(s, def string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if !utf8.ValidString(s) || s == "" {
		return def
	}
	if utf8.RuneCountInString(s) > 60 {
		s = string([]rune(s)[:60])
	}
	return s
}

func cleanOS(s string) string {
	switch s {
	case "darwin", "windows", "linux":
		return s
	}
	return "unknown"
}

func shortID(id string) string {
	if len(id) < 8 {
		return id
	}
	return strings.ToUpper(id[:4] + "-" + id[4:8])
}

func (p *p2p) notify(format string, args ...any) {
	p.noticeN++
	p.notices = append(p.notices, notice{p.noticeN, fmt.Sprintf(format, args...)})
	if len(p.notices) > 20 {
		p.notices = p.notices[len(p.notices)-20:]
	}
}

// savePairedLocked writes the paired list to the settings file. p.mu is held;
// a.mu is always taken after p.mu, never the other way round.
func (p *p2p) savePairedLocked() {
	list := make([]pairedPeer, 0, len(p.paired))
	for _, pp := range p.paired {
		list = append(list, *pp)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Paired < list[j].Paired })
	p.a.mu.Lock()
	p.a.peers = list
	err := p.a.persist()
	p.a.mu.Unlock()
	if err != nil {
		log.Printf("Could not save paired devices: %v", err)
	}
}

func mergeAddrs(first []string, rest []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, l := range [][]string{first, rest} {
		for _, a := range l {
			if a != "" && !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	if len(out) > 6 {
		out = out[:6]
	}
	return out
}

// ---------- outbound calls ----------

type peerErr struct {
	Status int
	Msg    string
}

func (e *peerErr) Error() string { return e.Msg }

func statusOf(err error) int {
	var pe *peerErr
	if errors.As(err, &pe) {
		return pe.Status
	}
	return 0
}

var errIdentity = errors.New("that device's identity did not match")

// transport returns a mutual-TLS transport that only accepts a server whose
// key fingerprint is wantID.
func (p *p2p) transport(wantID string) *http.Transport {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t, ok := p.transports[wantID]; ok {
		return t
	}
	t := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSHandshakeTimeout: 4 * time.Second,
		IdleConnTimeout:     30 * time.Second,
		ForceAttemptHTTP2:   false,
		TLSClientConfig: &tls.Config{
			Certificates:       []tls.Certificate{p.id.Cert},
			InsecureSkipVerify: true, // no CA: VerifyConnection checks the fingerprint instead
			MinVersion:         tls.VersionTLS13,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 || certID(cs.PeerCertificates[0]) != wantID {
					return errIdentity
				}
				return nil
			},
		},
	}
	p.transports[wantID] = t
	return t
}

func (p *p2p) addrsFor(id string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var a, b []string
	if f := p.found[id]; f != nil {
		a = f.Addrs
	}
	if pp := p.paired[id]; pp != nil {
		b = pp.Addrs
	}
	return mergeAddrs(a, b)
}

// callAddr makes one request to the peer at addr.
func (p *p2p) callAddr(ctx context.Context, id, addr, method, path string, body io.Reader, hdr http.Header, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "https://"+addr+path, body)
	if err != nil {
		return err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	req.Header.Set("X-WT-Port", strconv.Itoa(p.port))
	req.Header.Set("X-WT-Name", url.QueryEscape(p.name))
	req.Header.Set("X-WT-OS", p.osName)
	resp, err := (&http.Client{Transport: p.transport(id)}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return &peerErr{resp.StatusCode, e.Error}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// call sends a JSON request to a peer, trying its known addresses in turn.
func (p *p2p) call(ctx context.Context, id, method, path string, in, out any) error {
	addrs := p.addrsFor(id)
	if len(addrs) == 0 {
		return errors.New("no known address")
	}
	var b []byte
	if in != nil {
		b, _ = json.Marshal(in)
	}
	var last error
	for i, addr := range addrs {
		err := p.callAddr(ctx, id, addr, method, path, bytes.NewReader(b), http.Header{"Content-Type": {"application/json"}}, out)
		if err == nil || statusOf(err) != 0 {
			if i > 0 {
				p.promote(id, addr)
			}
			return err
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return last
}

func (p *p2p) promote(id, addr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if f := p.found[id]; f != nil {
		f.Addrs = mergeAddrs([]string{addr}, f.Addrs)
	}
	if pp := p.paired[id]; pp != nil && (len(pp.Addrs) == 0 || pp.Addrs[0] != addr) {
		pp.Addrs = mergeAddrs([]string{addr}, pp.Addrs)
		p.savePairedLocked()
	}
}

type helloResp struct {
	App     string `json:"app"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	OS      string `json:"os"`
	Version string `json:"version"`
	Paired  bool   `json:"paired"`
}

// hello checks that a device answers at addr with the expected identity.
func (p *p2p) hello(id, addr string) (helloResp, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var h helloResp
	err := p.callAddr(ctx, id, addr, "GET", "/p2p/hello", nil, nil, &h)
	if err == nil && (h.App != appSignature || h.ID != id) {
		err = errIdentity
	}
	return h, err
}

// ---------- found devices ----------

// candidate is called for a device advertised on the network or one that
// contacted us. It is listed only after its TLS identity is verified.
func (p *p2p) candidate(id string, addrs []string) {
	if len(id) != 64 || id == p.id.ID || len(addrs) == 0 {
		return
	}
	p.mu.Lock()
	if f := p.found[id]; f != nil {
		f.Addrs = mergeAddrs(f.Addrs, addrs)
		p.mu.Unlock()
		return
	}
	if p.verifying[id] {
		p.mu.Unlock()
		return
	}
	p.verifying[id] = true
	p.mu.Unlock()
	go func() {
		defer func() { p.mu.Lock(); delete(p.verifying, id); p.mu.Unlock() }()
		for _, addr := range addrs {
			if h, err := p.hello(id, addr); err == nil {
				p.markFound(id, addr, addrs, h)
				return
			}
		}
	}()
}

func (p *p2p) markFound(id, addr string, addrs []string, h helloResp) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name, osName := cleanName(h.Name, "Computer"), cleanOS(h.OS)
	f := p.found[id]
	if f == nil {
		f = &foundPeer{ID: id}
		p.found[id] = f
	}
	f.Name, f.OS, f.Seen, f.fails = name, osName, time.Now(), 0
	f.Addrs = mergeAddrs([]string{addr}, mergeAddrs(f.Addrs, addrs))
	if pp := p.paired[id]; pp != nil {
		changed := pp.Name != name || pp.OS != osName || len(pp.Addrs) == 0 || pp.Addrs[0] != addr
		pp.Name, pp.OS = name, osName
		pp.Addrs = mergeAddrs([]string{addr}, pp.Addrs)
		if changed {
			p.savePairedLocked()
		}
	}
}

// probeLoop re-checks every listed device (and paired devices not currently
// listed), so devices that go away disappear and returning ones reappear.
func (p *p2p) probeLoop() {
	t := time.NewTicker(probeEvery)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
		}
		p.probeAll()
	}
}

func (p *p2p) probeAll() {
	type job struct {
		id    string
		addrs []string
		found bool
	}
	var jobs []job
	p.mu.Lock()
	p.expireLocked(time.Now())
	for id, f := range p.found {
		jobs = append(jobs, job{id, append([]string(nil), f.Addrs...), true})
	}
	for id, pp := range p.paired {
		if p.found[id] == nil && !p.verifying[id] {
			jobs = append(jobs, job{id, append([]string(nil), pp.Addrs...), false})
		}
	}
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			for _, addr := range j.addrs {
				if h, err := p.hello(j.id, addr); err == nil {
					p.markFound(j.id, addr, j.addrs, h)
					return
				}
			}
			if j.found {
				p.mu.Lock()
				if f := p.found[j.id]; f != nil {
					f.fails++
					if f.fails >= 2 && !p.connectedLocked(j.id) {
						delete(p.found, j.id) // gone offline
					}
				}
				p.mu.Unlock()
			}
		}(j)
	}
	wg.Wait()
}

func (p *p2p) refresh() {
	select {
	case p.refreshCh <- struct{}{}:
	default:
	}
	go p.probeAll()
}

// ---------- server ----------

func (p *p2p) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /p2p/hello", p.peer(p.handleHello))
	mux.HandleFunc("POST /p2p/pair", p.peer(p.handlePairRequest))
	mux.HandleFunc("POST /p2p/pair/{req}/reveal", p.peer(p.handleReveal))
	mux.HandleFunc("GET /p2p/pair/{req}", p.peer(p.handlePairState))
	mux.HandleFunc("POST /p2p/pair/{req}/cancel", p.peer(p.handlePairCancel))
	mux.HandleFunc("POST /p2p/pair/{req}/confirm", p.peer(p.handlePairConfirm))
	mux.HandleFunc("POST /p2p/session", p.peer(p.paired_(p.handleSessionOpen)))
	mux.HandleFunc("POST /p2p/heartbeat", p.peer(p.paired_(p.handleHeartbeat)))
	mux.HandleFunc("POST /p2p/session/close", p.peer(p.paired_(p.handleSessionClose)))
	mux.HandleFunc("POST /p2p/unpair", p.peer(p.paired_(p.handleUnpaired)))
	mux.HandleFunc("POST /p2p/upload", p.peer(p.paired_(p.handlePeerUpload)))
	return mux
}

type peerHandler func(w http.ResponseWriter, r *http.Request, caller string)

// peer identifies the caller by its TLS key and notes where it can be reached.
func (p *p2p) peer(h peerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			jsonErr(w, http.StatusUnauthorized, "client certificate required")
			return
		}
		caller := certID(r.TLS.PeerCertificates[0])
		if caller == p.id.ID {
			jsonErr(w, http.StatusBadRequest, "that is this device")
			return
		}
		if port, err := strconv.Atoi(r.Header.Get("X-WT-Port")); err == nil && port > 0 && port < 65536 {
			ip := remoteIP(r)
			if parsed := net.ParseIP(ip); parsed != nil && parsed.To4() == nil {
				ip = "[" + ip + "]"
			}
			p.candidate(caller, []string{fmt.Sprintf("%s:%d", ip, port)})
		}
		h(w, r, caller)
	}
}

func (p *p2p) isPaired(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.paired[id] != nil
}

// paired_ only lets paired devices through. A removed device gets 403 and
// must send a new pair request.
func (p *p2p) paired_(h peerHandler) peerHandler {
	return func(w http.ResponseWriter, r *http.Request, caller string) {
		if !p.isPaired(caller) {
			jsonErr(w, http.StatusForbidden, "not paired")
			return
		}
		h(w, r, caller)
	}
}

func (p *p2p) handleHello(w http.ResponseWriter, r *http.Request, caller string) {
	writeJSON(w, helloResp{App: appSignature, ID: p.id.ID, Name: p.name, OS: p.osName, Version: appVersion, Paired: p.isPaired(caller)})
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(v)
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func commitment(req string, n []byte) []byte {
	h := sha256.Sum256(append([]byte("wifitransfer-commit-v1|"+req+"|"), n...))
	return h[:]
}

// pairCode is the 6-digit code both screens show.
func pairCode(initiator, responder, req string, ni, nr []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "wifitransfer-pair-v1|%s|%s|%s|", initiator, responder, req)
	h.Write(ni)
	h.Write([]byte("|"))
	h.Write(nr)
	sum := h.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[:4])%1000000)
}

func (p *p2p) endLocked(r *pairReq, state, msg string) {
	if !r.active() {
		return
	}
	r.State, r.Err, r.Ended = state, msg, time.Now()
	if r.cancel != nil {
		r.cancel()
	}
}

// expireLocked times out requests and forgets old finished ones.
func (p *p2p) expireLocked(now time.Time) {
	for id, r := range p.reqs {
		if r.active() && now.After(r.Expires) {
			p.endLocked(r, "expired", "")
		}
		if !r.active() && now.Sub(r.Ended) > keepEnded {
			delete(p.reqs, id)
		}
	}
}

func (p *p2p) activeOutgoingLocked(peer string) *pairReq {
	for _, r := range p.reqs {
		if r.Outgoing && r.Peer == peer && r.active() {
			return r
		}
	}
	return nil
}

func (p *p2p) activeIncomingLocked(peer string) *pairReq {
	for _, r := range p.reqs {
		if !r.Outgoing && r.Peer == peer && r.active() {
			return r
		}
	}
	return nil
}

func (p *p2p) handlePairRequest(w http.ResponseWriter, r *http.Request, caller string) {
	var body struct{ Req, Name, OS, Commit string }
	if err := readJSON(r, &body); err != nil || !isHex(body.Req, 32) || !isHex(body.Commit, 64) {
		jsonErr(w, http.StatusBadRequest, "bad pair request")
		return
	}
	commit, _ := hex.DecodeString(body.Commit)
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.expireLocked(now)
	if old := p.reqs[body.Req]; old != nil {
		// A retry of the same request is answered the same way; anything else
		// reusing an ID is refused.
		if !old.Outgoing && old.Peer == caller && old.State == "new" && subtle.ConstantTimeCompare(old.commit, commit) == 1 {
			writeJSON(w, map[string]string{"nb": hex.EncodeToString(old.nb)})
			return
		}
		jsonErr(w, http.StatusConflict, "request ID already used")
		return
	}
	// Both users sent a request to each other at the same time: the request
	// from the device with the lower ID wins on both sides.
	if out := p.activeOutgoingLocked(caller); out != nil {
		if p.id.ID < caller {
			jsonErr(w, http.StatusConflict, "crossed")
			return
		}
		p.endLocked(out, "crossed", "")
		p.cancelRemote(out) // in case the other side already registered ours
	}
	if old := p.activeIncomingLocked(caller); old != nil {
		p.endLocked(old, "cancelled", "replaced by a newer request") // duplicate request
	}
	n := 0
	for _, q := range p.reqs {
		if !q.Outgoing && q.active() {
			n++
		}
	}
	if n >= maxIncoming {
		jsonErr(w, http.StatusTooManyRequests, "too many pair requests")
		return
	}
	nb := make([]byte, 32)
	rand.Read(nb)
	p.reqs[body.Req] = &pairReq{
		ID: body.Req, Peer: caller, Name: cleanName(body.Name, "Computer"), OS: cleanOS(body.OS),
		State: "new", Created: now, Expires: now.Add(pairTimeout), nb: nb, commit: commit,
	}
	writeJSON(w, map[string]string{"nb": hex.EncodeToString(nb)})
}

// reqFor finds the request `id` that belongs to caller (404 otherwise, so one
// device can't see or act on another device's request).
func (p *p2p) reqForLocked(id, caller string, outgoing bool) *pairReq {
	r := p.reqs[id]
	if r == nil || r.Peer != caller || r.Outgoing != outgoing {
		return nil
	}
	return r
}

func (p *p2p) handleReveal(w http.ResponseWriter, r *http.Request, caller string) {
	var body struct{ NA string }
	if err := readJSON(r, &body); err != nil || !isHex(body.NA, 64) {
		jsonErr(w, http.StatusBadRequest, "bad reveal")
		return
	}
	na, _ := hex.DecodeString(body.NA)
	p.mu.Lock()
	p.expireLocked(time.Now())
	q := p.reqForLocked(r.PathValue("req"), caller, false)
	if q == nil || q.State != "new" {
		p.mu.Unlock()
		jsonErr(w, http.StatusNotFound, "no such request")
		return
	}
	if subtle.ConstantTimeCompare(commitment(q.ID, na), q.commit) != 1 {
		p.endLocked(q, "failed", "commitment mismatch")
		p.mu.Unlock()
		jsonErr(w, http.StatusBadRequest, "commitment mismatch")
		return
	}
	q.na = na
	q.Code = pairCode(caller, p.id.ID, q.ID, na, q.nb)
	q.State = "pending"
	p.mu.Unlock()
	flashWindow()
	writeJSON(w, map[string]bool{"ok": true})
}

func (p *p2p) handlePairState(w http.ResponseWriter, r *http.Request, caller string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expireLocked(time.Now())
	q := p.reqForLocked(r.PathValue("req"), caller, false)
	if q == nil {
		jsonErr(w, http.StatusNotFound, "no such request")
		return
	}
	writeJSON(w, map[string]string{"state": q.State})
}

func (p *p2p) handlePairCancel(w http.ResponseWriter, r *http.Request, caller string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if q := p.reqForLocked(r.PathValue("req"), caller, false); q != nil {
		p.endLocked(q, "cancelled", "")
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (p *p2p) handlePairConfirm(w http.ResponseWriter, r *http.Request, caller string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expireLocked(time.Now())
	q := p.reqForLocked(r.PathValue("req"), caller, false)
	switch {
	case q == nil:
		jsonErr(w, http.StatusNotFound, "no such request")
		return
	case q.State == "expired":
		jsonErr(w, http.StatusGone, "expired")
		return
	case q.State != "accepted":
		jsonErr(w, http.StatusConflict, "not accepted")
		return
	}
	p.addPairedLocked(caller, q.Name, q.OS)
	q.State, q.Ended = "paired", time.Now()
	writeJSON(w, map[string]bool{"ok": true})
}

func (p *p2p) addPairedLocked(id, name, osName string) {
	var addrs []string
	if f := p.found[id]; f != nil {
		addrs = f.Addrs
		name, osName = f.Name, f.OS
	}
	if old := p.paired[id]; old != nil {
		addrs = mergeAddrs(addrs, old.Addrs)
	}
	p.paired[id] = &pairedPeer{ID: id, Name: name, OS: osName, Addrs: addrs, Paired: time.Now().UnixMilli()}
	p.savePairedLocked()
}

// ---------- sessions ----------

func (p *p2p) connectedLocked(id string) bool {
	s := p.sessions[id]
	return s != nil && time.Since(s.lastOK) < sessionTimeout
}

func (p *p2p) connected(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.connectedLocked(id)
}

// startSessionLocked records a live session and keeps it alive with heartbeats.
func (p *p2p) startSessionLocked(id string) {
	if s := p.sessions[id]; s != nil {
		s.lastOK = time.Now()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{lastOK: time.Now(), cancel: cancel}
	p.sessions[id] = s
	go p.heartbeat(ctx, id, s)
}

func (p *p2p) endSessionLocked(id string) {
	if s := p.sessions[id]; s != nil {
		s.cancel()
		delete(p.sessions, id)
	}
}

func (p *p2p) heartbeat(ctx context.Context, id string, s *session) {
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.done:
			return
		case <-t.C:
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := p.call(cctx, id, "POST", "/p2p/heartbeat", nil, nil)
		cancel()
		p.mu.Lock()
		if p.sessions[id] != s {
			p.mu.Unlock()
			return
		}
		switch {
		case err == nil:
			s.lastOK = time.Now()
		case statusOf(err) == http.StatusForbidden:
			p.forgetLocked(id, "%s removed the pairing with this computer.")
		case statusOf(err) == http.StatusGone || time.Since(s.lastOK) > sessionTimeout:
			p.endSessionLocked(id) // the other side closed it, or it's gone
		}
		alive := p.sessions[id] == s
		p.mu.Unlock()
		if !alive {
			return
		}
	}
}

// forgetLocked drops a pairing that the other side no longer has.
func (p *p2p) forgetLocked(id, msg string) {
	pp := p.paired[id]
	if pp == nil {
		return
	}
	p.endSessionLocked(id)
	delete(p.paired, id)
	p.savePairedLocked()
	p.notify(msg, pp.Name)
}

func (p *p2p) handleSessionOpen(w http.ResponseWriter, r *http.Request, caller string) {
	p.mu.Lock()
	p.startSessionLocked(caller)
	p.mu.Unlock()
	writeJSON(w, map[string]bool{"ok": true})
}

func (p *p2p) handleHeartbeat(w http.ResponseWriter, r *http.Request, caller string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[caller]
	if s == nil {
		jsonErr(w, http.StatusGone, "no session")
		return
	}
	s.lastOK = time.Now()
	writeJSON(w, map[string]bool{"ok": true})
}

func (p *p2p) handleSessionClose(w http.ResponseWriter, r *http.Request, caller string) {
	p.mu.Lock()
	p.endSessionLocked(caller)
	if r.URL.Query().Get("leaving") != "" {
		delete(p.found, caller) // its app is quitting
	}
	p.mu.Unlock()
	writeJSON(w, map[string]bool{"ok": true})
}

func (p *p2p) handleUnpaired(w http.ResponseWriter, r *http.Request, caller string) {
	p.mu.Lock()
	p.forgetLocked(caller, "%s removed the pairing with this computer.")
	p.mu.Unlock()
	writeJSON(w, map[string]bool{"ok": true})
}

// handlePeerUpload receives one file from a connected, paired computer into
// the shared folder, with the same progress tracking as phone uploads.
func (p *p2p) handlePeerUpload(w http.ResponseWriter, r *http.Request, caller string) {
	p.mu.Lock()
	ok := p.connectedLocked(caller) && p.paired[caller] != nil
	name := ""
	if ok {
		name = p.paired[caller].Name
		p.sessions[caller].lastOK = time.Now()
	}
	p.mu.Unlock()
	if !ok {
		jsonErr(w, http.StatusGone, "no session")
		return
	}
	fname := r.URL.Query().Get("name")
	size, _ := strconv.ParseInt(r.Header.Get("X-File-Size"), 10, 64)
	t := transfersNow.start(safeName(fname), "in", name, remoteIP(r), size)
	saved, err := p.a.saveStream(fname, countingReader{r.Body, t})
	if err == nil {
		transfersNow.rename(t, saved)
	}
	transfersNow.finish(t, err == nil)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "could not save file: "+err.Error())
		return
	}
	log.Printf("Received %s from %s", saved, name)
	flashWindow()
	writeJSON(w, map[string]string{"saved": saved})
}

// ---------- local actions (from this computer's window) ----------

var errNotFound = errors.New("That device isn't available. Refresh and try again.")

// startPair sends a pair request to a discovered device. It returns the
// request ID, or the ID of a request that device already sent us.
func (p *p2p) startPair(peer string) (req string, incoming bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expireLocked(time.Now())
	f := p.found[peer]
	if f == nil {
		return "", false, errNotFound
	}
	if in := p.activeIncomingLocked(peer); in != nil && in.State != "new" {
		return in.ID, true, nil
	}
	if out := p.activeOutgoingLocked(peer); out != nil {
		return out.ID, false, nil // already sent: don't send twice
	}
	na := make([]byte, 32)
	rand.Read(na)
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	r := &pairReq{
		ID: randHex(16), Peer: peer, Name: f.Name, OS: f.OS, Outgoing: true, State: "sending",
		Created: now, Expires: now.Add(pairTimeout), na: na, ctx: ctx, cancel: cancel,
		confirm: make(chan struct{}, 1),
	}
	r.commit = commitment(r.ID, na)
	p.reqs[r.ID] = r
	go p.runOutgoing(r)
	return r.ID, false, nil
}

func (p *p2p) finish(r *pairReq, state, msg string) {
	p.mu.Lock()
	p.endLocked(r, state, msg)
	p.mu.Unlock()
}

func (p *p2p) runOutgoing(r *pairReq) {
	call := func(method, path string, in, out any) error {
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		defer cancel()
		return p.call(ctx, r.Peer, method, path, in, out)
	}
	var resp struct{ NB string }
	err := call("POST", "/p2p/pair", map[string]string{
		"req": r.ID, "name": p.name, "os": p.osName, "commit": hex.EncodeToString(r.commit),
	}, &resp)
	if err != nil {
		switch {
		case r.ctx.Err() != nil:
		case statusOf(err) == http.StatusConflict && err.Error() == "crossed":
			p.finish(r, "crossed", "")
		case statusOf(err) == http.StatusTooManyRequests:
			p.finish(r, "failed", r.Name+" has too many pair requests waiting. Try again later.")
		default:
			p.finish(r, "failed", "Couldn't reach "+r.Name+".")
		}
		return
	}
	nb, derr := hex.DecodeString(resp.NB)
	if derr != nil || len(nb) != 32 {
		p.finish(r, "failed", "Unexpected answer from "+r.Name+".")
		return
	}
	if err := call("POST", "/p2p/pair/"+r.ID+"/reveal", map[string]string{"na": hex.EncodeToString(r.na)}, nil); err != nil {
		if r.ctx.Err() == nil {
			p.finish(r, "failed", "Couldn't reach "+r.Name+".")
		}
		return
	}
	p.mu.Lock()
	r.nb = nb
	r.Code = pairCode(p.id.ID, r.Peer, r.ID, r.na, nb)
	if r.State == "sending" {
		r.State = "waiting"
	}
	p.mu.Unlock()

	// Wait for the other user to accept or decline.
	lastOK := time.Now()
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for accepted := false; !accepted; {
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
		}
		var st struct{ State string }
		err := call("GET", "/p2p/pair/"+r.ID, nil, &st)
		if r.ctx.Err() != nil {
			return
		}
		switch {
		case err == nil:
			lastOK = time.Now()
			switch st.State {
			case "accepted":
				accepted = true
			case "declined", "cancelled", "expired":
				p.finish(r, st.State, "")
				return
			case "pending", "new":
			default:
				p.finish(r, "failed", "The request was not completed.")
				return
			}
		case statusOf(err) == http.StatusNotFound:
			p.finish(r, "expired", "")
			return
		case time.Since(lastOK) > 15*time.Second:
			p.finish(r, "failed", "Lost contact with "+r.Name+".")
			return
		}
		p.mu.Lock()
		expired := time.Now().After(r.Expires)
		p.mu.Unlock()
		if expired {
			p.finish(r, "expired", "")
			p.cancelRemote(r)
			return
		}
	}

	p.mu.Lock()
	if r.State == "waiting" {
		r.State = "accepted"
		r.Expires = time.Now().Add(confirmTimeout)
	}
	wait := time.Until(r.Expires)
	p.mu.Unlock()
	// This user confirms that both screens show the same code.
	select {
	case <-r.ctx.Done():
		return
	case <-time.After(wait):
		p.finish(r, "expired", "")
		p.cancelRemote(r)
		return
	case <-r.confirm:
	}
	if err := call("POST", "/p2p/pair/"+r.ID+"/confirm", nil, nil); err != nil {
		if r.ctx.Err() == nil {
			if statusOf(err) == http.StatusGone {
				p.finish(r, "expired", "")
			} else {
				p.finish(r, "failed", "Couldn't finish pairing with "+r.Name+".")
			}
		}
		return
	}
	p.mu.Lock()
	if r.active() {
		p.addPairedLocked(r.Peer, r.Name, r.OS)
		r.State, r.Ended = "paired", time.Now()
	}
	p.mu.Unlock()
}

func (p *p2p) cancelRemote(r *pairReq) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		p.call(ctx, r.Peer, "POST", "/p2p/pair/"+r.ID+"/cancel", nil, nil)
	}()
}

// pairAction handles Accept/Decline (incoming) and Confirm/Cancel (outgoing).
func (p *p2p) pairAction(req, action string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expireLocked(time.Now())
	r := p.reqs[req]
	if r == nil {
		return errors.New("That request is no longer open.")
	}
	if !r.active() {
		return fmt.Errorf("That request has already ended (%s).", r.State)
	}
	switch {
	case !r.Outgoing && action == "accept":
		if r.State != "pending" {
			return errors.New("That request can't be accepted now.")
		}
		r.State = "accepted"
		r.Expires = time.Now().Add(confirmTimeout)
	case !r.Outgoing && action == "decline":
		p.endLocked(r, "declined", "")
	case r.Outgoing && action == "confirm":
		if r.State != "accepted" {
			return errors.New("Wait until the other computer accepts.")
		}
		select {
		case r.confirm <- struct{}{}:
		default:
		}
	case r.Outgoing && action == "cancel":
		p.endLocked(r, "cancelled", "")
		p.cancelRemote(r)
	default:
		return errors.New("unknown action")
	}
	return nil
}

func (p *p2p) connect(id string) error {
	p.mu.Lock()
	pp := p.paired[id]
	p.mu.Unlock()
	if pp == nil {
		return errors.New("That device isn't paired.")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	err := p.call(ctx, id, "POST", "/p2p/session", nil, nil)
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case err == nil:
		p.startSessionLocked(id)
		return nil
	case statusOf(err) == http.StatusForbidden:
		p.forgetLocked(id, "%s no longer has this computer paired. Send a new pair request.")
		return fmt.Errorf("%s no longer has this computer paired. Send a new pair request.", pp.Name)
	}
	return fmt.Errorf("Couldn't connect to %s. Make sure it's on and WiFi Transfer is open.", pp.Name)
}

func (p *p2p) disconnect(id string) {
	p.mu.Lock()
	p.endSessionLocked(id)
	p.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		p.call(ctx, id, "POST", "/p2p/session/close", nil, nil)
	}()
}

// unpair removes a pairing here and tells the other computer (if reachable).
// Either way that device needs fresh approval to connect again.
func (p *p2p) unpair(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	p.call(ctx, id, "POST", "/p2p/unpair", nil, nil) // before forgetting its address
	p.mu.Lock()
	p.endSessionLocked(id)
	delete(p.paired, id)
	for _, r := range p.reqs {
		if r.Peer == id {
			p.endLocked(r, "cancelled", "")
		}
	}
	p.savePairedLocked()
	p.mu.Unlock()
}

// sendFile streams one file to a connected peer.
func (p *p2p) sendFile(id, name string, size int64, body io.Reader) (string, error) {
	p.mu.Lock()
	pp, ok := p.paired[id], p.connectedLocked(id)
	p.mu.Unlock()
	if pp == nil || !ok {
		return "", errors.New("Connect to that computer first.")
	}
	addrs := p.addrsFor(id)
	if len(addrs) == 0 {
		return "", errors.New("no address")
	}
	t := transfersNow.start(safeName(name), "out", pp.Name, "", size)
	hdr := http.Header{"Content-Type": {"application/octet-stream"}}
	if size > 0 {
		hdr.Set("X-File-Size", strconv.FormatInt(size, 10))
	}
	var out struct{ Saved string }
	// The body can be read only once, so only the best address is tried.
	err := p.callAddr(context.Background(), id, addrs[0], "POST", "/p2p/upload?name="+url.QueryEscape(name),
		countingReader{body, t}, hdr, &out)
	transfersNow.finish(t, err == nil)
	if err != nil {
		if statusOf(err) == 0 {
			return "", fmt.Errorf("Connection to %s was lost.", pp.Name)
		}
		return "", fmt.Errorf("%s: %v", pp.Name, err)
	}
	return out.Saved, nil
}

// ---------- state for the window ----------

type deviceView struct {
	ID        string `json:"id"`
	Short     string `json:"short"`
	Name      string `json:"name"`
	OS        string `json:"os"`
	Online    bool   `json:"online"`
	Paired    bool   `json:"paired"`
	Connected bool   `json:"connected"`
	Status    string `json:"status"`
	Req       string `json:"req,omitempty"`
}

type reqView struct {
	Req      string `json:"req"`
	ID       string `json:"id"`
	Short    string `json:"short"`
	Name     string `json:"name"`
	OS       string `json:"os"`
	Outgoing bool   `json:"outgoing"`
	State    string `json:"state"`
	Code     string `json:"code"`
	Error    string `json:"error,omitempty"`
	Left     int    `json:"left"` // seconds until it expires
}

func (p *p2p) view() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.expireLocked(now)
	devs := map[string]*deviceView{}
	for id, f := range p.found {
		devs[id] = &deviceView{ID: id, Name: f.Name, OS: f.OS, Online: true}
	}
	for id, pp := range p.paired {
		d := devs[id]
		if d == nil {
			d = &deviceView{ID: id, Name: pp.Name, OS: pp.OS}
			devs[id] = d
		}
		d.Paired = true
	}
	reqs := []reqView{}
	for _, r := range p.reqs {
		if r.State == "new" {
			continue // not shown until the code can be computed
		}
		left := int(time.Until(r.Expires).Seconds())
		if !r.active() || left < 0 {
			left = 0
		}
		reqs = append(reqs, reqView{r.ID, r.Peer, shortID(r.Peer), r.Name, r.OS, r.Outgoing, r.State, r.Code, r.Err, left})
		if d := devs[r.Peer]; d != nil && r.active() {
			d.Req = r.ID
		}
	}
	sort.Slice(reqs, func(i, j int) bool { return reqs[i].Req < reqs[j].Req })
	out := []deviceView{}
	for id, d := range devs {
		d.Short = shortID(id)
		d.Connected = p.connectedLocked(id)
		d.Online = d.Online || d.Connected
		switch {
		case d.Connected:
			d.Status = "Connected"
		case p.activeOutgoingLocked(id) != nil:
			d.Status = "Waiting for approval"
		case p.activeIncomingLocked(id) != nil && p.activeIncomingLocked(id).State != "new":
			d.Status = "Wants to pair"
		case d.Paired && d.Online:
			d.Status = "Paired"
		case d.Paired:
			d.Status = "Offline"
		default:
			d.Status = "Available"
		}
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Paired != out[j].Paired {
			return out[i].Paired
		}
		if !strings.EqualFold(out[i].Name, out[j].Name) {
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		}
		return out[i].ID < out[j].ID
	})
	disc := p.discState
	if disc == "searching" && len(p.found) > 0 {
		disc = "ready"
	}
	return map[string]any{
		"self":      map[string]string{"id": p.id.ID, "short": shortID(p.id.ID), "name": p.name, "os": p.osName},
		"discovery": map[string]string{"state": disc, "error": p.discErr},
		"devices":   out,
		"requests":  reqs,
		"notices":   append([]notice{}, p.notices...),
	}
}

// ---------- local API ----------

func (a *app) peerRoutes(mux *http.ServeMux) {
	h := func(f func(p *p2p, w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return a.hostOnly(func(w http.ResponseWriter, r *http.Request) {
			if a.p2p == nil {
				jsonErr(w, http.StatusServiceUnavailable, "Pairing isn't available: "+a.p2pErr)
				return
			}
			f(a.p2p, w, r)
		})
	}
	ok := func(w http.ResponseWriter, err error) {
		if err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	}
	mux.HandleFunc("GET /api/peers", a.hostOnly(func(w http.ResponseWriter, r *http.Request) {
		if a.p2p == nil {
			writeJSON(w, map[string]any{"discovery": map[string]string{"state": "unavailable", "error": a.p2pErr},
				"devices": []any{}, "requests": []any{}, "notices": []any{}})
			return
		}
		writeJSON(w, a.p2p.view())
	}))
	mux.HandleFunc("POST /api/peers/refresh", h(func(p *p2p, w http.ResponseWriter, r *http.Request) {
		p.refresh()
		ok(w, nil)
	}))
	mux.HandleFunc("POST /api/peers/{id}/pair", h(func(p *p2p, w http.ResponseWriter, r *http.Request) {
		req, incoming, err := p.startPair(r.PathValue("id"))
		if err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, map[string]any{"req": req, "incoming": incoming})
	}))
	mux.HandleFunc("POST /api/peers/{id}/connect", h(func(p *p2p, w http.ResponseWriter, r *http.Request) {
		ok(w, p.connect(r.PathValue("id")))
	}))
	mux.HandleFunc("POST /api/peers/{id}/disconnect", h(func(p *p2p, w http.ResponseWriter, r *http.Request) {
		p.disconnect(r.PathValue("id"))
		ok(w, nil)
	}))
	mux.HandleFunc("POST /api/peers/{id}/remove", h(func(p *p2p, w http.ResponseWriter, r *http.Request) {
		p.unpair(r.PathValue("id"))
		ok(w, nil)
	}))
	mux.HandleFunc("POST /api/peers/{id}/send", h(a.handleSendToPeer))
	mux.HandleFunc("POST /api/pairs/{req}/{action}", h(func(p *p2p, w http.ResponseWriter, r *http.Request) {
		ok(w, p.pairAction(r.PathValue("req"), r.PathValue("action")))
	}))
}

// handleSendToPeer takes files from this computer's window (multipart, like
// /api/upload) and streams each one to a connected paired computer.
func (a *app) handleSendToPeer(p *p2p, w http.ResponseWriter, r *http.Request) {
	mr, err := r.MultipartReader()
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "expected multipart upload")
		return
	}
	size, _ := strconv.ParseInt(r.Header.Get("X-File-Size"), 10, 64)
	var saved []string
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			jsonErr(w, http.StatusBadRequest, "upload interrupted: "+err.Error())
			return
		}
		if part.FileName() == "" {
			part.Close()
			continue
		}
		name, err := p.sendFile(r.PathValue("id"), part.FileName(), size, part)
		part.Close()
		if err != nil {
			jsonErr(w, http.StatusBadGateway, err.Error())
			return
		}
		saved = append(saved, name)
	}
	writeJSON(w, map[string]any{"saved": saved})
}
