package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Picture is everything of a repository that changes, at one moment. The
// objects it names never change, so they are copied after it.
type Picture struct {
	Folder, CommonDir string
	Path, Name        string            // in the project, for a submodule
	Head              string            // the branch that is checked out, or a commit
	Refs              map[string]string // to objects, with the last commit in each of the app's copies
	Aliases           map[string]string // refs to other refs
	Stashes           []stashed         // the latest first
	Settings          []string          // Git's own form, "name\nvalue"
	Shallow, Exclude  string            // Git's own files, "" for none
	Submodules        []Picture
}

type stashed struct{ Commit, About string }

// ErrBorrows is a repository that can't be copied by itself.
var ErrBorrows = errors.New("its files are partly in another repository or only online, so it can't be copied by itself")

// kept are the settings a copy needs: where it is online and who commits. The
// others can name programs, and Git would run them.
const kept = `^(remote\..*\.(url|pushurl|fetch)|branch\..*\.(remote|merge)|submodule\..*\.(url|active)|user\.(name|email))$`

// Picture reads a project's repository and those of its submodules.
func (m *Manager) Picture(ctx context.Context, projectID, folder string) (Picture, error) {
	p, err := m.picture(ctx, projectID, folder)
	if err != nil {
		return p, err
	}
	links, err := m.gitlinks(ctx, folder, "HEAD")
	if err != nil || len(links) == 0 {
		return p, err
	}
	names, err := m.submoduleNames(ctx, Project{Folder: folder}, "HEAD")
	if err != nil {
		return p, err
	}
	for _, path := range slices.Sorted(maps.Keys(links)) {
		if _, err := os.Lstat(filepath.Join(folder, path, ".git")); errors.Is(err, fs.ErrNotExist) {
			continue // it was never fetched
		}
		child, err := m.picture(ctx, projectID, filepath.Join(folder, path))
		if err != nil {
			return p, fmt.Errorf("submodule %s: %w", path, err)
		}
		child.Path, child.Name = path, names[path]
		p.Submodules = append(p.Submodules, child)
	}
	return p, nil
}

func (m *Manager) picture(ctx context.Context, projectID, folder string) (p Picture, err error) {
	repo, err := m.InspectExisting(ctx, folder)
	if err != nil {
		return p, err
	}
	p = Picture{Folder: repo.Folder, CommonDir: repo.CommonDir, Refs: map[string]string{}, Aliases: map[string]string{}}
	if _, err := os.Stat(filepath.Join(p.CommonDir, "objects", "info", "alternates")); err == nil {
		return p, ErrBorrows
	}
	if promised, err := m.line(ctx, folder, "config", "--get-regexp", `^(remote\..*\.promisor|lfs\.storage)$`); err == nil && promised != "" {
		return p, ErrBorrows
	}
	if p.Head, err = m.line(ctx, folder, "symbolic-ref", "--quiet", "HEAD"); exitCode(err, 1) {
		p.Head, err = m.line(ctx, folder, "rev-parse", "--verify", "HEAD")
	}
	if err != nil {
		return p, err
	}
	refs, err := m.git(ctx, folder, nil, "for-each-ref", "--format=%(objectname) %(refname) %(symref)")
	if err != nil {
		return p, err
	}
	for line := range strings.Lines(string(refs)) {
		switch words := strings.Fields(line); len(words) {
		case 2:
			p.Refs[words[1]] = words[0]
		case 3:
			p.Aliases[words[1]] = words[2]
		}
	}
	trees, err := m.worktrees(p.CommonDir)
	if err != nil {
		return p, err
	}
	for _, tree := range trees {
		commit, err := m.resolve(ctx, tree.GitDir, "HEAD")
		if err != nil {
			return p, err
		}
		ref := ArchiveRef(projectID, filepath.Base(m.set(tree.Path)))
		if kept := p.Refs[ref]; kept == "" || !m.isAncestor(ctx, folder, commit, kept) { // a folder that is being cleared away
			p.Refs[ref] = commit
		}
	}
	if p.Refs["refs/stash"] != "" {
		list, err := m.git(ctx, folder, nil, "stash", "list", "-z", "--format=%H %gs")
		if err != nil {
			return p, err
		}
		for _, line := range splitNUL(list) {
			commit, about, _ := strings.Cut(line, " ")
			p.Stashes = append(p.Stashes, stashed{commit, about})
		}
		delete(p.Refs, "refs/stash")
	}
	settings, err := m.git(ctx, folder, nil, "config", "--local", "--null", "--get-regexp", kept)
	if err != nil && !exitCode(err, 1) { // 1 says that there are none
		return p, err
	}
	for _, setting := range splitNUL(settings) {
		name, value, _ := strings.Cut(setting, "\n")
		p.Settings = append(p.Settings, name+"\n"+withoutSignIn(value))
	}
	for name, text := range map[string]*string{"shallow": &p.Shallow, "info/exclude": &p.Exclude} {
		data, err := os.ReadFile(filepath.Join(p.CommonDir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return p, err
		}
		*text = string(data)
	}
	return p, nil
}

// withoutSignIn leaves out of a web address the name and password, or the token
// in the place of the name.
func withoutSignIn(address string) string {
	at, err := url.Parse(address)
	if err != nil || at.User == nil || !strings.HasPrefix(at.Scheme, "http") {
		return address
	}
	at.User = nil
	return at.String()
}

// Stores are the folders with the objects that a repository's picture names,
// relative to its common directory. Git LFS has its own.
var Stores = []string{"objects", filepath.Join("lfs", "objects")}

// All is the picture and those of its submodules.
func (p Picture) All() []Picture { return append([]Picture{p}, p.Submodules...) }

// Packed lists what Git has packed in a repository. While that stays the same,
// Git hasn't tidied up, so nothing went away under a copy that is being made.
func (p Picture) Packed() ([]string, error) {
	var packs []string
	for _, repository := range p.All() {
		files, err := os.ReadDir(filepath.Join(repository.CommonDir, "objects", "pack"))
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			if filepath.Ext(file.Name()) == ".pack" {
				packs = append(packs, file.Name())
			}
		}
	}
	return packs, nil
}

// Rebuild makes the repository of a picture in a new folder. fill puts the
// objects of old into the new common directory.
func (m *Manager) Rebuild(ctx context.Context, p Picture, folder string, fill func(old Picture, commonDir string) error) error {
	common := filepath.Join(folder, ".git")
	if err := m.rebuild(ctx, p, folder, common, fill); err != nil {
		return err
	}
	for _, child := range p.Submodules {
		if err := m.rebuild(ctx, child, filepath.Join(folder, child.Path), filepath.Join(common, "modules", child.Name), fill); err != nil {
			return fmt.Errorf("submodule %s: %w", child.Path, err)
		}
	}
	return nil
}

func (m *Manager) rebuild(ctx context.Context, p Picture, folder, common string, fill func(Picture, string) error) error {
	if err := errors.Join(os.MkdirAll(folder, 0o700), os.MkdirAll(filepath.Dir(common), 0o700)); err != nil {
		return err
	}
	run := func(stdin string, args ...string) error {
		_, err := m.git(ctx, folder, []byte(stdin), args...)
		return err
	}
	format := "sha1"
	for _, object := range p.Refs {
		if len(object) == 64 {
			format = "sha256"
		}
	}
	begin := []string{"init", "--quiet", "--template=", "--object-format=" + format}
	if common != filepath.Join(folder, ".git") {
		begin = append(begin, "--separate-git-dir="+common)
	}
	if err := run("", begin...); err != nil {
		return err
	}
	if err := fill(p, common); err != nil {
		return err
	}
	for name, text := range map[string]string{"shallow": p.Shallow, "info/exclude": p.Exclude} {
		file := filepath.Join(common, name)
		if text == "" {
			continue
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(text), 0o600)); err != nil {
			return err
		}
	}
	for _, setting := range p.Settings {
		name, value, _ := strings.Cut(setting, "\n")
		if err := run("", "config", "--add", name, value); err != nil {
			return err
		}
	}
	var refs strings.Builder
	for ref, object := range p.Refs {
		fmt.Fprintf(&refs, "create %s %s\n", ref, object)
	}
	if err := run(refs.String(), "update-ref", "--stdin"); err != nil {
		return err
	}
	for ref, target := range p.Aliases {
		if err := run("", "symbolic-ref", ref, target); err != nil {
			return err
		}
	}
	for _, stash := range slices.Backward(p.Stashes) {
		if err := run("", "stash", "store", "-m", stash.About, stash.Commit); err != nil {
			return err
		}
	}
	head := []string{"update-ref", "--no-deref", "HEAD", p.Head}
	if strings.HasPrefix(p.Head, "refs/") {
		head = []string{"symbolic-ref", "HEAD", p.Head}
	}
	if err := run("", head...); err != nil {
		return err
	}
	// Everything the picture names has to be there, whatever is checked out.
	if err := run("", "rev-list", "--objects", "--quiet", "HEAD", "--all"); err != nil {
		return fmt.Errorf("the backup of %s isn't complete: %w", p.Folder, err)
	}
	if _, err := execGit(ctx, folder, gitRun{env: append([]string{"GIT_LFS_SKIP_SMUDGE=1"}, ownPrograms...)}, "reset", "--quiet", "--hard"); err != nil {
		return err
	}
	if large, err := m.usesLFS(ctx, folder, "HEAD"); err != nil || !large {
		return err
	}
	// Nobody may have switched Git LFS on for this computer yet. The files come
	// from the copy, never from the internet.
	if err := errors.Join(run("", "lfs", "install", "--local", "--skip-repo"), run("", "lfs", "checkout")); err != nil {
		return fmt.Errorf("the project's large files need Git LFS: %w", err)
	}
	return nil
}
