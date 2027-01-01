package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/update"
)

// releases is a stand-in for GitHub with one release, and programs of the app
// that ask it.
type releases struct {
	t      *testing.T
	build  string // the folder with the programs
	server *httptest.Server
	tag    string
	digest string
	packed []byte
}

func (r *releases) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	switch q.URL.Path {
	case "/releases/latest":
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": r.tag, "html_url": r.server.URL + "/releases/tag/" + r.tag,
			"assets": []map[string]string{{"name": r.name(), "digest": r.digest}}})
	case "/releases/download/" + r.tag + "/" + r.name():
		_, _ = w.Write(r.packed)
	default:
		http.NotFound(w, q)
	}
}

func (r *releases) name() string {
	system := map[string]string{"darwin": "macos-" + runtime.GOARCH + ".zip", "windows": "windows-" + runtime.GOARCH + ".zip", "linux": "linux-" + runtime.GOARCH + ".tar.gz"}
	return "slop-machine-" + r.tag + "-" + system[runtime.GOOS]
}

func run(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, out)
	}
}

// program builds the app, or what stands for one that doesn't start.
func (r *releases) program(tag string, starts bool) string {
	file := filepath.Join(r.build, fmt.Sprintf("%s-%t.exe", tag, starts))
	if starts {
		at := "github.com/TKrisee/slop-machine/internal/"
		run(r.t, "go", "build", "-tags", "sqlite_fts5", "-o", file, "-ldflags", fmt.Sprintf(`-X %[1]sserver.Version=%[2]s -X %[1]supdate.api=%[3]s -X %[1]supdate.home=%[3]s -X '%[1]supdate.madeBy=identifier "slop-machine"'`, at, tag, r.server.URL), ".")
		return file
	}
	source := filepath.Join(r.build, "broken.go")
	if err := os.WriteFile(source, []byte("package main\nimport (\"fmt\"; \"os\")\nfunc main() { if os.Args[1] != \"--version\" { os.Exit(1) }; fmt.Println(\""+tag+"\") }\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	run(r.t, "go", "build", "-o", file, source)
	return file
}

// app lays a program out as a download has it, and returns where the program is.
func (r *releases) app(folder, program string) string {
	place := filepath.Join(folder, map[string]string{"darwin": "Slop Machine.app/Contents/MacOS/slop-machine", "windows": "Slop Machine.exe", "linux": "slop-machine/slop-machine"}[runtime.GOOS])
	data, err := os.ReadFile(program)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(place), 0o755)
	}
	if err == nil {
		err = os.WriteFile(place, data, 0o755)
	}
	if err == nil && runtime.GOOS == "darwin" {
		err = os.WriteFile(filepath.Join(folder, "Slop Machine.app", "Contents", "Info.plist"), []byte(`<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>slop-machine</string><key>CFBundleIdentifier</key><string>slop-machine</string></dict></plist>`), 0o600)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		run(r.t, "codesign", "--force", "--sign", "-", filepath.Join(folder, "Slop Machine.app"))
	}
	return place
}

// offer makes a program the release.
func (r *releases) offer(tag, program string) {
	folder := r.t.TempDir()
	r.app(folder, program)
	file := filepath.Join(r.t.TempDir(), "packed")
	out, err := os.Create(file)
	if err != nil {
		r.t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		zipped := gzip.NewWriter(out)
		pack := tar.NewWriter(zipped)
		err = pack.AddFS(os.DirFS(folder))
		_, _ = pack.Close(), zipped.Close()
	} else {
		pack := zip.NewWriter(out)
		err = pack.AddFS(os.DirFS(folder))
		_ = pack.Close()
	}
	_ = out.Close()
	if err == nil {
		r.packed, err = os.ReadFile(file)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	r.tag, r.digest = tag, fmt.Sprintf("sha256:%x", sha256.Sum256(r.packed))
}

// opened is a page of the running app.
type opened struct {
	t       *testing.T
	address string
	client  http.Client
}

func (o *opened) ask(method, path string) (status update.Status, err error) {
	request, err := http.NewRequest(method, o.address+path, strings.NewReader("{}"))
	if err != nil {
		return status, err
	}
	request.Header.Set("Origin", o.address)
	request.Header.Set("Content-Type", "application/json")
	answer, err := o.client.Do(request)
	if err != nil {
		return status, err
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return status, fmt.Errorf("%s: %s", path, answer.Status)
	}
	return status, json.NewDecoder(answer.Body).Decode(&status)
}

// until asks until the status is as wanted.
func (o *opened) until(what string, as func(update.Status) bool) update.Status {
	o.t.Helper()
	var last update.Status
	var err error
	for range 600 {
		if last, err = o.ask("GET", "/api/update"); err == nil && as(last) {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	o.t.Fatalf("%s: got %+v %+v, %v", what, last, last.Install, err)
	return last
}

func open(t *testing.T, program string) *opened {
	t.Helper()
	data, err := checkscratch.NewTemp("update-", "") // short enough for the launcher's socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(data.Close)
	cmd := exec.Command(program, "--no-browser", "--data-dir", data.Path)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	said := bufio.NewScanner(out)
	for said.Scan() && !strings.Contains(said.Text(), "/#t=") {
	}
	go func() { _, _ = io.Copy(io.Discard, out) }()
	address, token, _ := strings.Cut(said.Text(), "/#t=")
	if token == "" {
		t.Fatalf("the app gave no link: %v", said.Err())
	}
	o := &opened{t: t, address: address}
	o.client.Jar, _ = cookiejar.New(nil)
	request, _ := http.NewRequest("POST", address+"/api/session", nil)
	request.Header.Set("Origin", address)
	request.Header.Set("Authorization", "Bearer "+token)
	if answer, err := o.client.Do(request); err != nil || answer.StatusCode != http.StatusOK {
		t.Fatalf("no session: %v %v", answer, err)
	}
	t.Cleanup(func() { // whichever version runs by then
		_, _ = o.ask("POST", "/api/quit")
		for range 100 {
			if _, err := o.ask("GET", "/api/update"); err != nil {
				time.Sleep(500 * time.Millisecond) // it still closes its files
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return o
}

func TestTheAppReplacesItself(t *testing.T) {
	r := &releases{t: t, build: t.TempDir()}
	r.server = httptest.NewServer(r)
	t.Cleanup(r.server.Close)
	next, broken := r.program("v0.9.1", true), r.program("v0.9.2", false)
	folder := filepath.Join(t.TempDir(), "My apps")
	program := r.app(folder, r.program("v0.9.0", true))
	page := open(t, program)
	failed := func(s update.Status) bool { return s.Install != nil && s.Install.Step == "failed" }
	install := func() {
		t.Helper()
		if _, err := page.ask("POST", "/api/update/install"); err != nil {
			t.Fatal(err)
		}
	}

	r.offer("v0.9.1", next)
	right := r.digest
	r.digest = "sha256:" + strings.Repeat("0", 64)
	install()
	if got := page.until("a wrong checksum", failed); got.Current != "v0.9.0" || !strings.Contains(got.Install.Problem, "thrown away") {
		t.Fatalf("got %+v %+v", got, got.Install)
	}
	if _, err := os.Stat(filepath.Join(folder, ".slop-machine-update")); err == nil {
		t.Fatal("the refused download is still there")
	}

	r.digest = right
	install()
	page.until("the new version", func(s update.Status) bool { return s.Current == "v0.9.1" && s.Install == nil })
	// The old one makes sure that the new one stays.
	time.Sleep(6 * time.Second)

	r.offer("v0.9.2", broken)
	install()
	if got := page.until("a version that doesn't start", failed); got.Current != "v0.9.1" || !strings.Contains(got.Install.Problem, "old one is back") {
		t.Fatalf("got %+v %+v", got, got.Install)
	}
	if out, err := exec.Command(program, "--version").Output(); err != nil || strings.TrimSpace(string(out)) != "v0.9.1" {
		t.Fatalf("the app's place has %q, %v", out, err)
	}
}
