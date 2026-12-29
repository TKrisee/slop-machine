// Package backup copies what the app knows and the projects' repositories, all
// as they are at one moment, and makes them again on another computer. There
// the app goes on as after a restart: a backup is what a power cut leaves.
package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/tools"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Contents says what a backup has. It is one of its files.
type Contents struct {
	App      string // its version
	Version  int    // of the database
	System   string // as in runtime.GOOS
	Data     string // the app's data folder
	Projects []Project
}

type Project struct {
	Name    string
	Folders []Folder
}

// Folder is one of a project's. LeftOut says why its repository isn't in the
// backup.
type Folder struct {
	Path       string
	Repository workspace.Picture
	LeftOut    string
}

// The files in a backup's own folder.
const (
	contentsFile = "contents.json"
	databaseFile = "agentchat.sqlite3"
)

// beside are the folders beside the database that belong in a backup: files
// from chats and what agents were told, the skills, and which programs the app
// may install.
var beside = []string{"context", "skills", tools.AllowedFolder}

// App is an installation: one that backups are made of, or a new one that begins
// from a backup.
type App struct {
	Version    string
	Store      *store.Store
	Workspaces *workspace.Manager
	Data       string
	Install    func(ctx context.Context, program string) error // and puts it on the PATH
}

// Take writes to dir, which it empties first, everything that changes. What
// the rest of a backup consists of, Paths, never changes once it is there.
func (a App) Take(ctx context.Context, dir string) (Contents, error) {
	data, err := filepath.EvalSymlinks(a.Data) // as Git names the folders in it
	if err != nil {
		return Contents{}, err
	}
	now := Contents{App: a.Version, Version: store.Version, System: runtime.GOOS, Data: data}
	before, err := a.projects(ctx)
	if err != nil {
		return now, err
	}
	for range 10 { // the repositories and the database belong to one moment when nothing moved in between
		if err := errors.Join(checkscratch.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
			return now, err
		}
		if err := a.Store.CopyTo(ctx, filepath.Join(dir, databaseFile)); err != nil {
			return now, err
		}
		if now.Projects, err = a.projects(ctx); err != nil {
			return now, err
		}
		if reflect.DeepEqual(before, now.Projects) {
			data, err := json.Marshal(now)
			if err != nil {
				return now, err
			}
			return now, os.WriteFile(filepath.Join(dir, contentsFile), data, 0o600)
		}
		before = now.Projects
	}
	return now, errors.New("the projects changed all the time")
}

func (a App) projects(ctx context.Context) ([]Project, error) {
	names, err := a.Store.ProjectNames(ctx)
	if err != nil {
		return nil, err
	}
	var projects []Project
	for _, id := range slices.Sorted(maps.Keys(names)) {
		folders, err := a.Store.ProjectFolders(ctx, id)
		if err != nil {
			return nil, err
		}
		project := Project{Name: names[id]}
		for _, f := range folders {
			folder := Folder{Path: f.Path}
			if _, gone := os.Stat(f.Path); gone != nil {
				folder.LeftOut = "the folder can't be reached"
			} else if folder.Repository, err = a.Workspaces.Picture(ctx, id, f.Path); ctx.Err() != nil {
				return nil, ctx.Err()
			} else if err != nil {
				folder.LeftOut = err.Error()
			}
			project.Folders = append(project.Folders, folder)
		}
		projects = append(projects, project)
	}
	return projects, nil
}

// Paths are the folders that a backup has besides its own.
func (c Contents) Paths() []string {
	var paths []string
	for _, name := range beside {
		paths = append(paths, filepath.Join(c.Data, name))
	}
	for _, project := range c.Projects {
		for _, folder := range project.Folders {
			finished := filepath.Join(folder.Path, workspace.FinishedFolder)
			if _, err := os.ReadDir(finished); folder.LeftOut == "" || err == nil {
				paths = append(paths, finished)
			}
			if folder.LeftOut != "" {
				continue
			}
			for _, repository := range folder.Repository.All() {
				for _, objects := range workspace.Stores {
					paths = append(paths, filepath.Join(repository.CommonDir, objects))
				}
			}
		}
	}
	return slices.DeleteFunc(paths, func(path string) bool {
		_, err := os.Stat(path)
		return errors.Is(err, fs.ErrNotExist)
	})
}

// left says for each folder that isn't in the backup why.
func (c Contents) left() []string {
	var left []string
	for _, project := range c.Projects {
		for _, folder := range project.Folders {
			if folder.LeftOut != "" {
				left = append(left, folder.Path+": "+folder.LeftOut)
			}
		}
	}
	return left
}

// Get brings a folder out of a backup, by the path that it had, to another one.
// Where the backup doesn't have it, there is nothing to bring.
type Get func(ctx context.Context, from, to string) error

// fits says why the app can't begin from a backup on this computer.
func (c Contents) fits() error {
	if c.Version != store.Version {
		return fmt.Errorf("it was made with another version of Slop Machine, %s. Install that one on this computer, begin from the backup, and update after that", c.App)
	}
	if (c.System == "windows") != (runtime.GOOS == "windows") {
		return errors.New("a backup from Windows only goes on on Windows, and one from a Mac or Linux only on one of these")
	}
	return nil
}

// While a backup comes, all but the projects is in one folder of the app's data,
// which gets its other name when nothing is missing any more.
const (
	coming   = "backup-coming"
	arrived  = "backup-arrived"
	madeFile = "made.json" // the project folders that were made, each a line
)

// Restore brings a backup to a new installation: the projects to new folders,
// and the rest beside the app's data, where Settle takes it from at the next
// start. own is the backup's own folder. When it fails, nothing of it stays.
func (a App) Restore(ctx context.Context, own string, get Get) (err error) {
	if a.Data, err = filepath.EvalSymlinks(a.Data); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, undo(a.Data))
		}
	}()
	dir := filepath.Join(a.Data, coming)
	if err := errors.Join(a.isNew(ctx), undo(a.Data)); err != nil {
		return err
	}
	if err := a.bring(ctx, own, dir, get); err != nil {
		return err
	}
	if err := a.isNew(ctx); err != nil { // still
		return err
	}
	if err := a.Store.SignInTo(ctx, filepath.Join(dir, databaseFile)); err != nil {
		return err
	}
	return platform.Rename(ctx, dir, filepath.Join(a.Data, arrived))
}

// isNew fails when a backup would take the place of projects.
func (a App) isNew(ctx context.Context) error {
	names, err := a.Store.ProjectNames(ctx)
	if err == nil && len(names) != 0 {
		err = errors.New("there are projects on this computer already, and only a new installation can begin from a backup")
	}
	return err
}

func (a App) bring(ctx context.Context, own, dir string, get Get) error {
	if err := get(ctx, own, dir); err != nil {
		return err
	}
	var c Contents
	text, err := os.ReadFile(filepath.Join(dir, contentsFile))
	if err == nil {
		err = json.Unmarshal(text, &c)
	}
	if err == nil {
		err = c.fits()
	}
	if err != nil {
		return err
	}
	settings, err := a.Store.Settings(ctx)
	if err == nil {
		err = os.MkdirAll(settings.ProjectsDir, 0o700)
	}
	if err != nil {
		return err
	}
	projectsDir, err := filepath.EvalSymlinks(settings.ProjectsDir)
	if err != nil {
		return err
	}
	made, err := os.Create(filepath.Join(dir, madeFile))
	if err != nil {
		return err
	}
	defer made.Close()
	moved := map[string]string{c.Data: a.Data}
	var missing []string
	for _, project := range c.Projects {
		var paths []string
		for _, folder := range project.Folders {
			paths = append(paths, folder.Path)
		}
		layout, err := workspace.CompositeLayout(paths) // one may use another by its place beside it
		if err != nil {
			return err
		}
		place, err := newFolder(projectsDir, filepath.Base(paths[0]))
		if err != nil {
			return err
		}
		if err := json.NewEncoder(made).Encode(place); err != nil {
			return errors.Join(err, os.Remove(place))
		}
		for i, folder := range project.Folders {
			at := place
			if len(paths) > 1 {
				at = filepath.Join(place, layout[i])
			}
			moved[folder.Path] = at
			if err := get(ctx, filepath.Join(folder.Path, workspace.FinishedFolder), filepath.Join(at, workspace.FinishedFolder)); err != nil {
				return err
			}
			if folder.LeftOut != "" {
				missing = append(missing, fmt.Sprintf("- **%s**: put the folder in the place of `%s`", project.Name, at))
				continue
			}
			moved[folder.Repository.Folder] = at
			if err := a.Workspaces.Rebuild(ctx, folder.Repository, at, func(old workspace.Picture, commonDir string) error {
				moved[old.CommonDir] = commonDir
				for _, objects := range workspace.Stores {
					if err := get(ctx, filepath.Join(old.CommonDir, objects), filepath.Join(commonDir, objects)); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return fmt.Errorf("%s: %w", filepath.Base(folder.Path), err)
			}
		}
	}
	for _, name := range beside {
		if err := get(ctx, filepath.Join(c.Data, name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	database := filepath.Join(dir, databaseFile)
	if err := store.Relocate(ctx, database, c.Data, a.Data, projectsDir, moved); err != nil || len(missing) == 0 {
		return err
	}
	db, err := store.Open(database, nil)
	if err != nil {
		return err
	}
	_, err = db.SendAppMessage(ctx, store.AppMessageInput{ChannelID: store.ShopID, ClientID: "not-in-the-backup", Title: "Files that weren't in the backup", MentionOperator: true,
		Text: "The backup didn't have the files of these projects. Agents can work on them once the folder from the other computer, or from its disk, is there:\n\n" + strings.Join(missing, "\n")})
	return errors.Join(err, db.Close())
}

// undo removes what there is of a backup that hasn't arrived. It forgets each
// project folder that is gone: a new project may get that place.
func undo(data string) error {
	dir := filepath.Join(data, coming)
	list := filepath.Join(dir, madeFile)
	made, err := os.ReadFile(list)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var left []byte
	err = nil
	for line := range bytes.Lines(made) {
		var folder string
		if json.Unmarshal(line, &folder) != nil { // it was cut off
			break
		}
		if stays := checkscratch.RemoveAll(folder); stays != nil {
			err, left = errors.Join(err, stays), append(left, line...)
		}
	}
	if err != nil {
		return errors.Join(err, os.WriteFile(list, left, 0o600))
	}
	return checkscratch.RemoveAll(dir)
}

// Settle puts a backup that has arrived in the place of a new installation's
// data, and removes one that was cut off on the way. The app calls it at each
// start, before it opens the database. It can be cut off too.
func Settle(data string) error {
	if err := undo(data); err != nil { // the installation is as it was, so it can start
		slog.Warn("something is left of a backup that was cut off", "error", err)
	}
	from := filepath.Join(data, arrived)
	for _, name := range append(slices.Clone(beside), databaseFile) {
		if _, err := os.Stat(filepath.Join(from, name)); errors.Is(err, fs.ErrNotExist) {
			continue // the backup has none, or it is in place
		} else if err != nil {
			return err
		}
		for _, old := range []string{name, name + "-wal", name + "-shm"} { // nothing goes before all is in place
			if err := platform.Rename(context.Background(), filepath.Join(data, old), filepath.Join(from, "old-"+old)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := platform.Rename(context.Background(), filepath.Join(from, name), filepath.Join(data, name)); err != nil {
			return err
		}
	}
	return checkscratch.RemoveAll(from)
}

// newFolder makes a folder that wasn't there, with a number after its name when
// there is one of that name.
func newFolder(in, name string) (string, error) {
	for number, path := 2, filepath.Join(in, name); ; number++ {
		err := os.Mkdir(path, 0o700)
		if !errors.Is(err, fs.ErrExist) {
			return path, err
		}
		path = filepath.Join(in, fmt.Sprintf("%s %d", strings.TrimSpace(name), number))
	}
}
