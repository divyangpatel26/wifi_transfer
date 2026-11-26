//go:build darwin

package main

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=13.0
#cgo LDFLAGS: -framework Cocoa -framework WebKit -mmacosx-version-min=13.0
#include <stdlib.h>
#include "ui_darwin.h"
*/
import "C"

import (
	"os/exec"
	"runtime"
	"sync/atomic"
	"unsafe"
)

// Cocoa must run on the process's main thread.
func init() { runtime.LockOSThread() }

var windowUp atomic.Bool

func runUI(url string) {
	windowUp.Store(true)
	cs := C.CString(url)
	defer C.free(unsafe.Pointer(cs))
	C.wt_run(cs) // returns only when the app quits
}

func inAppWindow() bool   { return windowUp.Load() }
func canPickFolder() bool { return true }
func allowForeground()    {}

func bringToFront() bool {
	if !windowUp.Load() {
		return false
	}
	C.wt_activate()
	return true
}

func flashWindow() {
	if windowUp.Load() {
		C.wt_attention()
	}
}

func pickFolder(start string) (string, bool) {
	cs := C.CString(start)
	defer C.free(unsafe.Pointer(cs))
	res := C.wt_pick_folder(cs)
	if res == nil {
		return "", false
	}
	defer C.free(unsafe.Pointer(res))
	return C.GoString(res), true
}

func openURL(u string)       { exec.Command("open", u).Start() }
func openFolder(dir string)  { exec.Command("open", dir).Start() }
func openFile(path string)   { exec.Command("open", path).Start() }
func revealFile(path string) { exec.Command("open", "-R", path).Start() }

func showError(msg string) {
	cs := C.CString(msg)
	defer C.free(unsafe.Pointer(cs))
	C.wt_alert(cs)
}
