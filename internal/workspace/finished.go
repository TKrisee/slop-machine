package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
)

// FinishedFolder has what a project gives out as files, such as a packed game,
// an installer or a film. A worker puts them there in its copy, and HandOver
// brings them into the folder of the same name in the project folder.
const FinishedFolder = "Finished"

// Handed is what HandOver brought into the project folder.
type Handed struct {
	Folder string   // the new folder with the files
	Names  []string // the files and folders in it
}

// hideFinished has Git leave FinishedFolder out, in the project folder and
// every copy of it, by the repository's own list. The project's files don't
// change for it.
func hideFinished(commonDir string) error {
	path, line := filepath.Join(commonDir, "info", "exclude"), "/"+FinishedFolder+"/"
	list, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) || slices.Contains(strings.Fields(string(list)), line) {
		return err
	}
	if len(list) != 0 && list[len(list)-1] != '\n' {
		line = "\n" + line
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(line + "\n")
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

// HandOver copies what a worker left in its copy's FinishedFolder into the one
// in the project folder, as a folder of its own named by the time and title.
// The files keep their names, since a program may need the ones beside it, and
// nothing there is overwritten. The new folder shows up once it is complete.
func (m *Manager) HandOver(ctx context.Context, tree Worktree, title string) (Handed, error) {
	names, err := m.Finished(tree)
	if err != nil || len(names) == 0 {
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
	handed, taken := Handed{Names: names}, error(nil)
	for at := time.Now(); taken == nil; at = at.Add(time.Second) { // a second one can come in the same second
		handed.Folder = filepath.Join(all, at.Format("2006-01-02 15.04.05 ")+folderName(title))
		_, taken = os.Lstat(handed.Folder)
	}
	err = copyPath(ctx, filepath.Join(tree.Path, FinishedFolder), all, filepath.Base(half))
	if err = errors.Join(err, ctx.Err()); err == nil { // after a Stop it is given once the work goes on
		err = os.Rename(half, handed.Folder)
	}
	if err != nil {
		return Handed{}, errors.Join(err, checkscratch.RemoveAll(half))
	}
	return handed, nil
}

// folderName makes a title one that every system takes for a folder.
func folderName(title string) string {
	name := []rune(strings.Join(strings.FieldsFunc(title, func(r rune) bool {
		return r <= ' ' || strings.ContainsRune(`/\:*?"<>|`, r)
	}), " "))
	return strings.TrimRight(string(name[:min(len(name), 60)]), " .")
}
