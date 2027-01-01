// Package checkscratch makes the private temporary folder a check or an
// agent turn gets as its TMPDIR.
package checkscratch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Temp is a private temporary folder short enough for Unix socket paths.
type Temp struct {
	Path string
}

// Owner names the run folders of one data folder with a short hash of it,
// and removes the ones its earlier runs left: when the app starts, a run
// folder still there belongs to a run that ended before it was removed. Eight
// hex characters keep another data folder's live runs, such as a preview's,
// apart (two collide 1 in 4 billion) and the paths short enough for sockets.
func Owner(dataDir string) (string, error) { return tidy(dataDir, systemTemp()) }

func tidy(dataDir, temp string) (owner string, err error) {
	sum := sha256.Sum256([]byte(dataDir))
	owner = hex.EncodeToString(sum[:4]) + "-"
	leftovers, err := filepath.Glob(filepath.Join(temp, "ac-"+owner+"*"))
	if err != nil {
		return "", err
	}
	remove(leftovers...)
	return owner, nil
}

// besides has the folders whose work has its run folders beside it, and where.
var besides sync.Map

// Beside gives the work in root its run folders there and not with the system's.
// Copies that it makes can then share their content, which takes one disk. The
// first time, what earlier runs left there goes.
func Beside(dataDir, root string) error {
	temp := filepath.Join(root, "t") // short, like all of its path
	if err := os.MkdirAll(temp, 0o700); err != nil {
		return err
	}
	if _, known := besides.LoadOrStore(root, temp); known {
		return nil
	}
	_, err := tidy(dataDir, temp)
	return err
}

// NewTemp makes a new run folder for owner's work in a folder. It is in /tmp (the
// system temporary folder on Windows), because a project's own TMPDIR path can
// be too long for a socket, unless Beside says otherwise.
func NewTemp(owner, work string) (*Temp, error) {
	temp := systemTemp()
	besides.Range(func(root, beside any) bool {
		if rel, err := filepath.Rel(root.(string), work); err == nil && filepath.IsLocal(rel) {
			temp = beside.(string)
		}
		return true
	})
	dir, err := os.MkdirTemp(temp, "ac-"+owner)
	if err != nil {
		return nil, err
	}
	// Sandbox profiles name real paths: /tmp is a link on macOS.
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	return &Temp{Path: path}, nil
}

func systemTemp() string {
	if runtime.GOOS == "windows" {
		return os.TempDir()
	}
	return "/tmp"
}

// Clear empties the folder, keeping it for the next turn. What was in it moves
// aside first, so that the next turn can begin while it is still deleted.
func (t *Temp) Clear() error {
	entries, err := os.ReadDir(t.Path)
	if err != nil || len(entries) == 0 {
		return err
	}
	aside, err := os.MkdirTemp(filepath.Dir(t.Path), filepath.Base(t.Path)+"-")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		old := filepath.Join(t.Path, entry.Name())
		if os.Rename(old, filepath.Join(aside, entry.Name())) != nil { // such as a file that is open, on Windows
			err = errors.Join(err, RemoveAll(old))
		}
	}
	remove(aside)
	return err
}

// Close removes the folder and everything in it.
func (t *Temp) Close() { remove(t.Path) }

// patience is how long the end of a turn, or the app's start and end, waits
// until files are deleted.
const patience = 200 * time.Millisecond

var (
	deleting  atomic.Int32
	removeAll = RemoveAll // a test makes it slow
)

// Deleting reports whether such files are still on their way out, so that the
// disk will soon have more free space than it has now.
func Deleting() bool { return deleting.Load() != 0 }

// remove deletes folders. That goes on beside the work when it takes longer: a
// tool can leave many gigabytes in them, and on Windows a program that is just
// ending still has its files open, so it tries for a minute. What is still there
// when the app ends goes at its next start.
func remove(folders ...string) {
	done := make(chan struct{})
	deleting.Add(1)
	go func() {
		defer close(done)
		for wait := time.Second; ; wait *= 2 {
			var failure error
			for _, folder := range folders {
				failure = errors.Join(failure, removeAll(folder))
			}
			deleting.Add(-1)
			if failure == nil {
				return
			}
			if wait > 32*time.Second {
				slog.Warn("Could not delete all temporary files; the next start tries again", "error", failure)
				return
			}
			time.Sleep(wait)
			deleting.Add(1)
		}
	}()
	select {
	case <-done:
	case <-time.After(patience):
	}
}

// RemoveAll deletes path without following a link in it, also one a program
// still running puts there meanwhile.
func RemoveAll(path string) error {
	parent, err := os.OpenRoot(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defer parent.Close()
	return RemoveIn(parent, filepath.Base(path))
}

// RemoveIn deletes path in root the same way. Package caches such as Go's
// module cache are read-only, so their folders are made writable first.
func RemoveIn(root *os.Root, path string) error {
	_ = fs.WalkDir(root.FS(), filepath.ToSlash(path), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = root.Chmod(path, 0o700)
		}
		return nil
	})
	return root.RemoveAll(path)
}
