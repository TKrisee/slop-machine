// Package backup copies what the app knows and the projects' repositories, all
// as they are at one moment, and makes them again on another computer. There
// the app goes on as after a restart: a backup is what a power cut leaves.
package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Contents says what a backup has. It is one of its files.
type Contents struct {
	Made     time.Time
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
// from chats and what agents were told, and the skills.
var beside = []string{"context", "skills"}

// Source is the app that a backup is made of.
type Source struct {
	Store      *store.Store
	Workspaces *workspace.Manager
	Data       string
}

// Take writes to dir, which it empties first, everything that changes. What
// the rest of a backup consists of, Paths, never changes once it is there.
func (s Source) Take(ctx context.Context, dir string) (Contents, error) {
	data, err := filepath.EvalSymlinks(s.Data) // as Git names the folders in it
	if err != nil {
		return Contents{}, err
	}
	now := Contents{Version: store.Version, System: runtime.GOOS, Data: data}
	before, err := s.projects(ctx)
	if err != nil {
		return now, err
	}
	for range 10 { // the repositories and the database belong to one moment when nothing moved in between
		if err := errors.Join(checkscratch.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
			return now, err
		}
		now.Made = time.Now()
		if err := s.Store.CopyTo(ctx, filepath.Join(dir, databaseFile)); err != nil {
			return now, err
		}
		if now.Projects, err = s.projects(ctx); err != nil {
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

func (s Source) projects(ctx context.Context) ([]Project, error) {
	names, err := s.Store.ProjectNames(ctx)
	if err != nil {
		return nil, err
	}
	var projects []Project
	for _, id := range slices.Sorted(maps.Keys(names)) {
		folders, err := s.Store.ProjectFolders(ctx, id)
		if err != nil {
			return nil, err
		}
		project := Project{Name: names[id]}
		for _, f := range folders {
			folder := Folder{Path: f.Path}
			if _, gone := os.Stat(f.Path); gone != nil {
				folder.LeftOut = "the folder can't be reached"
			} else if folder.Repository, err = s.Workspaces.Picture(ctx, id, f.Path); ctx.Err() != nil {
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
			paths = append(paths, filepath.Join(folder.Path, workspace.FinishedFolder))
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

// Restore makes the projects of a backup in new folders in projectsDir, and in
// data what belongs beside the database. dir is the backup's own folder. The
// database in it is ready for the app when Restore returns nil, and otherwise
// the new folders are gone again.
func Restore(ctx context.Context, git *workspace.Manager, dir, data, projectsDir string, get Get) (err error) {
	var c Contents
	text, err := os.ReadFile(filepath.Join(dir, contentsFile))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(text, &c); err != nil {
		return err
	}
	if c.Version != store.Version {
		return errors.New("the backup was made with another version of Slop Machine. Install that version on this computer, begin from the backup, and update then")
	}
	if (c.System == "windows") != (runtime.GOOS == "windows") {
		return errors.New("a backup made on Windows can only go on on Windows, and one from a Mac or Linux only on one of these")
	}
	if err := os.MkdirAll(projectsDir, 0o700); err != nil {
		return err
	}
	projectsDir, err = filepath.EvalSymlinks(projectsDir)
	if err == nil {
		data, err = filepath.EvalSymlinks(data)
	}
	if err != nil {
		return err
	}
	moved := map[string]string{c.Data: data}
	var made []string
	defer func() {
		for _, folder := range made {
			if err != nil {
				err = errors.Join(err, checkscratch.RemoveAll(folder))
			}
		}
	}()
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
		made = append(made, place)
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
				continue
			}
			moved[folder.Repository.Folder] = at
			if err := git.Rebuild(ctx, folder.Repository, at, func(old workspace.Picture, commonDir string) error {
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
		if err := get(ctx, filepath.Join(c.Data, name), filepath.Join(data, name)); err != nil {
			return err
		}
	}
	return store.Relocate(ctx, filepath.Join(dir, databaseFile), c.Data, data, projectsDir, moved)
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
