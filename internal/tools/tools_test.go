package tools

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/shell/shelltest"
)

// fakeInstaller is a stand-in for mise that knows only godot, of which a newer
// one comes out with the file newer.
const fakeInstaller = `echo "$*" >> calls
case "$1" in
where) case "$2" in *@*) version=${2#*@} ;; *) version= ;; esac
  cd "installs/${2%@*}/$version"* && pwd ;;
install) test "${3%@*}" = godot || { echo "$3 not found" >&2; exit 1; } ;;
latest) test "${2%@*}" = godot || { echo "$2 not found" >&2; exit 1; }
  case "$2" in godot@3) echo 3.6 ;; *@*) echo "${2#*@}" ;; *) if test -e newer; then echo 4.9; else echo 4.8; fi ;; esac ;;
use) mkdir -p "installs/${4%@*}/${4#*@}"; echo "${4%@*}/${4#*@}" > used ;;
bin-paths) echo "$PWD/installs/$(cat used)" ;;
esac
`

func withInstaller(t *testing.T, dir string) *Tools {
	t.Helper()
	tools, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(tools.mise()), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := shelltest.Program(strings.TrimSuffix(tools.mise(), ".exe"), fakeInstaller); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", os.Getenv("PATH")) // which installing changes
	return tools
}

func TestInstalledProgramsComeFirstOnThePath(t *testing.T) {
	tools := withInstaller(t, filepath.Join(t.TempDir(), "with space"))
	t.Setenv("PATH", strings.Join([]string{filepath.Join(tools.dir, "installs", "older"), "/usr/bin", "/bin"}, string(os.PathListSeparator)))

	if found, err := tools.Find(t.Context(), "nosuch"); err == nil || !strings.Contains(found, "isn't on this computer") || !strings.Contains(err.Error(), "nosuch not found") {
		t.Fatalf("an unknown name: %q %v", found, err)
	}
	script := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ran > \"$0.ran\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"github:someone/godot", "../godot", "--help", "godot mise", script} {
		if _, err := tools.Find(t.Context(), name); err == nil {
			t.Errorf("%q was taken as a program's name", name)
		}
	}
	if _, err := os.Stat(script + ".ran"); err == nil {
		t.Fatal("looking for a program ran a file")
	}
	if !tools.Missing(t.Context(), "godot") {
		t.Fatal("godot may be installed before the customer allowed it")
	}
	tools.Allow("godot")
	if tools.Missing(t.Context(), "godot") {
		t.Fatal("the customer's yes was lost")
	}
	// The second time it is there, and after another version it comes back.
	for _, name := range []string{"godot@4.8", "godot@4.8", "godot@4.8.1", "godot@4.8"} {
		if err := tools.Install(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{filepath.ToSlash(filepath.Join(tools.dir, "installs", "godot", "4.8")), "/usr/bin", "/bin"}
	if got := filepath.SplitList(filepath.ToSlash(os.Getenv("PATH"))); !slices.Equal(got, want) {
		t.Fatalf("PATH is %q, want %q", got, want)
	}
	calls, err := os.ReadFile(filepath.Join(tools.dir, "calls"))
	if err != nil || strings.Count(string(calls), "use --global --pin godot@4.8\n") != 2 {
		t.Fatalf("installed when it was there: %s %v", calls, err)
	}
}

// The customer's yes and the version last: another computer that needs the
// program later gets the same one.
func TestAllComputersGetTheSameVersion(t *testing.T) {
	tools := withInstaller(t, t.TempDir())
	tools.Allow("godot")
	if exact, err := tools.Exact(t.Context(), "godot"); err != nil || exact != "godot@4.8" {
		t.Fatalf("the newest is %q, %v", exact, err)
	}
	if err := os.WriteFile(filepath.Join(tools.dir, "newer"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := Open(t.Context(), tools.dir)
	if err != nil {
		t.Fatal(err)
	}
	if exact, err := again.Exact(t.Context(), "godot"); err != nil || exact != "godot@4.8" || again.Missing(t.Context(), "godot") {
		t.Fatalf("after a restart it is %q, %v", exact, err)
	}
	helper := withInstaller(t, t.TempDir())
	if err := helper.Install(t.Context(), "godot@4.8"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(helper.dir, "installs", "godot", "4.8")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../godot", "--help"} {
		if err := helper.Install(t.Context(), name); err == nil {
			t.Errorf("%q was installed", name)
		}
	}
	if exact, err := helper.Exact(t.Context(), "nosuch"); err == nil {
		t.Errorf("there is no such program, and it is %q", exact)
	}
}
