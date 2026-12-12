//go:build !native && !cli

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

var shellExecute = syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW")
var messageBox = syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")

func showDialog(title, message string, flags uintptr) {
	wTitle, _ := syscall.UTF16PtrFromString(title)
	wMessage, _ := syscall.UTF16PtrFromString(message)
	messageBox.Call(0, uintptr(unsafe.Pointer(wMessage)), uintptr(unsafe.Pointer(wTitle)), flags)
}

func showError(message string) { showDialog("Token Consume", message, 0x10) }

func openWithShell(address string) bool {
	target, _ := syscall.UTF16PtrFromString(address)
	result, _, _ := shellExecute.Call(0, 0, uintptr(unsafe.Pointer(target)), 0, 0, 1)
	return result > 32
}

func browserProfile() string {
	if exe, err := os.Executable(); err == nil {
		path := filepath.Join(filepath.Dir(exe), ".tokenconsume-browser")
		if os.MkdirAll(path, 0700) == nil {
			return path
		}
	}
	if cache, err := os.UserCacheDir(); err == nil {
		path := filepath.Join(cache, "TokenConsume", "Browser")
		if os.MkdirAll(path, 0700) == nil {
			return path
		}
	}
	return ""
}

func startBrowser(browser, profile, address string) bool {
	cmd := exec.Command(browser, "--user-data-dir="+profile, "--app="+address,
		"--no-first-run", "--no-default-browser-check")
	if err := cmd.Start(); err != nil {
		return false
	}
	result := make(chan error, 1)
	go func() { result <- cmd.Wait() }()
	select {
	case err := <-result:
		// An existing instance can receive the URL and return success immediately.
		return err == nil
	case <-time.After(1500 * time.Millisecond):
		return true
	}
}

func openInterface(address string) {
	// Use a separate browser profile so an existing background browser cannot
	// consume the launch request without opening the application window.
	if profile := browserProfile(); profile != "" {
		for _, product := range []string{"Google/Chrome/Application/chrome.exe", "Microsoft/Edge/Application/msedge.exe"} {
			for _, folder := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
				base := os.Getenv(folder)
				if base == "" {
					continue
				}
				browser := filepath.Join(base, product)
				if _, err := os.Stat(browser); err != nil {
					continue
				}
				if startBrowser(browser, profile, address) {
					return
				}
			}
		}
	}
	if !openWithShell(address) {
		showDialog("Token Consume", "Mở địa chỉ này trong trình duyệt:\n"+address, 0x40)
	}
}
