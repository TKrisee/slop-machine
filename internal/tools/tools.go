// Package tools installs developer programs that aren't on the computer, such
// as Node.js or Godot. mise does the work: the app gives it one folder, the
// only one it can write to and only while it installs, and puts what it
// installed on the app's PATH.
package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/fence"
	"github.com/TKrisee/slop-machine/internal/platform"
)

// The mise release the app downloads when the first program is asked for,
// with the checksums its maker publishes in SHASUMS256.txt.
const release = "https://github.com/jdx/mise/releases/download/v2026.12.16/mise-v2026.12.16-"

var installers = map[string][2]string{
	"darwin/arm64":  {"macos-arm64.tar.gz", "3ec9e272d3ece7deaa1170ffd962bea577cd5ed48ee26dcc1b7f7e821549824b"},
	"darwin/amd64":  {"macos-x64.tar.gz", "934b31d4a875680fc4e1c5fb18b7328912c37f96e91473371e51a1f7bf0a9494"},
	"linux/arm64":   {"linux-arm64.tar.gz", "884853a17131ca2ea2de6c418d5ac1c7307ac298203d18cb2e3444226ea297fc"},
	"linux/amd64":   {"linux-x64.tar.gz", "93ceecf987ea3d09a4fc609ffca05e1d9ec2e368f2e6615c85003d9cb1bdc041"},
	"windows/arm64": {"windows-arm64.zip", "a6321c458612991f5dd799633f2f2c9b7f962a5a1fde0800c99ff71213cbe3ea"},
	"windows/amd64": {"windows-x64.zip", "ae81de5ebda7814c01562091dddf047068d65a78d4dc3517445b7ada71172619"},
}

// A name is one of mise's own list, maybe with a version, such as node@22. A
// name with a source in it, such as github:someone/something, could be
// anybody's program.
var plain = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*(@[A-Za-z0-9._+-]+)?$`)

// Tools is the folder with the programs the app installed.
type Tools struct {
	// GitHub is the customer's sign-in there, or "" without one.
	GitHub func(context.Context) (token string, err error)

	dir     string
	assets  map[string]asset   // by repository and system
	keys    map[string]string  // to the private repositories, never written down
	wanted  map[string]string  // which of the assets somebody asked for last, by SHA-256
	once    singleflight.Group // a release looked up or downloaded for several sessions
	busy    chan struct{}      // one change to the folder at a time
	mu      sync.Mutex
	allowed map[string]string // what the customer said yes to, and the version that all of their computers get of it, "" until one needs it
}

// Open puts what the app installed before on its PATH.
func Open(ctx context.Context, dir string) (*Tools, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dir, err := fence.Folder(dir)
	if err != nil {
		return nil, err
	}
	dropOld(dir)
	_ = os.RemoveAll(filepath.Join(dir, "tmp"))
	if err := fence.Close(dir); err != nil { // the app ended while it installed something
		slog.Warn("the folder with the installed programs stays open for writing", "error", err)
	}
	t := &Tools{dir: dir, busy: make(chan struct{}, 1), allowed: map[string]string{}, assets: map[string]asset{}, keys: map[string]string{}, wanted: map[string]string{}}
	if data, err := os.ReadFile(t.yes()); err == nil {
		_ = json.Unmarshal(data, &t.allowed) // else the app asks again
	}
	if data, err := os.ReadFile(t.known()); err == nil {
		_ = json.Unmarshal(data, &t.assets)
	}
	if _, err := os.Stat(t.mise()); err != nil {
		return t, nil // nothing was installed yet
	}
	if err := t.usePath(ctx); err != nil {
		slog.Warn("the programs the app installed can't be used", "error", err)
	}
	return t, nil
}

// Find says whether a program is on this computer, and what it answers to
// --version. The error says why the app can't install it.
func (t *Tools) Find(ctx context.Context, name string) (string, error) {
	if !plain.MatchString(name) { // a path would run a file of an agent's below
		return "", fmt.Errorf("%q isn't a name the app can install; give a program's plain name, such as godot or node@22", name)
	}
	command, _, _ := strings.Cut(name, "@")
	found := command + " isn't on this computer."
	if path, err := exec.LookPath(command); err == nil {
		found = fmt.Sprintf("%s is on this computer: %s, version: %s.", command, path, t.version(ctx, path))
	}
	if err := t.ready(ctx); err != nil {
		return found, err
	}
	if _, err := t.run(ctx, "install", "--dry-run", name); err != nil {
		return found, fmt.Errorf("the app can't install %s: %w", name, err)
	}
	return found + " The app can install it.", nil
}

// Missing reports whether the app may not use a program yet: it hasn't
// installed it, and the customer hasn't allowed that.
func (t *Tools) Missing(ctx context.Context, name string) bool {
	t.mu.Lock()
	_, allowed := t.allowed[name]
	t.mu.Unlock()
	return !allowed && !t.installed(ctx, name)
}

// Allow notes the customer's yes, for all of their computers.
func (t *Tools) Allow(names ...string) {
	for _, name := range names {
		t.note(name, "")
	}
}

// AllowedFolder is in the app's data beside the programs. It belongs in a
// backup, and nothing that is installed can write there.
const AllowedFolder = "allowed"

func (t *Tools) yes() string {
	return filepath.Join(filepath.Dir(t.dir), AllowedFolder, "programs.json")
}

func (t *Tools) note(name, version string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.allowed[name] = cmp.Or(version, t.allowed[name])
	data, err := json.Marshal(t.allowed)
	if err = errors.Join(err, os.MkdirAll(filepath.Dir(t.yes()), 0o700), platform.Replace(t.yes(), data)); err != nil {
		slog.Warn("the app will ask again for a program", "program", name, "error", err)
	}
}

// Exact is a program's name with the one version that all of the customer's
// computers get: the one that is here, or else the newest when it is first
// needed.
func (t *Tools) Exact(ctx context.Context, name string) (string, error) {
	t.mu.Lock()
	version, allowed := t.allowed[name]
	t.mu.Unlock()
	if version == "" {
		if err := t.ready(ctx); err != nil {
			return "", err
		}
		if where, err := t.run(ctx, "where", name); err == nil {
			version, allowed = filepath.Base(where), true // or it wouldn't be here
		} else if version, err = t.run(ctx, "latest", name); err != nil {
			return "", err
		}
		if version == "" {
			return "", fmt.Errorf("there is no %s", name)
		}
		if allowed {
			t.note(name, version)
		}
	}
	command, _, _ := strings.Cut(name, "@")
	return command + "@" + version, nil
}

// Install installs a program in the version that its name says (Exact), or goes
// back to that one.
func (t *Tools) Install(ctx context.Context, name string) error {
	if !plain.MatchString(name) { // it can come from the customer's main computer
		return fmt.Errorf("%q isn't a program's name", name)
	}
	if err := t.ready(ctx); err != nil {
		return err
	}
	free, err := t.lock(ctx)
	if err != nil {
		return err
	}
	defer free()
	where, err := t.run(ctx, "where", name) // for 1.7 it can be 1.7.1
	if err == nil && strings.HasSuffix(name, "@"+filepath.Base(where)) && slices.ContainsFunc(filepath.SplitList(os.Getenv("PATH")), func(dir string) bool { return platform.Inside(where, dir) }) {
		return nil
	}
	_, err = t.run(ctx, "use", "--global", "--pin", name)
	if err = errors.Join(err, fence.Close(t.dir)); err != nil {
		return err
	}
	return t.usePath(ctx)
}

// InstallAll installs what a task needed before, on a computer that goes on from
// a backup: what was delivered may need it to open.
func (t *Tools) InstallAll(ctx context.Context) {
	t.mu.Lock()
	allowed := maps.Clone(t.allowed)
	t.mu.Unlock()
	for name, version := range allowed {
		if version == "" || ctx.Err() != nil { // no task has needed it yet
			continue
		}
		exact, err := t.Exact(ctx, name)
		if err == nil {
			err = t.Install(ctx, exact)
		}
		if err != nil {
			slog.Warn("A program of the backup couldn't be installed", "program", name, "error", err)
		}
	}
}

func (t *Tools) lock(ctx context.Context) (func(), error) {
	select {
	case t.busy <- struct{}{}:
		return func() { <-t.busy }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t *Tools) installed(ctx context.Context, name string) bool {
	if !plain.MatchString(name) {
		return false
	}
	_, err := t.run(ctx, "where", name)
	return err == nil
}

// version is the first line a program of the customer's answers to --version.
// It can't write anything.
func (t *Tools) version(ctx context.Context, path string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Dir, cmd.WaitDelay = t.dir, time.Second
	if err := fence.Apply(cmd); err != nil {
		return "unknown"
	}
	out, _ := cmd.CombinedOutput()
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return cmp.Or(line[:min(len(line), 200)], "unknown")
}

// usePath puts the installed programs first on the app's PATH, which agents,
// commands and checks get from it: the customer wanted them because what was
// there is missing or too old.
func (t *Tools) usePath(ctx context.Context) error {
	out, err := t.run(ctx, "bin-paths")
	if err != nil {
		return err
	}
	// Start on login saves the PATH with the folders of an earlier start.
	own := slices.DeleteFunc(filepath.SplitList(os.Getenv("PATH")), func(dir string) bool { return platform.Inside(t.dir, dir) })
	installed := strings.FieldsFunc(out, func(r rune) bool { return r == '\r' || r == '\n' })
	return os.Setenv("PATH", strings.Join(append(installed, own...), string(os.PathListSeparator)))
}

func (t *Tools) mise() string {
	name := "mise"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(t.dir, "mise", "bin", name)
}

// run runs mise. It sees nothing of the customer's own settings, takes only
// ready-made programs from sources that publish checksums, and never a
// recipe that runs scripts. Only when it installs something can it write
// beside its own temporary folder.
func (t *Tools) run(ctx context.Context, args ...string) (string, error) {
	temp, err := t.temp()
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	return t.runIn(ctx, t.dir, temp, nil, args...)
}

func (t *Tools) temp() (string, error) {
	temps := filepath.Join(t.dir, "tmp")
	if err := os.MkdirAll(temps, 0o700); err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(temps, "")
	if err != nil {
		return "", err
	}
	// It is mise's home too. On Windows it finds no folder for the certificates
	// that it checks a download with when the ones it has are too old, unless a
	// home has the usual folders.
	return temp, checkscratch.MakeHome(temp)
}

func (t *Tools) runIn(ctx context.Context, dir, temp string, env []string, args ...string) (out string, err error) {
	defer debug.Took("mise", "args", args)(&err)
	writes, cache := temp, filepath.Join(temp, "cache")
	if args[0] == "use" {
		writes, cache = t.dir, filepath.Join(t.dir, "cache")
	}
	cmd := exec.CommandContext(ctx, t.mise(), args...)
	cmd.Dir = dir
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + temp, "USERPROFILE=" + temp, "TMPDIR=" + temp, "TMP=" + temp, "TEMP=" + temp,
		"SystemRoot=" + os.Getenv("SystemRoot"),
		"MISE_DATA_DIR=" + t.dir, "MISE_CONFIG_DIR=" + filepath.Join(t.dir, "config"), "MISE_CACHE_DIR=" + cache,
		"MISE_STATE_DIR=" + filepath.Join(t.dir, "state"), "MISE_TMP_DIR=" + temp, "MISE_CEILING_PATHS=" + t.dir,
		"MISE_SYSTEM_CONFIG_DIR=" + filepath.Join(t.dir, "none"), "MISE_SYSTEM_DATA_DIR=" + filepath.Join(t.dir, "none"),
		"MISE_ENABLE_BACKENDS=core,aqua,github,packslip,conda,npm",
		"MISE_BACKENDS_PHP=conda:php", // mise's own PHP is compiled on the computer
		"MISE_YES=1", "MISE_QUIET=1", "MISE_COLOR=0", "MISE_DISABLE_UPDATE_WARNING=1", "MISE_DOWNLOAD_CACHE=0",
	}, env...)
	group := platform.NewGroup(cmd)
	cmd.Cancel = group.End
	if err := fence.Apply(cmd, writes); err != nil {
		return "", err
	}
	var stdout strings.Builder
	stderr := platform.Tail{}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := group.Start(); err != nil {
		return "", err
	}
	err = cmd.Wait()
	_ = group.End()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		text, _ := stderr.Text()
		return "", errors.New(cmp.Or(strings.TrimSpace(text), err.Error()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// ready downloads mise, about 80 MB, unless it is there.
func (t *Tools) ready(ctx context.Context) error {
	if _, err := os.Stat(t.mise()); err == nil {
		return nil
	}
	free, err := t.lock(ctx)
	if err != nil {
		return err
	}
	defer free()
	if _, err := os.Stat(t.mise()); err == nil {
		return nil
	}
	installer, ok := installers[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return errors.New("the app can't install programs on this kind of computer")
	}
	archive := filepath.Join(t.dir, "mise.download")
	defer os.Remove(archive)
	if err := platform.Download(ctx, release+installer[0], installer[1], archive); err != nil {
		return fmt.Errorf("download the installer: %w", err)
	}
	// Unpacked beside its place, so an interrupted run leaves no half of it.
	unpacked := filepath.Join(t.dir, "mise.new")
	if err := platform.Unpack(ctx, archive, unpacked); err != nil {
		return err
	}
	return errors.Join(os.Rename(filepath.Join(unpacked, "mise"), filepath.Join(t.dir, "mise")), os.RemoveAll(unpacked))
}
