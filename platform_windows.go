//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
)

// The window and WebView2 must live on the main OS thread.
func init() { runtime.LockOSThread() }

var (
	user32  = syscall.NewLazyDLL("user32.dll")
	shell32 = syscall.NewLazyDLL("shell32.dll")
	ole32   = syscall.NewLazyDLL("ole32.dll")

	pMessageBoxW              = user32.NewProc("MessageBoxW")
	pShowWindow               = user32.NewProc("ShowWindow")
	pIsIconic                 = user32.NewProc("IsIconic")
	pSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	pGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	pAllowSetForegroundWindow = user32.NewProc("AllowSetForegroundWindow")
	pFlashWindowEx            = user32.NewProc("FlashWindowEx")
	pFindWindowW              = user32.NewProc("FindWindowW")
	pDestroyWindow            = user32.NewProc("DestroyWindow")
	pSendMessageW             = user32.NewProc("SendMessageW")
	pGetDpiForSystem          = user32.NewProc("GetDpiForSystem")
	pShellExecuteW            = shell32.NewProc("ShellExecuteW")
	pSHBrowseForFolderW       = shell32.NewProc("SHBrowseForFolderW")
	pSHGetPathFromIDListW     = shell32.NewProc("SHGetPathFromIDListW")
	pCoTaskMemFree            = ole32.NewProc("CoTaskMemFree")
	pCoInitializeEx           = ole32.NewProc("CoInitializeEx")
)

var (
	winMu sync.Mutex
	win   webview2.WebView
	hwnd  uintptr
)

func u16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

func systemScale() float64 {
	if pGetDpiForSystem.Find() == nil {
		if dpi, _, _ := pGetDpiForSystem.Call(); dpi > 0 {
			return float64(dpi) / 96
		}
	}
	return 1
}

func runUI(url string) {
	dataDir := filepath.Join(os.Getenv("LOCALAPPDATA"), appName, "WebView2")
	os.MkdirAll(dataDir, 0o755)
	s := systemScale()

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		DataPath:  dataDir,
		WindowOptions: webview2.WindowOptions{
			Title:  appName,
			Width:  uint(1080 * s),
			Height: uint(740 * s),
			IconId: 1,
			Center: true,
		},
	})
	if w == nil {
		// WebView2 runtime is missing: close the empty window and use the browser instead.
		if h, _, _ := pFindWindowW.Call(uintptr(unsafe.Pointer(u16("webview"))), 0); h != 0 {
			pDestroyWindow.Call(h)
		}
		openURL(url)
		select {}
	}

	winMu.Lock()
	win, hwnd = w, uintptr(w.Window())
	winMu.Unlock()

	w.SetSize(int(820*s), int(600*s), webview2.HintMin)
	w.Navigate(url)
	w.Run()
}

func inAppWindow() bool {
	winMu.Lock()
	defer winMu.Unlock()
	return win != nil
}

// onUI runs f on the window thread and waits for it.
func onUI(f func()) bool {
	winMu.Lock()
	w := win
	winMu.Unlock()
	if w == nil {
		return false
	}
	done := make(chan struct{})
	w.Dispatch(func() { f(); close(done) })
	<-done
	return true
}

func bringToFront() bool {
	return onUI(func() {
		if r, _, _ := pIsIconic.Call(hwnd); r != 0 {
			pShowWindow.Call(hwnd, 9) // SW_RESTORE
		}
		pSetForegroundWindow.Call(hwnd)
	})
}

// allowForeground lets the already-running copy take focus when the user
// launches the app a second time.
func allowForeground() {
	pAllowSetForegroundWindow.Call(^uintptr(0)) // ASFW_ANY
}

type flashInfo struct {
	cbSize    uint32
	hwnd      uintptr
	dwFlags   uint32
	uCount    uint32
	dwTimeout uint32
}

func flashWindow() {
	winMu.Lock()
	h := hwnd
	winMu.Unlock()
	if h == 0 {
		return
	}
	if fg, _, _ := pGetForegroundWindow.Call(); fg == h {
		return
	}
	fi := flashInfo{hwnd: h, dwFlags: 3 | 12} // FLASHW_ALL | FLASHW_TIMERNOFG
	fi.cbSize = uint32(unsafe.Sizeof(fi))
	pFlashWindowEx.Call(uintptr(unsafe.Pointer(&fi)))
}

// ---------- folder picker ----------

type browseInfo struct {
	hwndOwner      uintptr
	pidlRoot       uintptr
	pszDisplayName *uint16
	lpszTitle      *uint16
	ulFlags        uint32
	lpfn           uintptr
	lParam         uintptr
	iImage         int32
}

var browseCallback = syscall.NewCallback(func(h, msg, lp, data uintptr) uintptr {
	if msg == 1 && data != 0 { // BFFM_INITIALIZED: preselect the current folder
		pSendMessageW.Call(h, 0x400+103, 1, data) // BFFM_SETSELECTIONW
	}
	return 0
})

func canPickFolder() bool { return true }

func pickFolder(start string) (string, bool) {
	var result string
	var ok bool
	pick := func(owner uintptr) {
		display := make([]uint16, 260)
		bi := browseInfo{
			hwndOwner:      owner,
			pszDisplayName: &display[0],
			lpszTitle:      u16("Choose where WiFi Transfer saves and shares files"),
			ulFlags:        0x1 | 0x40, // BIF_RETURNONLYFSDIRS | BIF_NEWDIALOGSTYLE
			lpfn:           browseCallback,
			lParam:         uintptr(unsafe.Pointer(u16(start))),
		}
		pidl, _, _ := pSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
		if pidl == 0 {
			return
		}
		defer pCoTaskMemFree.Call(pidl)
		buf := make([]uint16, 32768)
		if r, _, _ := pSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&buf[0]))); r != 0 {
			result, ok = syscall.UTF16ToString(buf), true
		}
	}
	if !onUI(func() { pick(hwnd) }) {
		// No app window (browser mode): run the dialog on its own COM thread.
		done := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			pCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
			pick(0)
			close(done)
		}()
		<-done
	}
	return result, ok && result != ""
}

// ---------- shell ----------

func shellOpen(target string) {
	pShellExecuteW.Call(0, uintptr(unsafe.Pointer(u16("open"))), uintptr(unsafe.Pointer(u16(target))), 0, 0, 1)
}

func openURL(u string)      { shellOpen(u) }
func openFolder(dir string) { shellOpen(dir) }
func openFile(path string)  { shellOpen(path) }

func revealFile(path string) {
	cmd := exec.Command("explorer")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer /select,"` + path + `"`}
	cmd.Start()
}

func showError(msg string) {
	pMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(msg))), uintptr(unsafe.Pointer(u16(appName))), 0x10)
}
