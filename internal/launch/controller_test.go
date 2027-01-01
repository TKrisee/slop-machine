package launch

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

func launchFolder(t *testing.T, files map[string]string) store.LaunchTarget {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return store.LaunchTarget{ProjectID: "fixture", Folder: root}
}

func TestOpenLaunchOpensTheNamedFile(t *testing.T) {
	target := launchFolder(t, map[string]string{"site/index.html": "<p>fixture</p>"})
	target.Spec = &store.LaunchSpec{Kind: "open", Path: "site/index.html"}
	c := New()
	defer c.Close()
	opened := ""
	c.open = func(_ context.Context, file string) error { opened = file; return nil }
	if _, err := c.Launch(t.Context(), target); err != nil || opened != filepath.Join(target.Folder, "site/index.html") {
		t.Fatalf("file not opened: %v, %q", err, opened)
	}
	target.Spec = &store.LaunchSpec{Kind: "open", Path: "missing.html"}
	if _, err := c.Launch(t.Context(), target); err == nil {
		t.Fatal("a missing file was reported as opened")
	}
}

// A program that this computer can't start is shown in its folder, and the
// button says so.
func TestOpenLaunchShowsAProgramForAnotherSystem(t *testing.T) {
	system, start := "windows", "MZ\x90\x00"
	if runtime.GOOS == system {
		system, start = "linux", "\x7fELF"
	}
	target := launchFolder(t, map[string]string{"Finished/Tower/Tower.exe": start})
	target.Spec = &store.LaunchSpec{Kind: "open", Path: "Finished/Tower/Tower.exe"}
	c := New()
	defer c.Close()
	opened := ""
	c.open = func(_ context.Context, file string) error { opened = file; return nil }
	if _, err := c.Launch(t.Context(), target); err != nil || opened != filepath.Join(target.Folder, "Finished", "Tower") {
		t.Errorf("its folder isn't open: %v, %q", err, opened)
	}
	if got := target.Preview(); got.System != system || got.Label != "Open the folder" {
		t.Errorf("the button says %+v", got)
	}
}

// The opener on Linux starts no program, so the app does it. This one only
// looks like a program, so it can't start anywhere.
func TestOpenLaunchStartsALinuxProgramItself(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("another system shows it in its folder")
	}
	target := launchFolder(t, map[string]string{"Finished/Tower/tower": "\x7fELF"})
	target.Spec = &store.LaunchSpec{Kind: "open", Path: "Finished/Tower/tower"}
	c := New()
	defer c.Close()
	c.open = func(_ context.Context, file string) error { t.Errorf("%s went to the opener", file); return nil }
	if _, err := c.Launch(t.Context(), target); err == nil || !strings.Contains(err.Error(), "start ") {
		t.Fatalf("it wasn't started: %v", err)
	}
}

// A program with a window of its own has no URL: it just starts, and one that
// can't says why.
func TestRunLaunchWithoutAURLStartsTheProgram(t *testing.T) {
	target := launchFolder(t, nil)
	target.Spec = &store.LaunchSpec{Kind: "run", Command: []string{"sh", "-c", "echo played > played.txt; echo no display >&2; exit 3"}}
	c := New()
	defer c.Close()
	if _, err := c.Launch(t.Context(), target); err == nil || !strings.Contains(err.Error(), "no display") {
		t.Fatalf("a program that failed at once: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target.Folder, "played.txt")); err != nil {
		t.Fatal("the program didn't run in the project folder")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	return port
}

// The server listens only where HOST and PORT say and serves the folder it
// runs in, so an answer proves the command ran in the project folder with them.
func TestRunLaunchStartsTheLeadsCommandAndStopsIt(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	target := launchFolder(t, map[string]string{"index.html": "<p>fixture</p>"})
	addr := fmt.Sprintf("http://127.0.0.1:%d/", freePort(t))
	server := "import http.server, os\nhttp.server.HTTPServer((os.environ['HOST'], int(os.environ['PORT'])), http.server.SimpleHTTPRequestHandler).serve_forever()"
	target.Spec = &store.LaunchSpec{Kind: "run", Command: []string{python, "-c", server}, URL: addr}
	c := New()
	defer c.Close()
	started, err := c.Launch(t.Context(), target)
	if err != nil || !started.Running || started.URL != addr {
		t.Fatalf("launch failed: %+v %v", started, err)
	}
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get(addr + "index.html")
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("project URL did not answer: %v", err)
	}
	_ = response.Body.Close()
	if !c.Status(target.ProjectID).Running {
		t.Fatal("running launch not reported")
	}
	c.Stop(target.ProjectID)
	if c.Status(target.ProjectID).Running {
		t.Fatal("launch did not stop")
	}
	if response, err := client.Get(addr); err == nil {
		_ = response.Body.Close()
		t.Fatal("project server still answers after stop")
	}
}

func TestRunLaunchReportsACommandThatExits(t *testing.T) {
	target := launchFolder(t, nil)
	target.Spec = &store.LaunchSpec{Kind: "run", Command: []string{"sh", "-c", "echo port already in use >&2; exit 3"},
		URL: fmt.Sprintf("http://127.0.0.1:%d/", freePort(t))}
	c := New()
	defer c.Close()
	if _, err := c.Launch(t.Context(), target); err == nil || !strings.Contains(err.Error(), "port already in use") {
		t.Fatalf("exit was not reported with the command's own output: %v", err)
	}
	if c.Status(target.ProjectID).Running {
		t.Fatal("exited command reported as running")
	}
}
