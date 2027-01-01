package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/fence"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
)

// PrepareWarmInputs copies the operator's ignored warm folders, and any seed
// folders the Lead picked, into a worker copy, the way `cp -R` would.
// Folders already in the copy are left as they are. So each comes there in one
// step, and no half of one stays after a crash.
func (m *Manager) PrepareWarmInputs(ctx context.Context, tree Worktree, folders []store.WarmFolder, seeds ...string) error {
	for _, folder := range folders {
		seeds = append(seeds, folder.Path)
	}
	for _, path := range seeds {
		dest := filepath.Join(tree.Path, path)
		if _, err := os.Lstat(dest); err == nil {
			continue
		}
		source := filepath.Join(tree.Project.Folder, path)
		if _, err := os.Stat(source); errors.Is(err, os.ErrNotExist) {
			continue
		}
		// An agent could have left a link on the way there, to a folder of
		// somebody else's.
		if parent := filepath.ToSlash(filepath.Dir(path)); parent != "." {
			if _, err := ownFolder(tree.Project.Folder, parent); err != nil {
				return err
			}
		}
		if err := m.copyWhole(ctx, source, tree, path); err != nil {
			return err
		}
	}
	return nil
}

// copyWhole copies a file or folder beside a worker copy first, in a folder
// where commands may write what they may in the copy.
func (m *Manager) copyWhole(ctx context.Context, source string, tree Worktree, path string) error {
	set := m.set(tree.Path)
	root, err := os.OpenRoot(set)
	if err != nil {
		return err
	}
	defer root.Close()
	half := "half-" + rand.Text()
	if err := root.Mkdir(half, 0o700); err != nil {
		return err
	}
	whole := filepath.Join(half, "whole")
	if err = fence.Share(tree.Path, filepath.Join(set, half)); err == nil {
		err = copyPath(ctx, source, set, whole)
	}
	if err == nil {
		var to string
		if to, err = filepath.Rel(set, filepath.Join(tree.Path, path)); err == nil {
			err = errors.Join(root.MkdirAll(filepath.Dir(to), 0o700), root.Rename(whole, to))
		}
	}
	left := checkscratch.RemoveIn(root, half)
	if err != nil {
		return errors.Join(err, left)
	}
	return nil // an empty folder that stays goes with the copy
}

// KeepWarm moves a warm folder out of a copy whose work is done into the
// project's own folder, from where PrepareWarmInputs gives it to the next one.
// It is there in one step. The folder it replaces goes with the copy. Nobody
// may copy from there meanwhile.
func (m *Manager) KeepWarm(ctx context.Context, tree Worktree, path string) error {
	holds := func(sub Submodule) bool { return platform.Inside(strings.ToLower(path), strings.ToLower(sub.Path)) }
	if !store.RepoPath(path) || slices.ContainsFunc(tree.Project.Submodules, holds) {
		return fmt.Errorf("%w: %s isn't only a warm folder", ErrUnsafe, path)
	}
	if made, err := ownFolder(tree.Path, path); err != nil || !made {
		return err
	}
	from, to := filepath.Join(tree.Path, path), filepath.Join(tree.Project.Folder, path)
	old := filepath.Join(m.set(tree.Path), "old-"+rand.Text())
	before, err := ownFolder(tree.Project.Folder, path)
	switch {
	case err != nil:
		return err
	case before:
		err = platform.Rename(ctx, to, old)
	default:
		err = os.MkdirAll(filepath.Dir(to), 0o700)
	}
	if err != nil {
		return err
	}
	if err = platform.Rename(ctx, from, to); err != nil && before {
		err = errors.Join(err, platform.Rename(ctx, old, to))
	}
	return err
}

// ownFolder reports whether there is a folder at path in root. An agent could
// have made a link of it, or of one on the way, to move a folder of somebody
// else's: that is an error.
func ownFolder(root, path string) (bool, error) {
	at := root
	for _, name := range strings.Split(path, "/") {
		at = filepath.Join(at, name)
		info, err := os.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, fmt.Errorf("%w: %s isn't a folder", ErrUnsafe, at)
		}
	}
	return true, nil
}

// ValidateWarmFolders accepts folders in the project that Git ignores, none of
// them inside another one.
func (m *Manager) ValidateWarmFolders(ctx context.Context, project Project, folders []store.WarmFolder) error {
	for i, folder := range folders {
		if !store.RepoPath(folder.Path) {
			return fmt.Errorf("%w: warm folder %q must be a relative path outside Git's own files", ErrUnsafe, folder.Path)
		}
		for _, other := range folders[:i] {
			a, b := strings.ToLower(folder.Path), strings.ToLower(other.Path)
			if platform.Inside(a, b) || platform.Inside(b, a) {
				return fmt.Errorf("%w: warm folder %s is inside %s, or the same", ErrUnsafe, folder.Path, other.Path)
			}
		}
		if _, err := m.git(ctx, project.Folder, nil, "check-ignore", "--quiet", "--", folder.Path+"/"); err != nil {
			if exitCode(err, 1) {
				return fmt.Errorf("%w: warm folder %s must be Git-ignored", ErrUnsafe, folder.Path)
			}
			return err
		}
	}
	return nil
}

// copyPath copies a file or folder to a path in root, cloning file contents
// where the file system supports it. Links are copied as links, and none in
// root leads out of it.
func copyPath(ctx context.Context, from, root, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	top, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer top.Close()
	if err := top.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return err
	}
	dst, err := openFolder(top, top, filepath.Dir(to), filepath.Dir(to))
	if err != nil {
		return err
	}
	defer dst.close()
	return dst.copy(ctx, from, filepath.Base(to), info, make([]byte, 1<<20))
}

// openedFolder is a folder that files are copied into. It is opened once and not
// for each of them, as a warm folder can have a hundred thousand.
type openedFolder struct {
	root *os.Root
	file *os.File // the same for cloneFile
	top  *os.Root // where the copy began, and this folder's path there
	path string
}

func openFolder(top, parent *os.Root, name, path string) (openedFolder, error) {
	root, err := parent.OpenRoot(name)
	if err != nil {
		return openedFolder{}, err
	}
	file, err := root.Open(".")
	if err != nil {
		return openedFolder{}, errors.Join(err, root.Close())
	}
	return openedFolder{root, file, top, path}, nil
}

func (d openedFolder) close() {
	_ = d.file.Close()
	_ = d.root.Close()
}

// copy copies what is at from to name in the folder.
func (d openedFolder) copy(ctx context.Context, from, name string, info fs.FileInfo, buffer []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch {
	case info.IsDir():
		entries, err := os.ReadDir(from)
		if err != nil {
			return err
		}
		if err := d.root.Mkdir(name, 0700|info.Mode().Perm()); err != nil {
			return err
		}
		inside, err := openFolder(d.top, d.root, name, filepath.Join(d.path, name))
		if err != nil {
			return err
		}
		defer inside.close()
		for _, entry := range entries {
			info, err := entry.Info()
			if err == nil {
				err = inside.copy(ctx, filepath.Join(from, entry.Name()), entry.Name(), info, buffer)
			}
			if err != nil {
				return err
			}
		}
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(from)
		if err != nil {
			return err
		}
		// Windows tells links to folders from links to files, and Go sees only from
		// the top which one this is.
		return d.top.Symlink(target, filepath.Join(d.path, name))
	case info.Mode().IsRegular():
		in, err := os.Open(from)
		if err != nil {
			return err
		}
		defer in.Close()
		mode := 0600 | info.Mode().Perm()
		if cloneFile(in, d.file, name) == nil {
			return d.root.Chmod(name, mode)
		}
		out, err := d.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		if platform.ShareContent(in, out) == nil {
			return out.Close()
		}
		// Without these wrappers Go takes its own small buffer.
		_, err = io.CopyBuffer(struct{ io.Writer }{out}, struct{ io.Reader }{in}, buffer)
		return errors.Join(err, out.Close())
	}
	return nil
}

// cloneFile makes name in destDir a copy-on-write clone of from, where the
// disk supports it. Tests replace it to stand for a disk that can't.
var cloneFile = cloneFileOnDisk
