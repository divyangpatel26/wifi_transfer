// WiFi Transfer: share files between this PC and any phone on the same Wi-Fi.
//
// The app runs a small web server on the local network and shows its control
// page in a native window (WebView2 on Windows). The phone scans the QR code
// and uses its own browser, so nothing needs to be installed on the phone.
// Every transfer lands in (or is served from) one shared folder.
package main

import (
	"archive/zip"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

const (
	appName      = "WiFi Transfer"
	appVersion   = "1.2.0"
	appSignature = "wifitransfer-v1"
)

//go:embed web
var webFS embed.FS

// ---------- settings ----------

type config struct {
	Folder string       `json:"folder"`
	TVs    []pairedTV   `json:"tvs,omitempty"`
	Peers  []pairedPeer `json:"peers,omitempty"` // paired computers (public identities only)
}

var profileDir string

func configPath() string {
	if profileDir != "" {
		return filepath.Join(profileDir, "config.json")
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, appName, "config.json")
}

func loadConfig() config {
	var c config
	if b, err := os.ReadFile(configPath()); err == nil {
		json.Unmarshal(b, &c)
	}
	return c
}

func saveConfig(p string, c config) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, b, 0o644)
}

func defaultFolder() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Downloads", appName)
}

// ---------- app ----------

type device struct {
	Name     string `json:"name"`
	IP       string `json:"ip"`
	LastSeen int64  `json:"-"`
}

type app struct {
	mu      sync.Mutex
	dir     string
	pin     string
	port    int
	devices map[string]*device // by IP
	saved   string             // folder stored in config (may differ from -dir)
	tvs     []pairedTV
	peers   []pairedPeer
	cfgPath string // settings file

	p2p    *p2p   // computer-to-computer pairing; nil if it couldn't start
	p2pErr string // why not
}

// persist writes settings; callers must hold a.mu.
func (a *app) persist() error {
	return saveConfig(a.cfgPath, config{Folder: a.saved, TVs: a.tvs, Peers: a.peers})
}

func (a *app) folder() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dir
}

func main() {
	// -profile DIR keeps settings and the device key in DIR (a file readable
	// only by you), e.g. to run two separate copies on one computer for testing.
	for i, arg := range os.Args {
		if v, ok := strings.CutPrefix(arg, "-profile="); ok {
			profileDir = v
		} else if (arg == "-profile" || arg == "--profile") && i+1 < len(os.Args) {
			profileDir = os.Args[i+1]
		}
	}
	cfg := loadConfig()
	startDir := cfg.Folder
	if startDir == "" {
		startDir = defaultFolder()
	}
	dir := flag.String("dir", startDir, "shared folder for sent and received files")
	port := flag.Int("port", 8765, "port to listen on")
	browser := flag.Bool("browser", false, "use the web browser instead of the app window")
	headless := flag.Bool("headless", false, "run only the server: no window, no browser")
	flag.String("profile", "", "keep settings and the device key in this folder (for testing)")
	flag.Parse()

	// Already running? Bring that window forward instead of starting twice.
	if alreadyRunning(*port) {
		allowForeground()
		c := http.Client{Timeout: 2 * time.Second}
		if resp, err := c.Post(fmt.Sprintf("http://127.0.0.1:%d/api/show", *port), "", nil); err == nil {
			resp.Body.Close()
		}
		return
	}

	if err := os.MkdirAll(*dir, 0o755); err != nil {
		fatal("Cannot create the shared folder:\n%s\n\n%v", *dir, err)
	}

	a := &app{dir: *dir, pin: newPIN(), port: *port, devices: map[string]*device{}, saved: cfg.Folder, tvs: cfg.TVs,
		peers: cfg.Peers, cfgPath: configPath()}

	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", *port))
	if err != nil {
		// Port taken by another program: fall back to any free port.
		ln, err = net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			fatal("Cannot start WiFi Transfer:\n%v", err)
		}
		a.port = ln.Addr().(*net.TCPAddr).Port
	}

	// Pairing with other computers: its own mutual-TLS port, next to the phone port.
	ks := defaultKeyStore()
	if profileDir != "" {
		ks = fileKeyStore{path: filepath.Join(profileDir, "device-key.der")}
	}
	if p, err := startP2P(a, ks, a.port+1, true); err != nil {
		log.Printf("Computer pairing unavailable: %v", err)
		a.p2pErr = err.Error()
	} else {
		a.p2p = p
	}

	srv := &http.Server{
		Handler:           a.routes(),
		ReadHeaderTimeout: 15 * time.Second,
		// No read/write timeout: large files can take a long time.
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal("WiFi Transfer stopped:\n%v", err)
		}
	}()

	local := fmt.Sprintf("http://127.0.0.1:%d/", a.port)
	log.Printf("%s running. PC page: %s  Folder: %s", appName, local, a.dir)
	for _, u := range a.phoneURLs() {
		log.Printf("Phone URL: %s  PIN: %s", u, a.pin)
	}

	// Ctrl+C / kill: say goodbye to paired computers first.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; a.shutdown(); os.Exit(0) }()

	if *headless {
		select {}
	}
	if *browser {
		openURL(local)
		select {}
	}
	runUI(local) // blocks until the window is closed
	a.shutdown()
	os.Exit(0)
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.handleIndex)
	mux.HandleFunc("GET /icon.png", a.handleIcon)
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, appSignature) })
	mux.HandleFunc("POST /api/login", a.handleLogin)
	mux.HandleFunc("GET /api/info", a.auth(a.handleInfo))
	mux.HandleFunc("GET /api/files", a.auth(a.handleList))
	mux.HandleFunc("POST /api/upload", a.auth(a.handleUpload))
	mux.HandleFunc("DELETE /api/files/{name}", a.auth(a.handleDelete))
	mux.HandleFunc("GET /dl/{name}", a.auth(a.handleDownload))
	mux.HandleFunc("GET /api/zip", a.auth(a.handleZip))
	mux.HandleFunc("GET /api/transfers", a.auth(a.handleTransfers))
	a.tvRoutes(mux)
	a.peerRoutes(mux)
	// PC-only controls
	mux.HandleFunc("GET /api/qr.png", a.hostOnly(a.handleQR))
	mux.HandleFunc("POST /api/open-folder", a.hostOnly(func(w http.ResponseWriter, r *http.Request) {
		openFolder(a.folder())
		writeJSON(w, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST /api/open/{name}", a.hostOnly(a.handleOpenFile))
	mux.HandleFunc("POST /api/reveal/{name}", a.hostOnly(a.handleReveal))
	mux.HandleFunc("POST /api/change-folder", a.hostOnly(a.handleChangeFolder))
	mux.HandleFunc("POST /api/show", a.hostOnly(func(w http.ResponseWriter, r *http.Request) {
		if !bringToFront() {
			openURL(fmt.Sprintf("http://127.0.0.1:%d/", a.port))
		}
		writeJSON(w, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST /api/quit", a.hostOnly(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]bool{"ok": true})
		go func() { time.Sleep(200 * time.Millisecond); a.shutdown(); os.Exit(0) }()
	}))
	return mux
}

// shutdown tells other computers this one is leaving (mDNS goodbye, session close).
func (a *app) shutdown() {
	if a.p2p != nil {
		a.p2p.close()
	}
}

// ---------- auth ----------

// isLoopback reports whether the request is the PC user's own window: it must
// come from this machine, be addressed to localhost (blocks DNS rebinding) and
// not be sent by some other website open on the PC.
func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	h, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		h = r.Host
	}
	if h != "127.0.0.1" && h != "localhost" && h != "::1" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
		return false
	}
	return true
}

func (a *app) authorized(r *http.Request) bool {
	if isLoopback(r) {
		return true
	}
	if _, ok := a.tvFor(r); ok {
		return true
	}
	c, err := r.Cookie("wt_pin")
	return err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(a.pin)) == 1
}

func (a *app) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			jsonErr(w, http.StatusUnauthorized, "PIN required")
			return
		}
		if !isLoopback(r) {
			a.seen(r)
		}
		h(w, r)
	}
}

func (a *app) hostOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r) {
			jsonErr(w, http.StatusForbidden, "only available on the PC")
			return
		}
		h(w, r)
	}
}

// seen records a phone so the PC can show "iPhone connected".
func (a *app) seen(r *http.Request) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	a.mu.Lock()
	defer a.mu.Unlock()
	name := deviceName(r.UserAgent())
	if tv, ok := a.tvForLocked(r); ok {
		name = tv.Name
	}
	d, ok := a.devices[ip]
	if !ok {
		d = &device{IP: ip}
		a.devices[ip] = d
	}
	d.Name = name
	d.LastSeen = time.Now().UnixMilli()
}

func (a *app) connectedDevices() []device {
	a.mu.Lock()
	defer a.mu.Unlock()
	cut := time.Now().Add(-8 * time.Second).UnixMilli()
	out := []device{}
	for _, d := range a.devices {
		if d.LastSeen >= cut {
			out = append(out, *d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}

func deviceName(ua string) string {
	switch {
	case strings.Contains(ua, "Web0S") || strings.Contains(ua, "webOS"):
		return "LG TV"
	case strings.Contains(ua, "iPhone"):
		return "iPhone"
	case strings.Contains(ua, "iPad"):
		return "iPad"
	case strings.Contains(ua, "Android") && strings.Contains(ua, "Mobile"):
		return "Android phone"
	case strings.Contains(ua, "Android"):
		return "Android tablet"
	case strings.Contains(ua, "Macintosh"):
		return "Mac"
	case strings.Contains(ua, "Windows"):
		return "Windows PC"
	case strings.Contains(ua, "Linux"):
		return "Linux device"
	}
	return "Device"
}

func (a *app) setPINCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: "wt_pin", Value: a.pin, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: 7 * 24 * 3600,
	})
}

func (a *app) handleIndex(w http.ResponseWriter, r *http.Request) {
	// QR code links carry the PIN as ?k=...; turn it into a cookie and clean the URL.
	if k := r.URL.Query().Get("k"); k != "" {
		if k == a.pin {
			a.setPINCookie(w)
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	page, _ := webFS.ReadFile("web/index.html")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(page)
}

func (a *app) handleIcon(w http.ResponseWriter, r *http.Request) {
	b, _ := webFS.ReadFile("web/icon.png")
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=86400")
	w.Write(b)
}

func (a *app) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct{ PIN string }
	json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body)
	if pinLocked() {
		jsonErr(w, http.StatusTooManyRequests, "Too many wrong PINs. Wait a few minutes and try again.")
		return
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(body.PIN)), []byte(a.pin)) != 1 {
		pinFailed() // slows down and counts guesses
		jsonErr(w, http.StatusUnauthorized, "Wrong PIN. Check the number shown on the PC.")
		return
	}
	a.setPINCookie(w)
	writeJSON(w, map[string]bool{"ok": true})
}

// ---------- info / qr ----------

func (a *app) phoneURLs() []string {
	var out []string
	for _, ip := range lanIPs() {
		out = append(out, fmt.Sprintf("http://%s:%d/", ip, a.port))
	}
	return out
}

func (a *app) handleInfo(w http.ResponseWriter, r *http.Request) {
	info := map[string]any{"host": isLoopback(r), "version": appVersion, "os": runtime.GOOS}
	if isLoopback(r) {
		info["urls"] = a.phoneURLs()
		info["pin"] = a.pin
		info["folder"] = a.folder()
		info["devices"] = a.connectedDevices()
		info["window"] = inAppWindow()
		info["canPickFolder"] = canPickFolder()
		info["tvs"] = a.tvList()
	}
	writeJSON(w, info)
}

func (a *app) handleQR(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("u")
	valid := false
	for _, u := range a.phoneURLs() {
		if u == target {
			valid = true
		}
	}
	if !valid {
		http.Error(w, "unknown url", http.StatusBadRequest)
		return
	}
	png, err := qrcode.Encode(target+"?k="+url.QueryEscape(a.pin), qrcode.Medium, 512)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(png)
}

// ---------- files ----------

type fileInfo struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}

func (a *app) listFiles() ([]fileInfo, error) {
	entries, err := os.ReadDir(a.folder())
	if err != nil {
		return nil, err
	}
	files := []fileInfo{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".wtpart") ||
			strings.EqualFold(name, "desktop.ini") || strings.EqualFold(name, "thumbs.db") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{name, fi.Size(), fi.ModTime().UnixMilli()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Modified > files[j].Modified })
	return files, nil
}

func (a *app) handleList(w http.ResponseWriter, r *http.Request) {
	files, err := a.listFiles()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, files)
}

// resolve maps a requested file name to a path inside the shared folder,
// refusing anything that tries to escape it.
func (a *app) resolve(name string) (string, bool) {
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." ||
		strings.ContainsAny(name, `/\`) {
		return "", false
	}
	p := filepath.Join(a.folder(), name)
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return "", false
	}
	return p, true
}

func (a *app) handleUpload(w http.ResponseWriter, r *http.Request) {
	mr, err := r.MultipartReader()
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "expected multipart upload")
		return
	}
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
		var src io.Reader = part
		var t *transfer
		if !isLoopback(r) { // the PC's own page shows its uploads already
			size := r.ContentLength // includes a little multipart overhead
			if n, err := strconv.ParseInt(r.Header.Get("X-File-Size"), 10, 64); err == nil && n > 0 {
				size = n
			}
			t = transfersNow.start(safeName(part.FileName()), "in", a.deviceLabel(r), remoteIP(r), size)
			src = countingReader{part, t}
		}
		name, err := a.saveStream(part.FileName(), src)
		part.Close()
		if t != nil {
			if err == nil {
				transfersNow.rename(t, name) // may differ, e.g. "photo (1).jpg"
			}
			transfersNow.finish(t, err == nil)
		}
		if err != nil {
			jsonErr(w, http.StatusInternalServerError, "could not save file: "+err.Error())
			return
		}
		saved = append(saved, name)
		log.Printf("Received %s from %s", name, r.RemoteAddr)
	}
	if len(saved) > 0 && !isLoopback(r) {
		flashWindow() // get the PC user's attention
	}
	writeJSON(w, map[string]any{"saved": saved})
}

// saveStream writes to a temp file first so half-finished uploads never show
// up in the list, then renames it to a unique, Windows-safe name.
func (a *app) saveStream(original string, src io.Reader) (string, error) {
	dir := a.folder()
	tmp, err := os.CreateTemp(dir, ".upload-*.wtpart")
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(tmp, src)
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(tmp.Name())
		return "", errors.Join(copyErr, closeErr)
	}
	base := safeName(original)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 0; i < 10000; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		dst := filepath.Join(dir, name)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := os.Rename(tmp.Name(), dst); err != nil {
			os.Remove(tmp.Name())
			return "", err
		}
		return name, nil
	}
	os.Remove(tmp.Name())
	return "", errors.New("too many files with the same name")
}

var reservedWin = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true}

func safeName(n string) string {
	n = strings.ReplaceAll(n, `\`, "/")
	n = n[strings.LastIndex(n, "/")+1:]
	n = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, n)
	n = strings.TrimRight(strings.TrimSpace(n), ". ")
	n = strings.TrimLeft(n, ".")
	if n == "" {
		n = "file"
	}
	stem := strings.ToUpper(strings.TrimSuffix(n, filepath.Ext(n)))
	if reservedWin[stem] {
		n = "_" + n
	}
	if len(n) > 200 {
		ext := filepath.Ext(n)
		if len(ext) > 20 {
			ext = ""
		}
		n = n[:200-len(ext)] + ext
	}
	return n
}

func (a *app) handleDownload(w http.ResponseWriter, r *http.Request) {
	p, ok := a.resolve(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, _ := f.Stat()
	name := filepath.Base(p)
	if r.URL.Query().Get("inline") != "" || r.Method == http.MethodHead {
		http.ServeContent(w, r, name, fi.ModTime(), f) // thumbnails: not tracked
		return
	}
	w.Header().Set("Content-Disposition", contentDisposition(name))
	t := transfersNow.start(name, "out", a.deviceLabel(r), remoteIP(r), fi.Size())
	cw := &countingWriter{ResponseWriter: w, t: t}
	http.ServeContent(cw, r, name, fi.ModTime(), f) // supports resume (Range)
	transfersNow.finish(t, cw.complete())
}

func contentDisposition(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r > 126 || r < 32 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, url.PathEscape(name))
}

func (a *app) handleZip(w http.ResponseWriter, r *http.Request) {
	names := r.URL.Query()["f"]
	if len(names) == 0 {
		files, _ := a.listFiles()
		for _, f := range files {
			names = append(names, f.Name)
		}
	}
	zipName := "WiFi Transfer " + time.Now().Format("2006-01-02 1504") + ".zip"
	var total int64
	for _, n := range names {
		if p, ok := a.resolve(n); ok {
			if fi, err := os.Stat(p); err == nil {
				total += fi.Size()
			}
		}
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", contentDisposition(zipName))
	t := transfersNow.start(zipName, "out", a.deviceLabel(r), remoteIP(r), total)
	cw := &countingWriter{ResponseWriter: w, t: t}
	zw := zip.NewWriter(cw)
	failed := false
	defer func() {
		if zw.Close() != nil {
			failed = true
		}
		transfersNow.finish(t, !failed)
	}()
	for _, n := range names {
		p, ok := a.resolve(n)
		if !ok {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		fi, _ := f.Stat()
		hdr, _ := zip.FileInfoHeader(fi)
		hdr.Name = n
		hdr.Method = zip.Store // media is already compressed; storing is much faster
		if zf, err := zw.CreateHeader(hdr); err == nil {
			if _, err := io.Copy(zf, f); err != nil {
				failed = true
			}
		} else {
			failed = true
		}
		f.Close()
		if failed {
			return
		}
	}
}

func (a *app) handleDelete(w http.ResponseWriter, r *http.Request) {
	p, ok := a.resolve(r.PathValue("name"))
	if !ok {
		jsonErr(w, http.StatusNotFound, "file not found")
		return
	}
	if err := os.Remove(p); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *app) handleOpenFile(w http.ResponseWriter, r *http.Request) {
	p, ok := a.resolve(r.PathValue("name"))
	if !ok {
		jsonErr(w, http.StatusNotFound, "file not found")
		return
	}
	openFile(p)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *app) handleReveal(w http.ResponseWriter, r *http.Request) {
	p, ok := a.resolve(r.PathValue("name"))
	if !ok {
		jsonErr(w, http.StatusNotFound, "file not found")
		return
	}
	revealFile(p)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *app) handleChangeFolder(w http.ResponseWriter, r *http.Request) {
	dir, ok := pickFolder(a.folder())
	if !ok {
		writeJSON(w, map[string]any{"changed": false})
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		jsonErr(w, http.StatusBadRequest, "Cannot use that folder: "+err.Error())
		return
	}
	// Make sure we can actually write there before switching.
	probe, err := os.CreateTemp(dir, ".wt-probe-*")
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "That folder is read-only. Please choose another.")
		return
	}
	probe.Close()
	os.Remove(probe.Name())

	a.mu.Lock()
	a.dir, a.saved = dir, dir
	a.persist()
	a.mu.Unlock()
	writeJSON(w, map[string]any{"changed": true, "folder": dir})
}

// ---------- helpers ----------

func alreadyRunning(port int) bool {
	c := http.Client{Timeout: 700 * time.Millisecond}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/api/ping", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	return string(b) == appSignature
}

// lanIPs returns this PC's IPv4 addresses on the local network, with the
// address used for the default route first.
func lanIPs() []string {
	var primary string
	if c, err := net.Dial("udp", "8.8.8.8:80"); err == nil { // no packets are sent
		primary = c.LocalAddr().(*net.UDPAddr).IP.String()
		c.Close()
	}
	seen := map[string]bool{}
	var out []string
	add := func(ip string) {
		if ip != "" && !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	if primary != "" && net.ParseIP(primary).IsPrivate() {
		add(primary)
	}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		// Skip virtual adapters (Hyper-V, WSL, VirtualBox, VMware, Docker) that phones can't reach.
		lname := strings.ToLower(ifc.Name)
		if strings.Contains(lname, "vethernet") || strings.Contains(lname, "virtualbox") ||
			strings.Contains(lname, "vmware") || strings.Contains(lname, "docker") || strings.Contains(lname, "wsl") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, ad := range addrs {
			ipn, ok := ad.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipn.IP.To4()
			if ip == nil || !ip.IsPrivate() {
				continue
			}
			add(ip.String())
		}
	}
	return out
}

func newPIN() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1000000))
	return fmt.Sprintf("%06d", n.Int64())
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func jsonErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func fatal(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Print(msg)
	showError(msg)
	os.Exit(1)
}
