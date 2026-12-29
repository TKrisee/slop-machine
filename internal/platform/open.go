package platform

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// OpenWithSystem opens a file or URL with the system's own opener, as a
// double-click would.
func OpenWithSystem(ctx context.Context, target string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.CommandContext(ctx, "open", target).Run()
	case "windows":
		cmd := exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", target)
		if filepath.IsAbs(target) { // a program may look for its files where it starts
			cmd.Dir = filepath.Dir(target)
		}
		return cmd.Run()
	default:
		return exec.CommandContext(ctx, "xdg-open", target).Run()
	}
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
