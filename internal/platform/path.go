package platform

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Inside reports whether path is root or lies under it.
func Inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

// NoHooks is for Git's core.hooksPath, so that Git finds no hook to run. It is
// a file, this program, and so there can't be a hook in it. On Windows
// /dev/null is a folder that somebody could make, and NUL one in the folder
// that Git runs in.
var NoHooks = func() string {
	program, err := os.Executable()
	if err != nil {
		return os.DevNull
	}
	return program
}()

// Rename moves a file or a folder. Windows refuses that as long as somebody has
// something in it open, such as a virus scanner, or a program that has just been
// ended and is still on its way out.
func Rename(ctx context.Context, from, to string) error {
	for tries := 0; ; tries++ {
		err := os.Rename(from, to)
		if err == nil || errors.Is(err, fs.ErrNotExist) || runtime.GOOS != "windows" || tries == 50 || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Replace writes a file in one step, so an agent never reads half. Two
// writers may write the same one at once, and an agent may be reading it: on
// Windows only a rename through os.Root allows that.
func Replace(path string, data []byte) error {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	name := filepath.Base(path)
	temp := name + "." + rand.Text()
	if err := dir.WriteFile(temp, data, 0600); err != nil {
		return err
	}
	return dir.Rename(temp, name)
}
