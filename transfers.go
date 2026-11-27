package main

// Live transfer tracking, so every device can show a progress bar: the PC
// sees what phones and TVs are sending or fetching, and a phone or TV sees
// its own downloads (whose progress the page can't otherwise measure).

import (
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const keepFinished = 8 * time.Second // how long a finished transfer stays listed

type transfer struct {
	ID      string
	Name    string
	Dir     string // "in": to this PC, "out": from this PC
	Device  string // who is on the other end
	IP      string
	Size    int64 // 0 when unknown
	done    atomic.Int64
	base    atomic.Int64 // bytes already there when a resumed download started
	Started time.Time
	Ended   time.Time
	State   string // active, done, failed
}

type transferList struct {
	mu sync.Mutex
	m  map[string]*transfer
}

var transfersNow = &transferList{m: map[string]*transfer{}}

func (l *transferList) start(name, dir, device, ip string, size int64) *transfer {
	t := &transfer{ID: randHex(6), Name: name, Dir: dir, Device: device, IP: ip, Size: size, Started: time.Now(), State: "active"}
	l.mu.Lock()
	l.m[t.ID] = t
	l.mu.Unlock()
	return t
}

func (l *transferList) rename(t *transfer, name string) {
	l.mu.Lock()
	t.Name = name
	l.mu.Unlock()
}

func (l *transferList) finish(t *transfer, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.State != "active" {
		return
	}
	if !ok && t.done.Load() == 0 {
		delete(l.m, t.ID) // cancelled before anything moved (e.g. a browser's probe request)
		return
	}
	t.Ended = time.Now()
	t.State = "failed"
	if ok {
		t.State = "done"
		if t.Size == 0 || t.done.Load() > t.Size {
			t.Size = t.done.Load()
		}
	}
}

// snapshot lists current and recently finished transfers. viewerIP marks the
// ones that involve the device asking.
func (l *transferList) snapshot(viewerIP string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	out := []map[string]any{}
	for id, t := range l.m {
		if t.State != "active" && now.Sub(t.Ended) > keepFinished {
			delete(l.m, id)
			continue
		}
		done := t.done.Load()
		end := now
		if t.State != "active" {
			end = t.Ended
		}
		secs := end.Sub(t.Started).Seconds()
		var rate float64
		if secs > 0.3 {
			rate = float64(done-t.base.Load()) / secs
		}
		eta := -1.0
		if t.State == "active" && rate > 0 && t.Size > 0 {
			eta = float64(t.Size-done) / rate
		}
		out = append(out, map[string]any{
			"id": t.ID, "name": t.Name, "dir": t.Dir, "device": t.Device, "size": t.Size, "done": done,
			"state": t.State, "rate": int64(rate), "eta": int64(eta), "mine": viewerIP != "" && t.IP == viewerIP,
			"started": t.Started.UnixMilli(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["started"].(int64) < out[j]["started"].(int64) })
	return out
}

func remoteIP(r *http.Request) string {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	return ip
}

// deviceLabel names the device behind a request, e.g. "iPhone" or a paired TV's name.
func (a *app) deviceLabel(r *http.Request) string {
	if isLoopback(r) {
		return "this computer"
	}
	if tv, ok := a.tvFor(r); ok {
		return tv.Name
	}
	return deviceName(r.UserAgent())
}

func (a *app) handleTransfers(w http.ResponseWriter, r *http.Request) {
	viewer := ""
	if !isLoopback(r) {
		viewer = remoteIP(r)
	}
	if _, ok := a.tvFor(r); ok {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	writeJSON(w, transfersNow.snapshot(viewer))
}

// countingReader counts bytes read into a transfer (uploads).
type countingReader struct {
	r io.Reader
	t *transfer
}

func (c countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.t.done.Add(int64(n))
	return n, err
}

// countingWriter counts bytes written to a transfer (downloads). For a resumed
// download (HTTP 206) progress starts at the resume point.
type countingWriter struct {
	http.ResponseWriter
	t        *transfer
	status   int
	rangeEnd int64 // last byte of a 206 response
}

// complete reports whether everything the response promised was sent.
func (c *countingWriter) complete() bool {
	switch c.status {
	case http.StatusOK:
		return c.t.Size == 0 || c.t.done.Load() >= c.t.Size
	case http.StatusPartialContent:
		return c.t.done.Load() >= c.rangeEnd+1
	}
	return false
}

func (c *countingWriter) WriteHeader(code int) {
	c.status = code
	if code == http.StatusPartialContent {
		// Content-Range: bytes START-END/TOTAL
		cr := c.Header().Get("Content-Range")
		if s, ok := strings.CutPrefix(cr, "bytes "); ok {
			if dash := strings.IndexByte(s, '-'); dash > 0 {
				if start, err := strconv.ParseInt(s[:dash], 10, 64); err == nil {
					c.t.done.Store(start)
					c.t.base.Store(start)
				}
				if slash := strings.IndexByte(s, '/'); slash > dash {
					if end, err := strconv.ParseInt(s[dash+1:slash], 10, 64); err == nil {
						c.rangeEnd = end
					}
				}
			}
		}
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(p)
	c.t.done.Add(int64(n))
	return n, err
}

func (c *countingWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
