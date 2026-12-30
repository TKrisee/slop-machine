package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Check commits the folder's work and has run check that commit right there,
// with the folder's build caches. The commit is what later gets combined and
// delivered. Afterwards the folder is as committed again.
func (m *Manager) Check(ctx context.Context, tree Worktree, subject string, run func(commit string) error) error {
	commit, err := m.BeginCheck(ctx, tree, subject)
	if err != nil {
		return err
	}
	return errors.Join(run(commit), m.Restore(context.WithoutCancel(ctx), tree))
}

// BeginCheck commits the folder's work. What is done there from now on is undone by Restore.
func (m *Manager) BeginCheck(ctx context.Context, tree Worktree, subject string) (commit string, err error) {
	if commit, err = m.Commit(ctx, tree, subject); err != nil {
		return "", err
	}
	return commit, os.WriteFile(checkMark(tree), nil, 0o600)
}

// checkMark is there while a check runs in the folder.
func checkMark(tree Worktree) string { return filepath.Join(tree.GitDir, "agentchat-check") }

// UndoCheck restores a folder that is used again if the app was stopped in the
// middle of a check in it.
func (m *Manager) UndoCheck(ctx context.Context, tree Worktree) error {
	if _, err := os.Lstat(checkMark(tree)); err != nil {
		return nil
	}
	return m.Restore(ctx, tree)
}

// Restore puts the folder and its submodules back to their last commit. Files
// Git ignores stay: they are the build caches.
func (m *Manager) Restore(ctx context.Context, tree Worktree) error {
	if err := m.PointGit(tree); err != nil {
		return err
	}
	for _, t := range tree.repositories() {
		if err := m.undo(ctx, t); err != nil {
			return err
		}
	}
	if err := os.Remove(checkMark(tree)); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *Manager) undo(ctx context.Context, tree Worktree) error {
	_, err := m.gitIn(ctx, tree, nil, "reset", "--quiet", "--hard")
	if err == nil {
		_, err = m.gitIn(ctx, tree, nil, "clean", "--quiet", "-ffd")
	}
	return err
}

// putBack undoes what changed in a submodule that the work only reads. Its
// worker couldn't, as it may not write there. New files are what programs leave,
// such as their caches, so only a changed file is an error. The next Commit
// finds nothing to put back.
func (m *Manager) putBack(ctx context.Context, sub SubmoduleCheckout) error {
	if files, _, err := m.ownChanges(ctx, sub.Tree); err != nil || len(files) == 0 {
		return err
	}
	out, err := m.gitIn(ctx, sub.Tree, nil, "diff", "--name-only", "--no-renames", "-z", "HEAD")
	if err == nil {
		err = m.undo(ctx, sub.Tree)
	}
	changed := splitNUL(out)
	if err != nil || len(changed) == 0 {
		return err
	}
	for i, file := range changed {
		changed[i] = path.Join(sub.Path, file)
	}
	return fmt.Errorf("%w: submodule %q is read-only in this work, so the app has put back what changed there: %s. Go on without that change, or report that this work has to write there", ErrUnsafe, sub.Path, strings.Join(changed, ", "))
}

// Place moves a finished part's folder and its siblings to other commits,
// by repository, for its check to run once more. Its build caches stay.
func (m *Manager) Place(ctx context.Context, tree Worktree, commits map[string]string) error {
	for _, member := range append([]Worktree{tree}, tree.Siblings...) {
		commit := commits[member.Project.CommonDir]
		if _, err := m.gitIn(ctx, member, nil, "checkout", "--quiet", "--force", "--detach", commit); err != nil {
			return err
		}
		if len(member.Submodules) == 0 {
			continue
		}
		links, err := m.gitlinks(ctx, member.Project.Folder, commit)
		if err != nil {
			return err
		}
		for _, child := range member.Submodules {
			if _, err := m.gitIn(ctx, child.Tree, nil, "checkout", "--quiet", "--force", "--detach", links[child.Path]); err != nil {
				return err
			}
		}
	}
	return m.Restore(ctx, tree)
}

// Continue puts into a new folder how far an earlier one came: a commit on the
// same base, which stays the folder's, so that all of the work gets combined. On
// another base the work would undo what the others did since.
func (m *Manager) Continue(ctx context.Context, tree Worktree, commit string) error {
	if !m.isAncestor(ctx, tree.Project.Folder, tree.Base, commit) {
		return fmt.Errorf("%w: the work begun before doesn't build on the folder's commit", ErrUnsafe)
	}
	commits := map[string]string{tree.Project.CommonDir: commit}
	for _, sibling := range tree.Siblings {
		commits[sibling.Project.CommonDir] = sibling.Base
	}
	return m.Place(ctx, tree, commits)
}

// Update brings into a worker's folder what was combined since its work
// began, with the work itself on top, and lists the files that differ. A
// conflict with the work leaves the folder as it is.
func (m *Manager) Update(ctx context.Context, tree Worktree, subject string) (Worktree, []string, error) {
	var files []string
	tree.Siblings = slices.Clone(tree.Siblings)
	base, commits, folders := tree.Base, map[string]string{}, []*Worktree{&tree}
	for i := range tree.Siblings {
		folders = append(folders, &tree.Siblings[i])
	}
	for _, folder := range folders {
		tip, err := m.InternalTip(ctx, folder.Project)
		if err != nil {
			return tree, nil, err
		}
		changed, err := m.ChangedFiles(ctx, folder.Project, folder.Base, tip)
		if err != nil {
			return tree, nil, err
		}
		folder.Base, commits[folder.Project.CommonDir], files = tip, tip, append(files, changed...)
	}
	if len(files) == 0 {
		return tree, nil, nil
	}
	work, err := m.Commit(ctx, tree, subject)
	if err != nil {
		return tree, nil, err
	}
	combined, err := m.Combine(ctx, tree.Project, tree.Base, base, work, subject)
	if err != nil {
		return tree, nil, err
	}
	commits[tree.Project.CommonDir] = combined.Commit
	return tree, files, m.Place(context.WithoutCancel(ctx), tree, commits) // never half of it
}

// Commit commits every change in the folder that Git doesn't ignore,
// submodules first, since the project records their commits. A merge in
// progress there is concluded. It returns the folder's last commit when
// nothing changed since.
func (m *Manager) Commit(ctx context.Context, tree Worktree, subject string) (string, error) {
	paths, unstaged, err := m.ownChanges(ctx, tree)
	if err != nil {
		return "", err
	}
	for _, path := range paths {
		if ownRepository(path) {
			return "", fmt.Errorf("%w: %s is a Git repository of its own, so its files can't be committed. The project already has its repository. Remove that folder and set it up again without Git: with the tool's own option for that, such as --disable-git, or by hand", ErrUnsafe, path)
		}
		_, gone := os.Lstat(filepath.Join(tree.Path, path))
		if err := refusePath(tree.Project, path, gone == nil); err != nil {
			return "", err
		}
	}
	var changed error // in submodules it only reads
	for _, sub := range tree.Project.Submodules {
		at := slices.IndexFunc(tree.Submodules, func(c SubmoduleCheckout) bool { return c.Path == sub.Path })
		files, readErr := os.ReadDir(filepath.Join(tree.Path, sub.Path))
		filled := slices.ContainsFunc(files, func(file os.DirEntry) bool { return file.Name() != ".git" })
		if at < 0 {
			if filled {
				return "", fmt.Errorf("%w: submodule %q isn't part of this work, so the files put there can't be committed. Remove them", ErrUnsafe, sub.Path)
			}
			continue
		}
		child := tree.Submodules[at]
		if child.ReadOnly {
			changed = errors.Join(changed, m.putBack(ctx, child))
			continue
		}
		if !filled && readErr == nil { // a command has emptied it, which is nobody's work, unless a merge is staged there
			if _, err := m.gitIn(ctx, child.Tree, nil, "diff", "--cached", "--quiet"); err == nil {
				if err := m.undo(ctx, child.Tree); err != nil {
					return "", err
				}
			}
		}
		link, err := m.Commit(ctx, child.Tree, subject)
		if err != nil {
			return "", fmt.Errorf("submodule %q: %w", sub.Path, err)
		}
		if _, err := m.gitIn(ctx, tree, nil, "update-index", "--cacheinfo", "160000", link, sub.Path); err != nil {
			return "", err
		}
	}
	if changed != nil {
		return "", changed
	}
	if len(unstaged) != 0 {
		if err := m.onPaths(ctx, tree, unstaged, "add"); err != nil {
			return "", err
		}
	}
	args := []string{"commit", "--quiet", "--no-verify", "-m", subject}
	if _, err := m.resolveIn(ctx, tree, "MERGE_HEAD"); err != nil {
		if _, err := m.gitIn(ctx, tree, nil, "diff", "--cached", "--quiet", "--ignore-submodules=none"); err == nil {
			return m.resolveIn(ctx, tree, "HEAD")
		} else if !exitCode(err, 1) {
			return "", err
		}
		args = append(args, "--no-gpg-sign") // a delivered commit is signed instead
	}
	if err := m.refuseKeys(ctx, tree); err != nil {
		return "", err
	}
	if _, err := m.gitIn(ctx, tree, nil, args...); err != nil {
		return "", err
	}
	return m.resolveIn(ctx, tree, "HEAD")
}

// refusePath refuses a changed file that no agent's commit may have. there
// says that the change leaves the file there.
func refusePath(p Project, path string, there bool) error {
	switch {
	case len(p.Submodules) != 0 && strings.EqualFold(path, ".gitmodules"):
		return fmt.Errorf("%w: changing submodule definitions is not supported", ErrUnsafe)
	case strings.EqualFold(path, ".lfsconfig"): // agents can't change where Git LFS sends large files
		return fmt.Errorf("%w: .lfsconfig says where Git LFS sends large files, and agents can't change that, so it wasn't committed. Leave it out of the change", ErrUnsafe)
	case there && secretFileName(path):
		return fmt.Errorf("%w: %q looks like a file with passwords or keys, so it wasn't committed. Leave it out of the change, or commit a template such as .env.example instead", ErrUnsafe, path)
	}
	return nil
}

// privateKeys refuses files that hold a private key. grep runs git grep on
// them with these arguments.
func privateKeys(names []string, grep func(args ...string) ([]byte, error)) error {
	for names := range slices.Chunk(names, 100) { // Windows takes 32,767 characters, and paths are long
		found, err := grep(append([]string{"--"}, names...)...)
		if err != nil && !exitCode(err, 1) {
			return err
		}
		if len(found) != 0 {
			return fmt.Errorf("%w: these files hold a private key, so nothing was committed: %s", ErrUnsafe, strings.Join(splitNUL(found), ", "))
		}
	}
	return nil
}

// grepKeys is the git grep that finds private keys.
var grepKeys = []string{"grep", "-I", "-l", "-z", "-e", "^-----BEGIN .*PRIVATE KEY-----[[:space:]]*$"}

// refuseKeys finds a private key among the staged files. They don't stay
// staged then, so the worker can put it right.
func (m *Manager) refuseKeys(ctx context.Context, tree Worktree) error {
	out, err := m.gitIn(ctx, tree, nil, "diff", "--cached", "--name-only", "--diff-filter=ACMRT", "--no-renames", "-z")
	if err != nil {
		return err
	}
	staged := splitNUL(out)
	err = privateKeys(staged, func(args ...string) ([]byte, error) {
		return m.gitIn(ctx, tree, nil, slices.Concat(grepKeys, []string{"--cached"}, args)...)
	})
	if errors.Is(err, ErrUnsafe) {
		err = errors.Join(err, m.onPaths(ctx, tree, staged, "reset", "--quiet"))
	}
	return err
}

// onPaths runs a Git command in the folder on exactly these paths.
func (m *Manager) onPaths(ctx context.Context, tree Worktree, paths []string, command ...string) error {
	_, err := m.gitIn(ctx, tree, []byte(strings.Join(paths, "\x00")), append(command, "--pathspec-from-file=-", "--pathspec-file-nul")...)
	return err
}

// ownChanges are the changed and new files Git doesn't ignore, besides those
// in submodules. A rename is its old and its new path. Git never enters a
// submodule here: it would use the .git there, which is the agent's. unstaged
// are those the index doesn't have yet: "git add" fails on a deleted file that
// is already out of it, as in a folder with a conflict.
func (m *Manager) ownChanges(ctx context.Context, tree Worktree) (paths, unstaged []string, err error) {
	out, err := m.gitIn(ctx, tree, nil, "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=all")
	if err != nil {
		return nil, nil, err // the list may be cut off
	}
	for _, entry := range splitNUL(out) {
		paths = append(paths, entry[3:])
		if entry[1] != ' ' {
			unstaged = append(unstaged, entry[3:])
		}
	}
	return paths, unstaged, nil
}

// ownRepository says whether Git listed path as a repository of its own,
// whose files it doesn't list or commit.
func ownRepository(path string) bool { return strings.HasSuffix(path, "/") }

// Diff is what a folder's commit changed since its work began, in its
// submodules too.
func (m *Manager) Diff(ctx context.Context, tree Worktree, commit string) ([]byte, error) {
	return m.gitIn(ctx, tree, nil, "diff", "--no-ext-diff", "--no-color", "--submodule=diff", tree.Base, commit)
}

// ChangedFiles lists the files that differ between two commits of the
// project, those in submodules under the submodule's path. A rename is its
// old and its new path.
func (m *Manager) ChangedFiles(ctx context.Context, p Project, from, to string) ([]string, error) {
	out, err := m.git(ctx, p.Folder, nil, "diff-tree", "--no-commit-id", "--name-only", "--no-renames", "--ignore-submodules=none",
		"--no-ext-diff", "--no-textconv", "-r", "-z", from, to, "--")
	if err != nil {
		return nil, err
	}
	paths := splitNUL(out)
	if len(p.Submodules) == 0 {
		return paths, nil
	}
	old, next, err := m.LinkPair(ctx, p, from, to)
	if err != nil {
		return nil, err
	}
	for _, sub := range p.Submodules {
		// A computer that helps has only the submodules its part gets.
		if old[sub.Path] == next[sub.Path] || sub.Repository.Folder == "" {
			continue
		}
		files, err := m.ChangedFiles(ctx, sub.Repository, old[sub.Path], next[sub.Path])
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			paths = append(paths, path.Join(sub.Path, file))
		}
	}
	return paths, nil
}
