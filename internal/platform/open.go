package platform

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// OpenTimeout is how long an opener has to say that it failed.
const OpenTimeout = 5 * time.Second

// OpenWithSystem opens a file or URL with the system's own opener, as a
// double-click would. One that still runs after OpenTimeout, or when ctx ends,
// has worked and goes on: xdg-open can stay until the browser that it started
// is closed.
func OpenWithSystem(ctx context.Context, target string) error {
	cmd := exec.Command("xdg-open", target)
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
		if filepath.IsAbs(target) { // a program may look for its files where it starts
			cmd.Dir = filepath.Dir(target)
		}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
	case <-time.After(OpenTimeout):
	}
	return nil
}

// ProgramFor names the system that a program is made for, as runtime.GOOS does.
// It is empty for any other file.
func ProgramFor(file string) string {
	if strings.EqualFold(filepath.Ext(file), ".app") {
		return "darwin"
	}
	opened, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer opened.Close()
	start := make([]byte, 4)
	_, _ = io.ReadFull(opened, start)
	switch string(start) {
	case "\x7fELF":
		return "linux"
	case "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe":
		return "darwin"
	}
	if string(start[:2]) == "MZ" && start[3] == 0 { // a text can begin with these letters
		return "windows"
	}
	return ""
}
