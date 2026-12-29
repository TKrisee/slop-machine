package main

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework Cocoa
#include <stdbool.h>
bool hasScreen(void);
void runIcon(const void *picture, int size, const char *opens, const char *stops);
void removeIcon(void);
*/
import "C"

import (
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"unsafe"

	logo "github.com/TKrisee/slop-machine/packaging/macos"
)

// icon is what the main thread waits for, and what the icon's menu does then.
var icon = struct {
	wanted     chan struct{}
	open, stop func()
}{wanted: make(chan struct{})}

func init() {
	runtime.LockOSThread() // only the main thread can show something
	beside = func(run func()) {
		go func() {
			run()
			os.Exit(0)
		}()
		<-icon.wanted
		C.runIcon(unsafe.Pointer(&logo.Icon[0]), C.int(len(logo.Icon)), C.CString(openLabel), C.CString(stopLabel))
	}
}

// showTrayIcon shows in the menu bar that the app is running, which has no
// window of its own and no icon in the Dock. The icon's menu opens and stops
// it. The returned function takes the icon away.
func showTrayIcon(open func() error, quit func()) (remove func()) {
	if !fullApp || !bool(C.hasScreen()) { // such as over SSH
		return func() {}
	}
	icon.open, icon.stop = func() {
		if err := open(); err != nil {
			slog.Warn("could not open the app from its icon", "error", err)
		}
	}, quit
	close(icon.wanted)
	return func() { C.removeIcon() }
}

//export iconOpens
func iconOpens() { go icon.open() }

// iconStartsAgain is a second start like any other: it waits for an app that is
// just closing, and takes over when the app was moved meanwhile.
//
//export iconStartsAgain
func iconStartsAgain(app *C.char) {
	start := C.GoString(app) + "/Contents/MacOS/open"
	go func() {
		if exec.Command(start).Run() != nil {
			icon.open()
		}
	}()
}

//export iconStops
func iconStops() { icon.stop() }
