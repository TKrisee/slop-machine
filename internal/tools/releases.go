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
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// An MCP server that is in no public list, such as one of the customer's own,
// can come from the files of a repository's releases. mise finds the file for a
// system. Only the main computer asks the repository's host, with the customer's
// key to it. The others get the file from the main one.

// host is where repositories are.
type host struct {
	name, site string
	api        string // where it is on a server of the customer's own, "" if that can't be asked
	digests    bool   // it names the SHA-256 of every file
	private    string // what the customer does for a private repository
}

// RepositoryKey is what a server's key to its own private repository is called.
// The server itself doesn't get it.
const RepositoryKey = "REPOSITORY_KEY"

const enterKey = "the customer has to add an access key that can read it to the server's env under Settings > MCP servers, as " + RepositoryKey

// hosts are those that the app knows, by what a server's command begins with.
var hosts = map[string]host{
	"github":  {"GitHub", "api.github.com", "", true, "the customer has to sign in to GitHub under Settings > MCP servers and choose this repository there"},
	"gitlab":  {"GitLab", "gitlab.com", "/api/v4", false, enterKey},
	"forgejo": {"Forgejo", "codeberg.org", "/api/v1", false, enterKey},
}

// FromRepository says whether a server's command is a repository.
func FromRepository(command string) bool {
	kind, _, _ := strings.Cut(command, ":")
	return kind != command && hosts[kind].name != ""
}

// source is a repository and maybe a release's tag: gitlab:owner/name@v1.2.0. A
// server of the customer's own has its address before the owner, with a dot or a
// port in it. On GitLab groups can be in groups.
var source = regexp.MustCompile(`^(\w+):(?:([\w-]+[.:][\w.:-]+)/)?([\w.-]+(?:/[\w.-]+)+)(?:@([\w.+-]+))?$`)

type repository struct {
	host
	kind, folder, path, tag string
}

func parse(from string) (repository, error) {
	parts := source.FindStringSubmatch(from)
	if !FromRepository(from) || parts == nil || parts[2] != "" && hosts[parts[1]].api == "" {
		return repository{}, fmt.Errorf("%q isn't a repository, as in github:owner/name, gitlab:owner/name or forgejo:owner/name", from)
	}
	place := strings.TrimPrefix(parts[2]+"/"+parts[3], "/")
	r := repository{hosts[parts[1]], parts[1], strings.NewReplacer("/", "+", ":", "+").Replace(place), parts[3], parts[4]}
	r.site = cmp.Or(parts[2], r.site)
	return r, nil
}

// system is this computer in mise's words.
var system = strings.NewReplacer("darwin", "macos", "amd64", "x64").Replace(runtime.GOOS + "-" + runtime.GOARCH)

// asset is the file of a release for one system.
type asset struct {
	URL, Sum string
	Found    time.Time
	Notes    string    // what mise wrote down
	Read     time.Time // when it did that without earlier notes
}

// lookAgain is when the app looks for a newer release, or for other files in one with
// a tag. lookAtTag is when it does the latter where that costs more: a host without
// digests makes it download the file, and without a sign-in GitHub answers only 60
// questions in an hour, of which one look takes three or four.
const lookAgain, lookAtTag = 10 * time.Minute, 24 * time.Hour

// Release finds the file for a system, such as windows-x64, in the newest
// release of a repository, or in the one that from names, and gives its SHA-256.
// key is the one that the customer entered for it, or "".
func (t *Tools) Release(ctx context.Context, from, key, system string) (string, error) {
	name := from + " " + system
	sum, err, _ := t.once.Do(name, func() (any, error) {
		// Others wait for it too. Without a digest from the host it downloads the file.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer cancel()
		t.mu.Lock()
		t.keys[from] = key
		known := t.assets[name]
		t.mu.Unlock()
		if since := time.Since(known.Found); known.Sum != "" && (since < lookAgain || since < lookAtTag && t.costly(ctx, from)) {
			return known.Sum, nil
		}
		found, err := t.look(ctx, from, system, known)
		if err != nil && known.Sum != "" {
			slog.Warn("the app can't look for a newer release", "repository", from, "error", err)
			found = known
		} else if err != nil {
			return "", err
		} else if found.Sum == "" || found.URL == "" {
			return "", fmt.Errorf("the release of %s has no file for %s", from, system)
		}
		found.Found = time.Now()
		t.mu.Lock()
		defer t.mu.Unlock()
		t.assets[name] = found
		data, err := json.Marshal(t.assets)
		if err = errors.Join(err, os.MkdirAll(filepath.Dir(t.known()), 0o700), platform.Replace(t.known(), data)); err != nil {
			slog.Warn("the app will look for a release again", "repository", from, "error", err)
		}
		return found.Sum, nil
	})
	if err != nil {
		return "", err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.wanted[sum.(string)] = name
	return sum.(string), nil
}

// costly reports a release with a tag that has to wait for its next look.
func (t *Tools) costly(ctx context.Context, from string) bool {
	r, _ := parse(from)
	if r.tag == "" {
		return false
	}
	key, _ := t.key(ctx, from)
	return !r.digests || key == ""
}

// known is where the app keeps what it found, for when a host doesn't answer.
func (t *Tools) known() string { return filepath.Join(filepath.Dir(t.yes()), "releases.json") }

var locked = regexp.MustCompile(`(?m)^(checksum|url|url_api) = "(?:sha256:)?(.+)"`)

// look has mise write down what it would install.
func (t *Tools) look(ctx context.Context, from, system string, known asset) (asset, error) {
	found := asset{Read: time.Now()}
	r, err := parse(from)
	if err != nil {
		return found, err
	}
	key, err := t.key(ctx, from)
	if err = errors.Join(err, t.ready(ctx)); err != nil {
		return found, err
	}
	temp, err := t.temp()
	if err != nil {
		return found, err
	}
	defer os.RemoveAll(temp)
	wanted := strconv.Quote(cmp.Or(r.tag, "latest"))
	if r.api != "" {
		wanted = fmt.Sprintf("{ version = %s, api_url = %q }", wanted, "https://"+r.site+r.api)
	}
	err = os.WriteFile(filepath.Join(temp, "mise.toml"), fmt.Appendf(nil, "[tools]\n%q = %s\n", r.kind+":"+r.path, wanted), 0o600)
	args := []string{"lock", "--platform", system}
	// Without a digest from the host, mise downloads the file to get it, but not
	// when its earlier notes have it for the newest version.
	if !r.digests && r.tag == "" && time.Since(known.Read) < lookAtTag {
		found.Read, args = known.Read, append(args, "--bump")
		err = errors.Join(err, os.WriteFile(filepath.Join(temp, "mise.lock"), []byte(known.Notes), 0o600))
	}
	if err != nil {
		return found, err
	}
	// mise's own list of versions on the web would learn the names of private
	// repositories. A new release counts at once, not after a day as elsewhere.
	// GitHub doesn't show the app's sign-in where the files of a private
	// repository were built, and that must not stop it: their checksums count.
	_, err = t.runIn(ctx, temp, temp, []string{"MISE_TRUSTED_CONFIG_PATHS=" + temp, "MISE_STATE_DIR=" + temp, "MISE_USE_VERSIONS_HOST=0", "MISE_MINIMUM_RELEASE_AGE=0s", "MISE_PROVENANCE_API_FAILURES_FATAL=0", "MISE_" + strings.ToUpper(r.kind) + "_TOKEN=" + key},
		args...)
	switch {
	case err != nil && strings.Contains(err.Error(), "404"):
		return found, fmt.Errorf("%s shows no such release of %s. If it is private, %s", r.name, from, r.private)
	case err != nil && strings.Contains(err.Error(), "rate limit exceeded"):
		return found, errors.New("GitHub answers no more questions from here for up to an hour. It does when the customer signs in to GitHub under Settings > MCP servers")
	case err != nil:
		return found, err
	}
	text, err := os.ReadFile(filepath.Join(temp, "mise.lock"))
	found.Notes = string(text)
	for _, line := range locked.FindAllStringSubmatch(found.Notes, -1) {
		switch {
		case line[1] == "checksum":
			found.Sum = line[2]
		case (line[1] == "url_api") == (key != ""): // the other one is only for those with a key
			found.URL = line[2]
		}
	}
	return found, err
}

// key opens a private repository: the one the customer entered for the server, or
// their sign-in to GitHub.
func (t *Tools) key(ctx context.Context, from string) (string, error) {
	t.mu.Lock()
	key := t.keys[from]
	t.mu.Unlock()
	if key != "" || t.GitHub == nil || !strings.HasPrefix(from, "github:") {
		return key, nil
	}
	return t.GitHub(ctx)
}

// asked is the request for a file that Release has found.
func (t *Tools) asked(ctx context.Context, sum string) (*http.Request, error) {
	t.mu.Lock()
	name := t.wanted[sum]
	one := t.assets[name]
	t.mu.Unlock()
	if sum == "" || one.Sum != sum {
		return nil, errors.New("nobody has asked for this release")
	}
	from, _, _ := strings.Cut(name, " ")
	r, err := parse(from)
	if err != nil {
		return nil, err
	}
	key, err := t.key(ctx, from)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, one.URL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/octet-stream")
	// A release can have files that are elsewhere. The key goes to no other address.
	if key != "" && strings.HasPrefix(one.URL, "https://"+r.site+"/") {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	return request, nil
}

// client takes the key off wherever a host sends the app. Go by itself leaves it
// on for an address under the host's.
var client = &http.Client{CheckRedirect: func(next *http.Request, before []*http.Request) error {
	if host := before[0].URL; next.URL.Host != host.Host || next.URL.Scheme != host.Scheme {
		next.Header.Del("Authorization")
	}
	if len(before) >= 10 {
		return errors.New("it goes from address to address")
	}
	return nil
}}

func (t *Tools) fetch(ctx context.Context, sum, file string) error {
	request, err := t.asked(ctx, sum)
	if err != nil {
		return err
	}
	return platform.Fetch(client, request, sum, file)
}

// Archive is a file that Release has found, for another computer, which checks it
// against its SHA-256. Nothing of it stays here.
func (t *Tools) Archive(ctx context.Context, sum string) (io.ReadCloser, error) {
	request, err := t.asked(ctx, sum)
	if err != nil {
		return nil, err
	}
	return platform.Get(client, request)
}

// Unpacked is the program in a release that is called like the repository, on
// this computer. release and fetch ask the main computer; without them this one
// asks the host itself, with key.
func (t *Tools) Unpacked(ctx context.Context, from, key string, release func(ctx context.Context, from, system string) (string, error), fetch func(ctx context.Context, sum, file string) error) (string, error) {
	r, err := parse(from)
	if err != nil {
		return "", err
	}
	if release == nil {
		release, fetch = func(ctx context.Context, from, system string) (string, error) {
			return t.Release(ctx, from, key, system)
		}, t.fetch
	}
	sum, err := release(ctx, from, system)
	if err != nil {
		return "", err
	}
	folder := filepath.Join(t.dir, "releases", r.folder, filepath.Base(sum))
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
	name := path.Base(r.path)
	for _, place := range []string{".", "bin", "*", "*/bin"} {
		folders, _ := fs.Glob(os.DirFS(folder), place)
		for _, one := range folders {
			if program, err := exec.LookPath(filepath.Join(folder, one, name)); err == nil {
				now := time.Now()
				return program, os.Chtimes(folder, now, now) // for dropOld
			}
		}
	}
	return "", fmt.Errorf("the release's file for %s has no program called %s that can be started", system, name)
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
