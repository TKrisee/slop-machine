package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/store"
)

// FinishedFolder is where a worker puts what the customer gets as files, in its
// copy. HandOver brings them into the folder of the same name in the project
// folder.
const FinishedFolder = store.FinishedFolder

// ReceivedFolder is where a copy has what the parts that its own builds on gave
// the customer. Nothing in it is the part's own work, so none of it goes back.
const ReceivedFolder = ".received"

// Handed is what HandOver brought into the project folder.
type Handed struct {
	Folder string   // the new folder with the files
	Names  []string // the files and folders in it
}

// Paths are the files and folders with their whole paths, also those whose names
// begin with a dot: a program can need them.
func (h Handed) Paths() (paths []string) {
	entries, _ := os.ReadDir(h.Folder)
	for _, entry := range entries {
		paths = append(paths, filepath.Join(h.Folder, entry.Name()))
	}
	return paths
}

// hideFinished has Git leave FinishedFolder and ReceivedFolder out, in the
// project folder and every copy of it, by the repository's own list. The
// project's files don't change for it.
func hideFinished(commonDir string) error {
	path := filepath.Join(commonDir, "info", "exclude")
	list, err := os.ReadFile(path)
	lines := slices.DeleteFunc([]string{"/" + FinishedFolder + "/", "/" + ReceivedFolder + "/"}, func(line string) bool {
		return slices.Contains(strings.Fields(string(list)), line)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) || len(lines) == 0 {
		return err
	}
	text := strings.Join(lines, "\n") + "\n"
	if len(list) != 0 && list[len(list)-1] != '\n' {
		text = "\n" + text
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	return errors.Join(err, file.Close())
}

// Finished names what a worker left for the customer in its copy. Nothing is
// given that Git takes for a repository, with or without a .git: its settings
// name programs, and Git runs them wherever somebody opens that folder, for
// example for the prompt of a shell.
func (m *Manager) Finished(tree Worktree) ([]string, error) {
	root, err := os.OpenRoot(tree.Path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), FinishedFolder)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	var names []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".") {
			names = append(names, entry.Name())
		}
	}
	if err != nil || len(entries) == 0 {
		return names, err
	}
	parts := []string{".git", "HEAD", "objects", "refs", "commondir"}
	has := map[string]*[5]bool{} // the parts by folder
	return names, fs.WalkDir(root.FS(), FinishedFolder, func(name string, _ fs.DirEntry, err error) error {
		// Some disks don't tell capitals apart, and Windows leaves out dots and
		// spaces at the end.
		part := slices.IndexFunc(parts, func(part string) bool { return strings.EqualFold(part, strings.TrimRight(path.Base(name), ". ")) })
		if err != nil || part < 0 {
			return err
		}
		folder := path.Dir(name)
		if has[folder] == nil {
			has[folder] = &[5]bool{}
		}
		there := has[folder]
		if there[part] = true; there[0] || there[1] && (there[2] && there[3] || there[4]) {
			return fmt.Errorf("%w: %s is a Git repository, whose settings can start programs on the customer's computer, so they can't get it. Take Git's files out of it, or pack it into an archive", ErrUnsafe, folder)
		}
		return nil
	})
}

// handedAt is how the names of the folders begin that HandOver makes.
const handedAt = "2006-01-02 15.04.05 "

// HandOver copies what a worker left in its copy's FinishedFolder into the one
// in the project folder, as a folder of its own named by the time and title.
// The files keep their names, since a program may need the ones beside it, and
// nothing there is overwritten. The new folder shows up once it is complete.
func (m *Manager) HandOver(ctx context.Context, tree Worktree, title string) (Handed, error) {
	names, err := m.Finished(tree)
	if err != nil || len(names) == 0 {
		return Handed{}, err
	}
	if err := hideFinished(tree.Project.CommonDir); err != nil { // all the agents may work on other computers
		return Handed{}, err
	}
	all := filepath.Join(tree.Project.Folder, FinishedFolder)
	if err := os.Mkdir(all, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return Handed{}, err
	}
	half := filepath.Join(all, ".slop-machine-copying")
	if err := checkscratch.RemoveAll(half); err != nil { // the app was stopped in the middle of it
		return Handed{}, err
	}
	handed := Handed{Names: names, Folder: filepath.Join(all, time.Now().Format(handedAt)+folderName(title))}
	err = copyPath(ctx, filepath.Join(tree.Path, FinishedFolder), all, filepath.Base(half))
	if err = errors.Join(err, ctx.Err()); err == nil { // after a Stop it is given once the work goes on
		err = os.Rename(half, handed.Folder)
	}
	if err != nil {
		return Handed{}, errors.Join(err, checkscratch.RemoveAll(half))
	}
	return handed, nil
}

// ClearFinished deletes the folders that HandOver made in the project folder,
// once it got these packed files, but for theirs and those with a used file. One
// that can't go, because a program in it is running, goes the next time.
func ClearFinished(folder string, packed, used []string) {
	all := filepath.Join(folder, FinishedFolder)
	if !slices.ContainsFunc(packed, func(file string) bool { return filepath.Dir(filepath.Dir(file)) == all }) {
		return
	}
	half := filepath.Join(all, ".slop-machine-old")
	failure := checkscratch.RemoveAll(half) // the app was stopped in the middle of it
	entries, err := os.ReadDir(all)
	for _, entry := range entries {
		name := entry.Name()
		_, other := time.Parse(handedAt, name[:min(len(name), len(handedAt))])
		if other != nil || !entry.IsDir() || slices.ContainsFunc(slices.Concat(packed, used), func(file string) bool { return strings.Contains(file, name) }) {
			continue
		}
		gone := os.Rename(filepath.Join(all, name), half) // all of it, or nothing
		if gone == nil {
			gone = checkscratch.RemoveAll(half)
		}
		failure = errors.Join(failure, gone)
	}
	if err = errors.Join(err, failure); err != nil {
		slog.Warn("Could not delete all that earlier milestones packed; the next one tries again", "folder", all, "error", err)
	}
}

// Given is what HandOver brought into the project folder the last five times and
// is still there, as paths in it, with the newest at the end.
func Given(folder string) []string {
	given, _ := fs.Glob(os.DirFS(folder), FinishedFolder+"/[^.]*/[^.]*")
	for i, times := len(given)-1, 1; i > 0; i-- {
		if path.Dir(given[i-1]) != path.Dir(given[i]) {
			if times++; times > 5 {
				return given[i:]
			}
		}
	}
	return given
}

// folderName makes a title one that every system takes for a folder.
func folderName(title string) string {
	name := []rune(strings.Join(strings.FieldsFunc(title, func(r rune) bool {
		return r <= ' ' || strings.ContainsRune(`/\:*?"<>|`, r)
	}), " "))
	return strings.TrimRight(string(name[:min(len(name), 60)]), " .")
}

// LastOfName leaves of the files and folders with the same name only the last.
func LastOfName(paths []string) []string {
	last := map[string]string{}
	for _, path := range paths {
		last[filepath.Base(path)] = path
	}
	return slices.Sorted(maps.Values(last))
}

// Receive makes the copy's ReceivedFolder anew with these files and folders,
// each under its own name, but for those that the customer has removed since.
func (m *Manager) Receive(ctx context.Context, tree Worktree, from []string) error {
	if err := m.PointGit(tree); err != nil { // which has Git leave them out
		return err
	}
	root, err := os.OpenRoot(tree.Path)
	if err != nil {
		return err
	}
	defer root.Close()
	err = checkscratch.RemoveIn(root, ReceivedFolder)
	for _, path := range from {
		if _, gone := os.Lstat(path); err == nil && !errors.Is(gone, fs.ErrNotExist) {
			err = copyPath(ctx, path, tree.Path, filepath.Join(ReceivedFolder, filepath.Base(path)))
		}
	}
	return err
}
