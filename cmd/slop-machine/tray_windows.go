package main

import (
	"log/slog"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"

	"fyne.io/systray"
	logo "github.com/TKrisee/slop-machine/packaging/windows"
	"golang.org/x/sys/windows"
)

// showTrayIcon shows beside the clock that the app is running, which has no
// window of its own. A click opens it, and the icon's menu can stop it. The
// returned function takes the icon away.
func showTrayIcon(open func() error, quit func()) (remove func()) {
	if !fullApp {
		return func() {}
	}
	show := func() {
		if err := open(); err != nil {
			slog.Warn("could not open the app from its icon", "error", err)
		}
	}
	var shown, removing atomic.Bool
	// The icon's window is what Windows asks to close, also when the user signs
	// out or shuts down. The process may be ended as soon as the window has
	// answered, so it doesn't until the app has ended by itself.
	closed := func() {
		if !removing.Load() {
			quit()
			select {}
		}
	}
	ready := func() {
		shown.Store(true)
		systray.SetIcon(logo.Icon)
		systray.SetTooltip("Slop Machine")
		systray.SetOnTapped(func() { go show() })
		opens := systray.AddMenuItem("Open Slop Machine", "")
		systray.AddSeparator()
		quits := systray.AddMenuItem("Stop Slop Machine", "")
		go func() {
			for {
				select {
				case <-opens.ClickedCh:
					show()
				case <-quits.ClickedCh:
					quit()
				}
			}
		}()
	}
	go func() {
		runtime.LockOSThread() // Windows sends a window's messages to the thread that made it
		findWindow := windows.NewLazySystemDLL("user32.dll").NewProc("FindWindowW")
		taskbar, _ := windows.UTF16PtrFromString("Shell_TrayWnd")
		for { // at login the app can be up before the taskbar is
			if found, _, _ := findWindow.Call(uintptr(unsafe.Pointer(taskbar)), 0); found != 0 {
				break
			}
			time.Sleep(time.Second)
		}
		systray.Run(ready, closed)
	}()
	return func() {
		if shown.Load() {
			removing.Store(true)
			systray.Quit()
		}
	}
}
