//go:build !windows && !darwin

package main

// Fallback for Linux and other systems: the page opens in the default
// browser instead of a native window.

import (
	"os/exec"
	"path/filepath"
	"runtime"
)

func opener() string {
	if runtime.GOOS == "darwin" {
		return "open"
	}
	return "xdg-open"
}

func runUI(url string) {
	openURL(url)
	select {}
}

func openURL(u string)                 { exec.Command(opener(), u).Start() }
func openFolder(dir string)            { openURL(dir) }
func openFile(path string)             { openURL(path) }
func revealFile(path string)           { openURL(filepath.Dir(path)) }
func inAppWindow() bool                { return false }
func bringToFront() bool               { return false }
func allowForeground()                 {}
func flashWindow()                     {}
func canPickFolder() bool              { return false }
func pickFolder(string) (string, bool) { return "", false }
func showError(string)                 {}
