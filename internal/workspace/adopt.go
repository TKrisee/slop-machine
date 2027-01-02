package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Adopt takes over what another computer committed on a project's commit base.
// from is the project with the repositories the work is in now: a submodule's
// is another one only when the work may change it (writable), and none of them
// is one of the operator's. Everything Commit refuses in a folder here is
// refused before anything reaches the operator's repositories. There ref holds
// the work, in the submodules first, since the project records their commits.
func (m *Manager) Adopt(ctx context.Context, p, from Project, base, commit, ref string, writable []string) error {
	old, links, err := m.LinkPair(ctx, from, base, commit)
	if err != nil {
		return err
	}
	if err := m.refuseChanges(ctx, from, base, commit); err != nil {
		return err
	}
	var changed []int
	for i, sub := range from.Submodules {
		before, after := old[sub.Path], links[sub.Path]
		if before == after {
			continue
		}
		changed = append(changed, i)
		if !slices.Contains(writable, sub.Path) {
			return fmt.Errorf("%w: submodule %q is read-only in this work, but its commit changed", ErrUnsafe, sub.Path)
		}
		// One in it, which Commit can't make, would stop all work on the project.
		if _, err := m.Links(ctx, sub.Repository, after); err != nil {
			return fmt.Errorf("submodule %q: %w", sub.Path, err)
		}
		if err := m.refuseChanges(ctx, sub.Repository, before, after); err != nil {
			return fmt.Errorf("submodule %q: %w", sub.Path, err)
		}
	}
	for _, i := range changed {
		sub := from.Submodules[i]
		if err := m.takeOver(ctx, p.Submodules[i].Repository.Folder, sub.Repository.Folder, links[sub.Path], ref); err != nil {
			return fmt.Errorf("submodule %q: %w", sub.Path, err)
		}
	}
	return m.takeOver(ctx, p.Folder, from.Folder, commit, ref)
}

// refuseChanges refuses what Commit refuses in the files that differ between
// two commits.
func (m *Manager) refuseChanges(ctx context.Context, p Project, base, commit string) error {
	out, err := m.git(ctx, p.Folder, nil, "diff-tree", "--no-commit-id", "--name-status", "--no-renames", "--no-ext-diff", "-r", "-z", base, commit, "--")
	if err != nil {
		return err
	}
	var there []string
	for change := range slices.Chunk(splitNUL(out), 2) {
		if err := refusePath(p, change[1], change[0] != "D"); err != nil {
			return err
		}
		if change[0] != "D" {
			there = append(there, change[1])
		}
	}
	return privateKeys(there, func(args ...string) ([]byte, error) {
		return m.git(ctx, p.Folder, nil, slices.Concat(grepKeys, []string{commit}, args)...)
	})
}

// takeOver copies exactly this commit from the app's own repository in from
// into the one in folder, on ref. No ref has it any more there when more was
// sent since.
func (m *Manager) takeOver(ctx context.Context, folder, from, commit, ref string) error {
	run := gitRun{env: ownPrograms}
	_, err := execGit(ctx, folder, run, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--no-auto-maintenance", "--no-write-fetch-head", from, "+"+commit+":"+ref)
	return err
}

// Release lets go of what Adopt keeps on ref, once it is combined.
func (m *Manager) Release(ctx context.Context, p Project, ref string) error {
	for _, repo := range repos(p) {
		if _, err := m.line(ctx, repo.Repository.Folder, "update-ref", "-d", ref); err != nil {
			return err
		}
	}
	return nil
}

// KeepWork keeps a commit as the work in a folder that goes on somewhere else,
// where the folder's own work would be kept.
func (m *Manager) KeepWork(ctx context.Context, projectID string, tree Worktree, commit string) error {
	_, err := m.line(ctx, tree.Project.Folder, "update-ref", m.workRef(projectID, tree), commit)
	return err
}

// LastWork is the last commit kept there, for one on another computer the last
// that has come from it, or "" when there is nothing to go on with. The folder's
// base becomes the project's commit that it builds on, which is older when
// others' work was brought in since. Without a folder it is what the part has
// left from an earlier plan (NameWork), if Commit would take it.
func (m *Manager) LastWork(ctx context.Context, projectID, part string, tree *Worktree) (commit string, err error) {
	ref, base := m.workRef(projectID, *tree), tree.Base
	if tree.Path == "" {
		ref, base = partRef(part)+"/work", partRef(part)+"/base"
	}
	if commit, err = m.line(ctx, tree.Project.Folder, "for-each-ref", "--format=%(objectname)", ref); err != nil || commit == "" {
		return "", err
	}
	if base, err = m.line(ctx, tree.Project.Folder, "merge-base", base, commit); err != nil || base == commit {
		return "", err
	}
	tree.Base = base
	return commit, m.refuseChanges(ctx, tree.Project, base, commit)
}

// NameWork keeps under the part's ID where its folder's work goes and what that
// builds on, for a later plan that lists the part again.
func (m *Manager) NameWork(ctx context.Context, projectID, part string, tree Worktree) error {
	_, err := m.line(ctx, tree.Project.Folder, "update-ref", partRef(part)+"/base", tree.Base)
	if err == nil {
		_, err = m.line(ctx, tree.Project.Folder, "symbolic-ref", partRef(part)+"/work", m.workRef(projectID, tree))
	}
	return err
}

// ForgetWork is for a part whose work is combined.
func (m *Manager) ForgetWork(ctx context.Context, part string, p Project) error {
	_, err := m.git(ctx, p.Folder, []byte("delete "+partRef(part)+"/work\ndelete "+partRef(part)+"/base\n"), "update-ref", "--no-deref", "--stdin")
	return err
}

func partRef(part string) string { return "refs/agentchat/parts/" + strings.ReplaceAll(part, ":", "/") }

// workRef is named after the folder's set, and for one on another computer after
// what comes from there (package transfer).
func (m *Manager) workRef(projectID string, tree Worktree) string {
	if tree.On != "" {
		return ArchiveRef(projectID, filepath.Base(tree.GitDir))
	}
	return ArchiveRef(projectID, filepath.Base(m.set(tree.Path)))
}
