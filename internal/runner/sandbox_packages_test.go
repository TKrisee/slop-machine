package runner

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/shell/shelltest"
)

func TestACLISaysWhatItsSandboxLacks(t *testing.T) {
	for _, test := range []struct{ there, codex, claude string }{
		{"", "with your system’s package manager", "needs bubblewrap and socat"},
		{"apt", "`sudo apt install bubblewrap`", "`sudo apt install bubblewrap socat`"},
		{"pacman bwrap", "", "`sudo pacman -S --needed socat`"},
		{"apt bwrap socat", "", ""},
	} {
		bin := t.TempDir()
		t.Setenv("PATH", bin)
		for _, name := range strings.Fields(test.there) {
			if _, err := shelltest.Program(filepath.Join(bin, name), ""); err != nil {
				t.Fatal(err)
			}
		}
		for name, want := range map[string]string{"codex": test.codex, "claude": test.claude} {
			if got := SandboxLacks(name); !strings.Contains(got, want) || (got == "") != (want == "") {
				t.Errorf("with %q %s says %q", test.there, name, got)
			}
		}
	}
}
