package platform_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/shell/shelltest"
)

// xdg-open can stay until the browser that it started is closed.
func TestAnOpenerThatStaysHasWorked(t *testing.T) {
	name := map[string]string{"darwin": "open", "windows": "rundll32"}[runtime.GOOS]
	if name == "" {
		name = "xdg-open"
	}
	opener := func(script string) (target string) {
		t.Helper()
		bin := t.TempDir()
		if _, err := shelltest.Program(filepath.Join(bin, name), script); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		return filepath.ToSlash(filepath.Join(bin, "page"))
	}

	target := opener(`for page; do :; done
while [ ! -e "$page" ]; do sleep 0.1; done
: > "$page.closed"
`)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := platform.OpenWithSystem(ctx, target); err != nil {
		t.Fatalf("it still runs, and that counts as failed: %v", err)
	}
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(target + ".closed"); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal("the opener was ended")
		}
	}

	if err := platform.OpenWithSystem(t.Context(), opener("exit 3\n")); err == nil {
		t.Error("an opener that fails counts as one that worked")
	}
}
