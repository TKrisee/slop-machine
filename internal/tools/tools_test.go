package tools

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/fence"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/shell/shelltest"
)

// fakeInstaller is a stand-in for mise that knows only godot, of which a newer
// one comes out with the file newer. What it installs is a program that writes
// a file. As mise, it needs the usual folders of a home on Windows.
const fakeInstaller = `case "$1" in
where) case "$2" in *@*) version=${2#*@} ;; *) version= ;; esac
  cd "installs/${2%@*}/$version"* && pwd ;;
install) test "${3%@*}" = godot || { echo "$3 not found" >&2; exit 1; } ;;
latest) test "${2%@*}" = godot || { echo "$2 not found" >&2; exit 1; }
  case "$2" in godot@3) echo 3.6 ;; *@*) echo "${2#*@}" ;; *) if test -e newer; then echo 4.9; else echo 4.8; fi ;; esac ;;
use)
	test -z "$SystemRoot$SYSTEMROOT" || test -d "$USERPROFILE/AppData/Local" -a -d "$USERPROFILE/AppData/Roaming" || { echo "no folder for its certificates" >&2; exit 1; }
	echo "$*" >> calls
	to="${4%@*}/${4#*@}"
	mkdir -p "installs/$to"
	cp program/* "installs/$to"
	test "${4%@*}" = godot || { echo "$4 is broken" >&2; exit 1; }
	echo "$to" > used ;;
bin-paths) echo "$PWD/installs/$(cat used)" ;;
lock) while read -r line; do test "$line" != '"github:customer/sketch" = "latest"' || asked=1; done < mise.toml
	test "$asked$MISE_GITHUB_TOKEN" = 1theirs || { echo "HTTP status 404" >&2; exit 1; }
	test "$MISE_PROVENANCE_API_FAILURES_FATAL" = 0 || { echo "attestation API query failed: 403" >&2; exit 1; }
	while read -r line; do echo "$line"; done < "$MISE_DATA_DIR/$3.lock" > mise.lock ;;
esac
`

func withInstaller(t *testing.T, dir string) *Tools {
	t.Helper()
	tools, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	for path, script := range map[string]string{strings.TrimSuffix(tools.mise(), ".exe"): fakeInstaller, filepath.Join(tools.dir, "program", "godot"): "echo written > \"$1\"\n"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := shelltest.Program(path, script); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", os.Getenv("PATH")) // which installing changes
	return tools
}

// The app and the operator can use an installed program like any other one. An
// agent's command can't change it, or write more with it than without it.
func TestOnlyAnInstallationCanWriteWhereTheProgramsAre(t *testing.T) {
	t.Setenv("PATH", strings.Join([]string{"/usr/bin", "/bin"}, string(os.PathListSeparator)))
	folder := func() string { // in no temp folder: on Linux every command can add files to /tmp
		caches, err := os.UserCacheDir()
		if err == nil {
			err = os.MkdirAll(caches, 0o700)
		}
		dir, tempErr := os.MkdirTemp(caches, "slop-machine-tools-")
		if err = errors.Join(err, tempErr); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	tools := withInstaller(t, folder())
	try := func(when, program string) {
		t.Helper()
		writes := func(path string, agentsIn ...string) bool {
			cmd := exec.Command(program, filepath.ToSlash(path))
			if cmd.Dir = filepath.Dir(path); agentsIn != nil {
				if err := fence.Apply(cmd, agentsIn...); err != nil {
					t.Fatal(err)
				}
			}
			_, _ = cmd.CombinedOutput()
			data, _ := os.ReadFile(path)
			return string(data) == "written\n"
		}
		own, other := folder(), folder()
		if !writes(filepath.Join(other, "of-the-app")) {
			t.Errorf("%s: the program can't write when the app starts it", when)
		}
		if !writes(filepath.Join(own, "file"), own) {
			t.Errorf("%s: the program can't write in the folder of the agent that starts it", when)
		}
		for _, path := range []string{filepath.Join(other, "of-an-agent"), filepath.Join(filepath.Dir(program), "new"), filepath.Join(tools.dir, "used"), filepath.Join(tools.dir, "new"), filepath.Join(tools.dir, "tmp", "new")} {
			if writes(path, own) {
				t.Errorf("%s: an agent's command could write %s", when, path)
			}
		}
	}
	if err := tools.Install(t.Context(), "godot@4.8"); err != nil {
		t.Fatal(err)
	}
	program, err := exec.LookPath("godot")
	if err != nil || !platform.Inside(tools.dir, program) {
		t.Fatalf("the program is %q: %v", program, err)
	}
	try("after an installation", program)
	if err := tools.Install(t.Context(), "unity@6"); err == nil || !strings.Contains(err.Error(), "unity@6 is broken") {
		t.Fatalf("a broken installation says %v", err)
	}
	try("what a broken one left", filepath.Join(tools.dir, "installs", "unity", "6", filepath.Base(program)))
	if err := fence.Apply(exec.Command(tools.mise()), tools.dir); err != nil { // an app that ended in the middle of one
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), tools.dir); err != nil {
		t.Fatal(err)
	}
	try("after the app's next start", program)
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
// program later gets the same one, also one that goes on from a backup.
func TestAllComputersGetTheSameVersion(t *testing.T) {
	tools := withInstaller(t, filepath.Join(t.TempDir(), "tools"))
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
	helper := withInstaller(t, filepath.Join(t.TempDir(), "tools"))
	if err := helper.Install(t.Context(), "godot@4.8"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(helper.dir, "installs", "godot", "4.8")); err != nil {
		t.Fatal(err)
	}
	if exact, err := helper.Exact(t.Context(), "godot"); err != nil || exact != "godot@4.8" { // an older app didn't note the yes
		t.Fatalf("what is installed is %q, %v", exact, err)
	}
	if err := os.RemoveAll(helper.dir); err != nil { // a backup doesn't have the programs
		t.Fatal(err)
	}
	helper = withInstaller(t, helper.dir)
	if helper.InstallAll(t.Context()); helper.Missing(t.Context(), "godot") || !helper.installed(t.Context(), "godot@4.8") {
		t.Fatal("what was there isn't installed again")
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

// A server of the customer's own comes from their repository's newest release,
// also on a computer that has no sign-in to GitHub.
func TestAServerFromARepository(t *testing.T) {
	files := map[string][]byte{}
	gitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if file := files[r.URL.Path]; file == nil || r.Header.Get("Authorization") != "Bearer theirs" {
			http.NotFound(w, r)
		} else {
			_, _ = w.Write(file)
		}
	}))
	defer gitHub.Close()
	main, helper := withInstaller(t, filepath.Join(t.TempDir(), "tools")), withInstaller(t, filepath.Join(t.TempDir(), "tools"))
	main.GitHub = func(context.Context) (string, error) { return "theirs", nil }
	program := "sketch"
	if runtime.GOOS == "windows" {
		program += ".cmd"
	}
	publish := func(version string) {
		t.Helper()
		dir := t.TempDir()
		err := errors.Join(os.Mkdir(filepath.Join(dir, "sketch-"+version), 0o700), os.WriteFile(filepath.Join(dir, "sketch-"+version, program), []byte(version), 0o700))
		pack := exec.Command("tar", "-czf", "release", "sketch-"+version)
		pack.Dir = dir
		err = errors.Join(err, pack.Run())
		file, readErr := os.ReadFile(filepath.Join(dir, "release"))
		if err := errors.Join(err, readErr); err != nil {
			t.Fatal(err)
		}
		files["/"+version] = file
		lock := fmt.Sprintf("checksum = \"sha256:%x\"\nurl = \"https://127.0.0.1/a-page\"\nurl_api = \"%s/%s\"\n", sha256.Sum256(file), gitHub.URL, version)
		if err := os.WriteFile(filepath.Join(main.dir, system+".lock"), []byte(lock), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fetch := func(ctx context.Context, sum, path string) error {
		file, err := main.Archive(ctx, sum)
		if err != nil {
			return err
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		return errors.Join(err, os.WriteFile(path, data, 0o600))
	}
	has := func(version string) {
		t.Helper()
		here, err := main.Unpacked(t.Context(), "customer/sketch", nil, nil)
		there, thereErr := helper.Unpacked(t.Context(), "customer/sketch", main.Release, fetch)
		for _, path := range []string{here, there} {
			if text, readErr := os.ReadFile(path); string(text) != version || filepath.Base(path) != program {
				t.Errorf("%s is %q instead of %s: %v", path, text, version, errors.Join(err, thereErr, readErr))
			}
		}
	}
	publish("one")
	has("one")
	publish("two")
	has("one")
	later := func(tools *Tools) {
		for key, one := range tools.assets {
			one.Found = time.Now().Add(-lookAgain)
			tools.assets[key] = one
		}
	}
	later(main)
	has("two")
	again, err := Open(t.Context(), main.dir)
	if err != nil {
		t.Fatal(err)
	}
	later(again)
	if here, err := again.Unpacked(t.Context(), "customer/sketch", nil, nil); err != nil || !strings.Contains(here, "sketch-two") { // it has no sign-in now, like without a network
		t.Errorf("after a restart it is %q, %v", here, err)
	}
	if kept, _ := filepath.Glob(filepath.Join(main.dir, "releases", "*", "*", "*", program)); len(kept) != 1 || !strings.Contains(kept[0], "sketch-two") {
		t.Errorf("after a restart there is %q", kept)
	}
	if _, err := main.Release(t.Context(), "customer/sketch", "other-system"); err == nil {
		t.Error("there is a file for a system without one")
	}
	if _, err := main.Release(t.Context(), "customer/other", system); err == nil || !strings.Contains(err.Error(), "Settings > MCP servers") {
		t.Errorf("a repository that GitHub doesn't show: %v", err)
	}
}
