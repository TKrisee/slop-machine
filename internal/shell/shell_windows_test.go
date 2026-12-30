package shell

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary is also the shell, as the app is.
func TestShOptions(t *testing.T) {
	for line, want := range map[string]string{
		`bash -lc 'echo login'`:                                              "login",
		`sh -ec 'false; echo on' || echo stopped`:                            "stopped",
		`bash -euo pipefail -c 'false | true; echo on'; :`:                   "",
		`sh -c 'echo "$0 $1"' name first`:                                    "sh first",
		`echo 'echo piped' | sh`:                                             "piped",
		`echo found; ! cat missing`:                                          "found",
		`printf 'echo "$1"\n' > "$TMP/s.sh"; sh "$TMP/s.sh" given`:           "given",
		`grep -c 16-bit < /c/Windows/win.ini`:                                "1",
		`sh -c 'exec > "$TMP/f"; echo kept'; cat "$TMP/f"`:                   "kept",
		"cat <<'E'\n\\\\ \\\\n \\$x /\\\\/g\nE\ncat <<E\n\\\\ \\$x\nE":       "\\\\ \\\\n \\$x /\\\\/g\n\\ $x",
		`/c/Windows/System32/cmd.exe /c 'echo found'`:                        "found",
		`cd /c/Windows/System32 && cd .. && echo "at $(pwd -W)"`:             "at C:/Windows",
		`d=$(mktemp -d "$TMP/x.XXXXXX") && echo kept > "$d/f" && cat "$d/f"`: "kept",
		`f=$(mktemp "$TMP/x.XXXXXX") && test -f "$f" && case "$f" in "$TMP"*x.*X*) ;; "$TMP"*x.*) echo made;; esac`: "made",
		`mkdir "$TMP/XXX" && d=$(mktemp -d -p "$TMP/XXX" x.XXXXXX) && case "$d" in *XXX*x.*) echo x.;; esac`:        "x.",
		`cd "$TMP" && mkdir sub && cd sub && mktemp -d ../x.XXXXXX > ../name && test -d "$(cat ../name)" && ls`:     "",
	} {
		argv, err := Argv(line)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = append(cmd.Environ(), "TMP="+t.TempDir())
		if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s: %q %v", line, out, err)
		}
	}
}

// Git's installer puts only git itself in PATH.
func TestGitsUnixToolsAreFound(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "two words.txt"), []byte("b\na\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for line, want := range map[string]string{
		`printf 'one\ntwo\nthree\n' | head -2 | tail -1 | sed s/w/W/ | grep -c tWo`:   "1",
		`find . -maxdepth 1 -type f -print0 | xargs -0 -r cat | sort -u | tr -d '\n'`: "ab",
		// Their runtime reads arguments a second time.
		`touch a.x b.x && find . -name '*.x' | sort | tr '\n' ,; rm a.x b.x`:      "./a.x,./b.x,",
		`printf '%s\n' "it's {a,b} \"c\" d\\e" | grep -F "it's {a,b} \"c\" d\\e"`: `it's {a,b} "c" d\e`,
		`printf 'x y\n' | awk '{print$2}' | sed 's/y/\\\\/'`:                      `\\`,
		`printenv GIVEN; unset GIVEN; printenv GIVEN || echo unset`:               "1\nunset",
		// Their runtime can't write to a file that Go opened for appending.
		"echo 1 > log; cat >> log <<'E'\n2\nE\necho 3 | sed s/3/4/ >> log; { grep -c 1 log; } >> log; ls missing 2>> log; head -4 log | tr '\\n' ,; grep -c cannot log; rm log": "1,2,4,1,1",
		`cp -a 'two words.txt' c && mv -f c d && ls -1 | tr '\n' ,`: "d,two words.txt,",
	} {
		argv, err := Argv(line)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIVEN=1", "PATH="+filepath.Join(os.Getenv("SystemRoot"), "System32")+string(os.PathListSeparator)+filepath.Dir(git))
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s: %q %v", line, out, err)
		}
	}
}

// Scripts add folders to PATH with colons, as in Git Bash. Everything that was
// found before is found after that too, and what is in the new folder, by the
// programs they start as well.
func TestAScriptCanAddToPath(t *testing.T) {
	dir := t.TempDir()
	unix := "/" + dir[:1] + filepath.ToSlash(dir[2:])
	for name, text := range map[string]string{"tools/given.bat": "@echo given\r\n", "tools/more.sh": "echo more\n", "add.sh": "PATH=\"/usr/bin:$PATH\"\nPATH=\"$PATH:" + unix + "/tools\"\n"} {
		if err := errors.Join(os.MkdirAll(filepath.Join(dir, "tools"), 0o700), os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	for line, want := range map[string]string{
		`source ./add.sh; dirname /a/b; echo x,y | cut -d, -f2; given.bat`:                 "/a y given",
		`source ./add.sh; command -v cut dirname git > found; grep -c . found`:             "3",
		`PATH="$PWD/tools:$PATH" sh -c 'given.bat; dirname /a/b'`:                          "given /a",
		`export PATH="$PWD/tools:$PATH"; cmd.exe /c given.bat; sh -c 'given.bat | tr g d'`: "given diven",
		`PATH=/nowhere; dirname /a/b 2>/dev/null || echo "not there"`:                      "not there",
		`source ./add.sh; command -v given.bat > found; grep -c given found`:               "1",
		`source ./add.sh; echo "it's  two"; f() { return 3; }; f || echo $?`:               "it's two 3",
		`set -e; source ./add.sh; ! false; dirname /a/b`:                                   "/a",
		`source ./add.sh; exec > log; echo kept; exec > log2; cat log > found; exit 0`:     "",
		`source ./add.sh; source more.sh; exec given.bat`:                                  "more given",
		`source ./add.sh; exec given.bat`:                                                  "given",
	} {
		argv, err := Argv(line)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil || strings.Join(strings.Fields(string(out)), " ") != want {
			t.Errorf("%s: %q %v", line, out, err)
		}
	}
}

func TestWhatCannotWorkIsRefused(t *testing.T) {
	for _, line := range []string{
		`echo begun; diff <(echo a) <(echo b)`,
		`echo begun; { echo a; echo b >&2; } 3>&1 1>&2 2>&3 | cat`,
	} {
		argv, err := Argv(line)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(argv[0], argv[1:]...).Output(); err == nil || len(out) != 0 {
			t.Errorf("%s: %q %v", line, out, err)
		}
	}
}

// Windows has 32-bit exit codes, of which the interpreter keeps the last 8.
func TestAFailureStaysAFailure(t *testing.T) {
	argv, err := Argv("cmd.exe /c 'exit 256'")
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 {
		t.Fatalf("%v: %s", err, out)
	}
}
