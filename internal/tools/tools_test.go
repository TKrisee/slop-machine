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
lock) while read -r line; do case "$line" in
	'"github:customer/sketch" = "latest"') asked=$MISE_GITHUB_TOKEN ;;
	'"github:customer/sketch" = "v1"') asked=${MISE_GITHUB_TOKEN:-theirs} ;;
	'"forgejo:customer/sketch" = { version = "'*'", api_url = "https://127.0.0.1:'*'/api/v1" }') asked=$MISE_FORGEJO_TOKEN ;;
	esac; done < mise.toml
	test "$asked" = theirs || { echo "HTTP status 404" >&2; exit 1; }
	test "$MISE_PROVENANCE_API_FAILURES_FATAL" = 0 || { echo "attestation API query failed: 403" >&2; exit 1; }
	test ! -e mise.lock || had="# $4"
	{ echo "$had"; while read -r line; do echo "$line"; done < "$MISE_DATA_DIR/$3.lock"; } > mise.lock ;;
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
// also on a computer that has no key to it. The key goes to that host only.
func TestAServerFromARepository(t *testing.T) {
	t.Run("GitHub", func(t *testing.T) { aServerFromARepository(t, "github:", "", "theirs") })
	t.Run("an own Forgejo", func(t *testing.T) { aServerFromARepository(t, "forgejo:SITE/", "theirs", "for GitHub") })
}

// Go itself sends a key on to an address under the host's.
func TestAKeyStaysAtItsHost(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "example.com" {
			http.Redirect(w, r, "https://files.example.com/", http.StatusFound)
		} else if r.Header.Get("Authorization") != "" {
			http.Error(w, "it came along", http.StatusForbidden)
		}
	}))
	defer server.Close()
	client.Transport = server.Client().Transport
	defer func() { client.Transport = nil }()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer theirs")
	if body, err := platform.Get(client, request); err != nil {
		t.Error(err)
	} else {
		body.Close()
	}
}

func TestWhereARepositoryIs(t *testing.T) {
	for from, want := range map[string]string{
		"github:owner/name@v1.2.0":                  "api.github.com owner/name v1.2.0",
		"gitlab:group/subgroup/name":                "gitlab.com group/subgroup/name ",
		"gitlab:our.group/name":                     "gitlab.com our.group/name ",
		"gitlab:git.example.com/group/sub/name":     "git.example.com group/sub/name ",
		"forgejo:git.example.com:8443/owner/name@1": "git.example.com:8443 owner/name 1",
		"github:git.example.com/owner/name":         "",
		"github:https://github.com/owner/name":      "",
		"bitbucket:owner/name":                      "",
		"gitlab:name":                               "",
	} {
		r, err := parse(from)
		if got := r.site + " " + r.path + " " + r.tag; err == nil && got != want || (err != nil) != (want == "") {
			t.Errorf("%s is %q, %v", from, got, err)
		}
	}
}

func aServerFromARepository(t *testing.T, where, key, signIn string) {
	files := map[string][]byte{}
	serve := func(authorization string) string {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if file := files[r.URL.Path]; file == nil || r.Header.Get("Authorization") != authorization {
				http.NotFound(w, r)
			} else {
				_, _ = w.Write(file)
			}
		}))
		t.Cleanup(server.Close)
		client.Transport = server.Client().Transport
		return server.URL
	}
	gitHub := hosts["github"]
	t.Cleanup(func() { client.Transport, hosts["github"] = nil, gitHub })
	host, elsewhere := serve("Bearer theirs"), serve("")
	site := strings.TrimPrefix(host, "https://")
	here := gitHub
	here.site = site
	hosts["github"] = here
	from := strings.ReplaceAll(where, "SITE", site) + "customer/sketch"
	name, _, _ := strings.Cut(from, ":")
	main, helper := withInstaller(t, filepath.Join(t.TempDir(), "tools")), withInstaller(t, filepath.Join(t.TempDir(), "tools"))
	main.GitHub = func(context.Context) (string, error) { return signIn, nil }
	program := "sketch"
	if runtime.GOOS == "windows" {
		program += ".cmd"
	}
	publish := func(at, version string) {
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
		lock := fmt.Sprintf("checksum = \"sha256:%x\"\nurl = \"https://127.0.0.1/a-page\"\nurl_api = \"%s/%s\"\n", sha256.Sum256(file), at, version)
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
		here, err := main.Unpacked(t.Context(), from, key, nil, nil)
		there, thereErr := helper.Unpacked(t.Context(), from, "", func(ctx context.Context, from, system string) (string, error) {
			return main.Release(ctx, from, key, system)
		}, fetch)
		for _, path := range []string{here, there} {
			if text, readErr := os.ReadFile(path); string(text) != version || filepath.Base(path) != program {
				t.Errorf("%s is %q instead of %s: %v", path, text, version, errors.Join(err, thereErr, readErr))
			}
		}
	}
	publish(host, "one")
	has("one")
	publish(host, "two")
	has("one")
	later := func(tools *Tools, after time.Duration) {
		for name, one := range tools.assets {
			one.Found, one.Read = one.Found.Add(-after), one.Read.Add(-after)
			tools.assets[name] = one
		}
	}
	// Without a digest from the host, a look downloads the file unless it has the
	// notes of the last one, which count for a day.
	notes := func() bool { return strings.Contains(main.assets[from+" "+system].Notes, "# --bump") }
	later(main, lookAgain)
	has("two")
	if hosts[name].digests == notes() {
		t.Errorf("the notes of the last look are used for %s: %t", name, hosts[name].digests)
	}
	later(main, lookAtTag)
	if has("two"); notes() {
		t.Error("the notes of the last look are used after a day")
	}
	publish(elsewhere, "three") // where the key may not go
	later(main, lookAgain)
	has("three")
	again, err := Open(t.Context(), main.dir)
	if err != nil {
		t.Fatal(err)
	}
	// The same release is there twice when they give it a tag. The key opens it.
	pinned := asset{URL: host + "/two", Sum: fmt.Sprintf("%x", sha256.Sum256(files["/two"])), Found: time.Now()}
	for i := range 20 {
		again.assets[fmt.Sprintf("%s@v%d %s", from, i, system)] = pinned
		again.keys[fmt.Sprintf("%s@v%d", from, i)] = "one that ran out"
	}
	if sum, err := again.Release(t.Context(), from+"@v7", key, system); err != nil {
		t.Error(err)
	} else if name != "github" {
		if err := again.fetch(t.Context(), sum, filepath.Join(t.TempDir(), "file")); err != nil {
			t.Error("a key isn't used:", err)
		}
	}
	later(again, lookAgain)
	if here, err := again.Unpacked(t.Context(), from, "", nil, nil); err != nil || !strings.Contains(here, "sketch-three") { // it has no sign-in now, like without a network
		t.Errorf("after a restart it is %q, %v", here, err)
	}
	if kept, _ := filepath.Glob(filepath.Join(main.dir, "releases", "*", "*", "*", program)); len(kept) != 1 || !strings.Contains(kept[0], "sketch-three") {
		t.Errorf("after a restart there is %q", kept)
	}
	if _, err := main.Release(t.Context(), from, key, "other-system"); err == nil {
		t.Error("there is a file for a system without one")
	}
	if _, err := main.Release(t.Context(), name+":customer/other", key, system); err == nil || !strings.Contains(err.Error(), "Settings > MCP servers") {
		t.Errorf("a repository that the host doesn't show: %v", err)
	}
	// Other files in a release with a tag count soon, unless a look costs too much.
	tagged := func(version string) {
		t.Helper()
		if sum, err := main.Release(t.Context(), from+"@v1", key, system); err != nil || sum != fmt.Sprintf("%x", sha256.Sum256(files["/"+version])) {
			t.Errorf("the release with a tag isn't %s: %v", version, err)
		}
	}
	tagged("three")
	publish(host, "four")
	if later(main, lookAgain); name == "github" {
		tagged("four")
	} else {
		tagged("three")
	}
	signIn = ""
	publish(host, "five")
	if later(main, lookAgain); name == "github" {
		tagged("four")
	}
	later(main, lookAtTag)
	tagged("five")
}
