// Package fence limits where a command, and everything it starts, can write.
// The operating system enforces it: Seatbelt on macOS, Landlock or bubblewrap
// on Linux and a low integrity level on Windows. Reads, the network, other
// programs and system services stay as they are.
package fence

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
)

// Folder is the real path of a folder a run may write, by which the system
// judges. The folder itself must not be a link: an earlier run could have put
// one in its place.
func Folder(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is no longer a folder", path)
	}
	return filepath.EvalSymlinks(path)
}

// Apply changes cmd so that it can write only in the writable folders and
// the computer's shared /tmp, where it can't remove or move what was there
// before, except on a Linux without Landlock. It returns an error when this
// computer can't enforce that; the caller must then not run cmd.
func Apply(cmd *exec.Cmd, writable ...string) error {
	if cmd.Err != nil {
		return cmd.Err
	}
	roots := make([]string, len(writable))
	for i, dir := range writable {
		real, err := Folder(dir)
		if err != nil {
			return err
		}
		if real == filepath.Dir(real) {
			return errors.New("a whole disk can't be a writable folder")
		}
		roots[i] = real
	}
	if err := apply(cmd, roots); err != nil {
		err = fmt.Errorf("this computer can't limit where commands write: %w", err)
		slog.Warn("a command wasn't started", "error", err, "folders", roots) // no agent's command starts then
		return err
	}
	return nil
}

// Close ends the right to write in dir that Apply gave. Only Windows keeps it
// after the command, on every file in dir, and it starts a program with such a
// file as if it were fenced itself, whoever starts it.
func Close(dir string) error {
	return closeFolder(dir)
}

// Share gives the right to write that Apply gave in root to dir too, a new
// folder beside it. Only Windows needs that: what is made in root has the right
// from there, but what is moved there keeps what it had.
func Share(root, dir string) error {
	return shareFolder(root, dir)
}
