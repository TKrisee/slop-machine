// Package transfer moves the files of a part between the main computer and one
// that helps it. The project's own files go both ways with Git's protocol.
// Large files (Git LFS) and those for the customer go by their content's hash.
//
// The helping computer is trusted with the project, but not with the main
// computer. Main keeps folders of its own for each attempt at a part, apart
// from the operator's repositories, and an Attempt serves and takes nothing
// else. Work reaches a repository of the operator's only through Take.
//
// Who may call which Attempt, and the connection itself, are the caller's.
package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// Assignment is what the helping computer has to know to set up a part's
// folders. The main computer sends it.
type Assignment struct {
	Project, Attempt string
	Folders          []Folder // the part's own first; the others are read-only
}

// Folder is one of the project's folders.
type Folder struct {
	Path       string      // beside the others, with / on every system
	Repo       string      // its name in the attempt
	Commit     string      // what the work builds on
	Begun      string      `json:",omitempty"` // how far an earlier attempt came
	Submodules []Submodule `json:",omitempty"` // all the project has
}

// Submodule is one of a folder's.
type Submodule struct {
	Path, Name string
	Repo       string `json:",omitempty"` // "" when the part doesn't get its files
	Writable   bool   `json:",omitempty"`
}

// Allow says which submodules the part may change from now on.
func (a Assignment) Allow(writable []string) {
	for i, sub := range a.Folders[0].Submodules {
		a.Folders[0].Submodules[i].Writable = sub.Repo != "" && slices.Contains(writable, sub.Path)
	}
}

// File is one that a part gives the customer, in workspace.FinishedFolder, or
// that a part before gave them, in workspace.ReceivedFolder.
type File struct {
	Name    string // its path there, with /
	Hash    string `json:",omitempty"`
	Link    string `json:",omitempty"` // where it leads, instead of a hash
	Program bool   `json:",omitempty"`
}

// under is a folder in root with a name that came from the other computer.
func under(root, name string) (string, error) {
	local, err := filepath.Localize(name)
	if err != nil || local == "." {
		return "", fmt.Errorf("this computer can't have a folder or file named %q", name)
	}
	return filepath.Join(root, local), nil
}

// turn lets one at a time have something. The others can give up waiting.
type turn chan struct{}

func (t turn) take(ctx context.Context) error {
	select {
	case t <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t turn) end() { <-t }

// git runs Git without the operator's settings, which can name programs to run
// and other addresses to go to.
func git(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{
		"-c", "protocol.version=0", // from version 2 on, a server gives out any commit it is asked for
		"-c", "core.hooksPath=" + platform.NoHooks, "-c", "core.fsmonitor=false", "-c", "core.longpaths=true", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "http.followRedirects=false", "-c", "http.proxy=", "-c", "http.lowSpeedLimit=1", "-c", "http.lowSpeedTime=120"}, args...)...)
	cmd.Dir, cmd.WaitDelay = dir, 5*time.Second
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	cmd.Cancel = func() error { // Git clears up before it goes; Windows can only kill it
		if cmd.Process.Signal(syscall.SIGTERM) != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	return cmd
}

func gitLine(ctx context.Context, dir string, args ...string) (string, error) {
	return gitWith(ctx, nil, dir, args...)
}

// gitWith is gitLine with more in Git's environment.
func gitWith(ctx context.Context, env []string, dir string, args ...string) (string, error) {
	var problem strings.Builder
	cmd := git(ctx, dir, args...)
	cmd.Env, cmd.Stderr = append(cmd.Env, env...), &problem
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(problem.String()))
	}
	return strings.TrimSpace(string(out)), err
}

// create makes the folder an empty repository for commits like this one. One
// that is there stays as it is.
func create(ctx context.Context, folder, commit string) error {
	format := "sha1"
	if len(commit) == sha256.Size*2 {
		format = "sha256"
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	_, err := gitLine(ctx, folder, "init", "--quiet", "--template=", "--initial-branch=main", "--object-format="+format)
	return err
}

// half is in the name of a file that is being written.
const half = ".half-"

// save writes a file whose content has this hash, in one step: one that didn't
// arrive whole is never there. Half a file is beside it meanwhile, under a name
// with by, who writes it. What a restart leaves there is written over.
func save(path, hash, by string, from io.Reader) (size int64, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, err
	}
	folder, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return 0, err
	}
	defer folder.Close()
	return saveIn(folder, filepath.Base(path), hash, by, from)
}

// saveIn is save in a folder where an agent can put links that lead elsewhere.
func saveIn(root *os.Root, path, hash, by string, from io.Reader) (size int64, err error) {
	if err := root.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, err
	}
	temp := path + half + by
	file, err := root.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	sum := sha256.New()
	size, err = io.Copy(io.MultiWriter(file, sum), from)
	if err = errors.Join(err, file.Close()); err == nil && hex.EncodeToString(sum.Sum(nil)) != hash {
		err = errors.New("the file didn't arrive as it was sent")
	}
	if err != nil {
		return size, errors.Join(err, root.Remove(temp))
	}
	return size, root.Rename(temp, path)
}

// filesOf lists the files at top in root, which is a file or a folder that needs
// not be there. Their names begin after before, and take gets each that isn't a
// link, with its path in root.
func filesOf(root *os.Root, top, before string, take func(file File, path string) error) ([]File, error) {
	files := []File{}
	err := fs.WalkDir(root.FS(), top, func(path string, entry fs.DirEntry, err error) error {
		if entry == nil && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || entry.IsDir() {
			return err
		}
		file := File{Name: strings.TrimPrefix(path, before)}
		if entry.Type() == fs.ModeSymlink {
			link, err := root.Readlink(path)
			file.Link = filepath.ToSlash(link)
			files = append(files, file)
			return err
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		if file.Hash, err = hashOf(root, path); err != nil {
			return err
		}
		file.Program = info.Mode().Perm()&0o111 != 0
		files = append(files, file)
		return take(file, path)
	})
	return files, err
}

func hashOf(root *os.Root, path string) (string, error) {
	file, err := root.Open(path)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	_, err = io.Copy(sum, file)
	return hex.EncodeToString(sum.Sum(nil)), errors.Join(err, file.Close())
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// largeFile is where Git LFS keeps a large file in its store.
func largeFile(store, hash string) string { return filepath.Join(store, hash[:2], hash[2:4], hash) }
