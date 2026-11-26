package main

// Support for the LG webOS TV app.
//
// webOS apps cannot write to a USB drive, but the TV's built-in web browser
// can download files to one. So the TV app pairs with this PC once (using the
// PIN) and gets a long-lived token. It lists files through the CORS-enabled
// /api/tv/* endpoints, then opens the TV browser on /tv?t=TOKEN&f=..., a page
// whose links download files with the token in the URL (the browser has no
// cookies from the app).

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type pairedTV struct {
	ID    string `json:"id"`
	Token string `json:"token"`
	Name  string `json:"name"`
	Added int64  `json:"added"`
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func pcName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "PC"
	}
	return strings.TrimSuffix(h, ".local")
}

// tvFor finds the paired TV whose token is in the ?t= query parameter.
func (a *app) tvFor(r *http.Request) (pairedTV, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tvForLocked(r)
}

func (a *app) tvForLocked(r *http.Request) (pairedTV, bool) {
	t := r.URL.Query().Get("t")
	if len(t) < 32 {
		return pairedTV{}, false
	}
	for _, tv := range a.tvs {
		if subtle.ConstantTimeCompare([]byte(tv.Token), []byte(t)) == 1 {
			return tv, true
		}
	}
	return pairedTV{}, false
}

func (a *app) tvList() []map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []map[string]any{}
	for _, tv := range a.tvs {
		out = append(out, map[string]any{"id": tv.ID, "name": tv.Name, "added": tv.Added})
	}
	return out
}

// ---------- PIN guessing guard (shared by phone login and TV pairing) ----------

var (
	failMu    sync.Mutex
	failCount int
	failSince time.Time
)

func pinLocked() bool {
	failMu.Lock()
	defer failMu.Unlock()
	if time.Since(failSince) > 10*time.Minute {
		failCount, failSince = 0, time.Now()
	}
	return failCount >= 20
}

func pinFailed() {
	failMu.Lock()
	failCount++
	failMu.Unlock()
	time.Sleep(700 * time.Millisecond)
}

// ---------- routes ----------

func cors(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Only these endpoints are readable cross-origin, and they never trust
		// the localhost shortcut: they need the PIN or a TV token.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		h(w, r)
	}
}

func (a *app) tvOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := a.tvFor(r); !ok {
			jsonErr(w, http.StatusUnauthorized, "This TV is not paired. Pair it again with the PIN.")
			return
		}
		a.seen(r)
		h(w, r)
	}
}

func (a *app) tvRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/hello", cors(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"app": appSignature, "name": pcName(), "version": appVersion})
	}))
	mux.HandleFunc("POST /api/pair", cors(a.handlePair))
	mux.HandleFunc("GET /api/tv/files", cors(a.tvOnly(a.handleTVFiles)))
	mux.HandleFunc("GET /tv", a.handleTVPage)
	mux.HandleFunc("POST /api/tvs/{id}/remove", a.hostOnly(a.handleTVRemove))
}

func (a *app) handlePair(w http.ResponseWriter, r *http.Request) {
	// Sent as text/plain JSON so the TV app avoids a CORS preflight.
	var body struct{ PIN, Name string }
	json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&body)
	if pinLocked() {
		jsonErr(w, http.StatusTooManyRequests, "Too many wrong PINs. Wait a few minutes and try again.")
		return
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(body.PIN)), []byte(a.pin)) != 1 {
		pinFailed()
		jsonErr(w, http.StatusUnauthorized, "Wrong PIN. Check the number shown on the PC.")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > 60 {
		name = "LG TV"
	}
	tv := pairedTV{ID: randHex(6), Token: randHex(24), Name: name, Added: time.Now().UnixMilli()}
	a.mu.Lock()
	a.tvs = append(a.tvs, tv)
	err := a.persist()
	a.mu.Unlock()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "Could not save pairing: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"token": tv.Token, "pc": pcName()})
}

func (a *app) handleTVFiles(w http.ResponseWriter, r *http.Request) {
	files, err := a.listFiles()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"pc": pcName(), "files": files})
}

func (a *app) handleTVRemove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.mu.Lock()
	kept := a.tvs[:0]
	for _, tv := range a.tvs {
		if tv.ID != id {
			kept = append(kept, tv)
		}
	}
	a.tvs = kept
	err := a.persist()
	a.mu.Unlock()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// ---------- page opened in the TV's web browser ----------

type tvPageFile struct {
	Name, Size, URL string
}

var tvPageTmpl = template.Must(template.New("tv").Parse(`<!doctype html>
<html><head><meta charset="utf-8">
<title>Save to USB - WiFi Transfer</title>
<style>
 body{margin:0;background:#0e1413;color:#e8efed;font-family:"LG Smart UI","Segoe UI",Arial,sans-serif;font-size:26px}
 .wrap{max-width:1300px;margin:0 auto;padding:50px 60px}
 h1{font-size:44px;margin:0 0 10px}
 .hint{color:#9fb0ac;margin:0 0 34px;line-height:1.5}
 .hint b{color:#e8efed}
 .file{display:-webkit-box;display:flex;-webkit-box-align:center;align-items:center;background:#18211f;border-radius:18px;padding:22px 28px;margin-bottom:16px}
 .name{-webkit-box-flex:1;flex:1;font-weight:bold;word-break:break-all;padding-right:24px}
 .size{color:#9fb0ac;font-weight:normal;font-size:22px;margin-top:4px}
 a.btn{display:inline-block;background:#2dd4bf;color:#052824;text-decoration:none;font-weight:bold;padding:18px 34px;border-radius:14px;white-space:nowrap;border:4px solid transparent}
 a.btn:focus,a.btn:hover{border-color:#fff;outline:none;background:#5eead4}
 a.btn.alt{background:#26312f;color:#e8efed}
 .done{color:#4ade80;font-weight:bold;margin-left:18px;display:none}
 .err{background:#3a1714;color:#f97066;padding:28px;border-radius:18px}
</style></head><body><div class="wrap">
{{if .Error}}<h1>WiFi Transfer</h1><div class="err">{{.Error}}</div>{{else}}
<h1>Save to USB drive</h1>
<p class="hint">Plug your pen drive into the TV first. Select <b>Save</b> for each file; the TV browser saves it to the pen drive.<br>
When you're done, press <b>Back</b> to return to WiFi Transfer.</p>
{{if gt (len .Files) 1}}<p><a class="btn alt" href="{{.ZipURL}}">Save all {{len .Files}} files as one ZIP</a></p>{{end}}
{{range .Files}}<div class="file"><div class="name">{{.Name}}<div class="size">{{.Size}}</div></div>
<a class="btn" href="{{.URL}}" onclick="var d=this.nextSibling;setTimeout(function(){d.style.display='inline'},400)">Save</a><span class="done">Started &#10003;</span></div>
{{end}}{{end}}
</div>
<script>var b=document.querySelector('a.btn');if(b)b.focus();</script>
</body></html>`))

func humanSize(b int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f, i := float64(b), 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	switch {
	case i == 0:
		return fmt.Sprintf("%d B", b)
	case f < 10:
		return fmt.Sprintf("%.1f %s", f, units[i])
	}
	return fmt.Sprintf("%.0f %s", f, units[i])
}

func (a *app) handleTVPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if _, ok := a.tvFor(r); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		tvPageTmpl.Execute(w, map[string]any{"Error": "This TV is no longer paired with the PC. Open WiFi Transfer on the TV and pair again."})
		return
	}
	a.seen(r)
	tok := url.QueryEscape(r.URL.Query().Get("t"))
	var files []tvPageFile
	zip := url.Values{"t": {r.URL.Query().Get("t")}}
	names := r.URL.Query()["f"]
	if r.URL.Query().Get("all") != "" {
		names = nil
		list, _ := a.listFiles()
		for _, f := range list {
			names = append(names, f.Name)
		}
	}
	for _, n := range names {
		p, ok := a.resolve(n)
		if !ok {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		files = append(files, tvPageFile{
			Name: n,
			Size: humanSize(fi.Size()),
			URL:  "/dl/" + url.PathEscape(n) + "?t=" + tok,
		})
		zip.Add("f", n)
	}
	data := map[string]any{"Files": files, "ZipURL": "/api/zip?" + zip.Encode()}
	if len(files) == 0 {
		data["Error"] = "Those files are no longer on the PC. Go back and refresh the list."
	}
	tvPageTmpl.Execute(w, data)
}
