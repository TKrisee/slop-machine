package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// An MCP server that is in no public list, such as one of the customer's own,
// can come from the files of a repository's releases on GitHub. mise finds the
// file for a system. Only the main computer asks GitHub, with the customer's
// sign-in there. The others get the file from it.

// source is a repository and maybe a release's tag: owner/name@v1.2.0.
var source = regexp.MustCompile(`^([\w-]+)/([\w.-]+)(@[\w.+-]+)?$`)

// system is this computer in mise's words.
var system = strings.NewReplacer("darwin", "macos", "amd64", "x64").Replace(runtime.GOOS + "-" + runtime.GOARCH)

// asset is the file of a release for one system.
type asset struct {
	URL, Sum string
	Found    time.Time
}

// lookAgain is when the app looks for a newer release, and lookAtTag when it looks
// whether the files of one with a tag are still the same. Without a sign-in GitHub
// answers only 60 questions in an hour, and one look takes three or four.
const lookAgain, lookAtTag = 10 * time.Minute, 24 * time.Hour

// Release finds the file for a system, such as windows-x64, in the newest
// release of a repository, or in the one that from names, and gives its SHA-256.
func (t *Tools) Release(ctx context.Context, from, system string) (string, error) {
	key := from + " " + system
	sum, err, _ := t.once.Do(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute) // others wait for it too
		defer cancel()
		t.mu.Lock()
		known := t.assets[key]
		t.mu.Unlock()
		after := lookAgain
		if strings.Contains(from, "@") {
			after = lookAtTag
		}
		if known.Sum != "" && time.Since(known.Found) < after {
			return known.Sum, nil
		}
		found, err := t.look(ctx, from, system)
		if err != nil && known.Sum != "" {
			slog.Warn("GitHub can't be asked for a newer release", "repository", from, "error", err)
			found = known
		} else if err != nil {
			return "", err
		} else if found.Sum == "" || found.URL == "" {
			return "", fmt.Errorf("the release of %s has no file for %s", from, system)
		}
		found.Found = time.Now()
		t.mu.Lock()
		defer t.mu.Unlock()
		t.assets[key] = found
		data, err := json.Marshal(t.assets)
		if err = errors.Join(err, os.MkdirAll(filepath.Dir(t.known()), 0o700), platform.Replace(t.known(), data)); err != nil {
			slog.Warn("the app will ask GitHub again for a release", "repository", from, "error", err)
		}
		return found.Sum, nil
	})
	return sum.(string), err
}

// known is where the app keeps what it found, for when GitHub doesn't answer.
func (t *Tools) known() string { return filepath.Join(filepath.Dir(t.yes()), "releases.json") }

var locked = regexp.MustCompile(`(?m)^(checksum|url|url_api) = "(?:sha256:)?(.+)"`)

// look has mise write down what it would install.
func (t *Tools) look(ctx context.Context, from, system string) (asset, error) {
	var found asset
	if !source.MatchString(from) {
		return found, notSource(from)
	}
	token, err := t.gitHub(ctx)
	if err = errors.Join(err, t.ready(ctx)); err != nil {
		return found, err
	}
	temp, err := t.temp()
	if err != nil {
		return found, err
	}
	defer os.RemoveAll(temp)
	repository, version, _ := strings.Cut(from, "@")
	wanted := fmt.Appendf(nil, "[tools]\n%q = %q\n", "github:"+repository, cmp.Or(version, "latest"))
	if err := os.WriteFile(filepath.Join(temp, "mise.toml"), wanted, 0o600); err != nil {
		return found, err
	}
	// mise's own list of versions on the web would learn the names of private
	// repositories. A new release counts at once, not after a day as elsewhere.
	// GitHub doesn't show the app's sign-in where the files of a private
	// repository were built, and that must not stop it: their checksums count.
	_, err = t.runIn(ctx, temp, temp, []string{"MISE_TRUSTED_CONFIG_PATHS=" + temp, "MISE_STATE_DIR=" + temp, "MISE_USE_VERSIONS_HOST=0", "MISE_MINIMUM_RELEASE_AGE=0s", "MISE_PROVENANCE_API_FAILURES_FATAL=0", "MISE_GITHUB_TOKEN=" + token},
		"lock", "--platform", system)
	switch {
	case err != nil && strings.Contains(err.Error(), "404"):
		return found, fmt.Errorf("GitHub shows no such release of %s. If it is private, the customer has to sign in to GitHub under Settings > MCP servers and choose this repository there", from)
	case err != nil && strings.Contains(err.Error(), "rate limit exceeded"):
		return found, errors.New("GitHub answers no more questions from here for up to an hour. It does when the customer signs in to GitHub under Settings > MCP servers")
	case err != nil:
		return found, err
	}
	text, err := os.ReadFile(filepath.Join(temp, "mise.lock"))
	for _, line := range locked.FindAllStringSubmatch(string(text), -1) {
		switch {
		case line[1] == "checksum":
			found.Sum = line[2]
		case (line[1] == "url_api") == (token != ""): // the other one is only for those with a sign-in
			found.URL = line[2]
		}
	}
	return found, err
}

func notSource(from string) error {
	return fmt.Errorf("%q isn't a repository on GitHub, as in owner/name", from)
}

func (t *Tools) gitHub(ctx context.Context) (string, error) {
	if t.GitHub == nil {
		return "", nil
	}
	return t.GitHub(ctx)
}

// asked is the request for a file that Release has found.
func (t *Tools) asked(ctx context.Context, sum string) (*http.Request, error) {
	url := ""
	t.mu.Lock()
	for _, one := range t.assets {
		if one.Sum == sum {
			url = one.URL
		}
	}
	t.mu.Unlock()
	if url == "" {
		return nil, errors.New("nobody has asked for this release")
	}
	token, err := t.gitHub(ctx)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/octet-stream")
	if token != "" { // which goes to no other address that GitHub sends the app to
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request, nil
}

func (t *Tools) fetch(ctx context.Context, sum, file string) error {
	request, err := t.asked(ctx, sum)
	if err != nil {
		return err
	}
	return platform.Fetch(http.DefaultClient, request, sum, file)
}

// Archive is a file that Release has found, for another computer, which checks it
// against its SHA-256. Nothing of it stays here.
func (t *Tools) Archive(ctx context.Context, sum string) (io.ReadCloser, error) {
	request, err := t.asked(ctx, sum)
	if err != nil {
		return nil, err
	}
	return platform.Get(http.DefaultClient, request)
}

// Unpacked is the program in a release that is called like the repository, on
// this computer. release and fetch ask the main computer; without them this one
// asks GitHub itself.
func (t *Tools) Unpacked(ctx context.Context, from string, release func(ctx context.Context, from, system string) (string, error), fetch func(ctx context.Context, sum, file string) error) (string, error) {
	parts := source.FindStringSubmatch(from)
	if parts == nil {
		return "", notSource(from)
	}
	if release == nil {
		release, fetch = t.Release, t.fetch
	}
	sum, err := release(ctx, from, system)
	if err != nil {
		return "", err
	}
	folder := filepath.Join(t.dir, "releases", parts[1]+"+"+parts[2], filepath.Base(sum))
	if _, err, _ := t.once.Do(folder, func() (any, error) {
		if _, err := os.Stat(folder); err == nil {
			return nil, nil
		}
		temp, err := t.temp()
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(temp)
		file, unpacked := filepath.Join(temp, "file"), filepath.Join(temp, "new")
		if err = fetch(ctx, sum, file); err == nil {
			err = platform.Unpack(ctx, file, unpacked)
		}
		if err = errors.Join(err, os.MkdirAll(filepath.Dir(folder), 0o700)); err != nil {
			return nil, err
		}
		return nil, platform.Rename(ctx, unpacked, folder)
	}); err != nil {
		return "", err
	}
	for _, place := range []string{".", "bin", "*", "*/bin"} {
		folders, _ := fs.Glob(os.DirFS(folder), place)
		for _, one := range folders {
			if program, err := exec.LookPath(filepath.Join(folder, one, parts[2])); err == nil {
				now := time.Now()
				return program, os.Chtimes(folder, now, now) // for dropOld
			}
		}
	}
	return "", fmt.Errorf("the release's file for %s has no program called %s that can be started", system, parts[2])
}

// dropOld takes all releases of a repository away but the one used last, before
// any of their programs runs. Open deletes them.
func dropOld(dir string) {
	root := os.DirFS(dir)
	used := func(folder string) time.Time {
		info, err := fs.Stat(root, folder)
		if err != nil {
			return time.Time{}
		}
		return info.ModTime()
	}
	repositories, _ := fs.Glob(root, "releases/*")
	for _, repository := range repositories {
		releases, _ := fs.Glob(root, repository+"/*")
		slices.SortFunc(releases, func(a, b string) int { return used(b).Compare(used(a)) })
		for _, old := range releases[min(1, len(releases)):] {
			away := filepath.Join(dir, "tmp", filepath.Base(old))
			_ = errors.Join(os.MkdirAll(filepath.Dir(away), 0o700), os.Rename(filepath.Join(dir, old), away))
		}
	}
}
