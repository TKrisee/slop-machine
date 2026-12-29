package workspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
)

// ChildDelivery is a submodule's part of a delivery. Parent == Candidate
// means the milestone doesn't change it.
type ChildDelivery struct {
	Path              string
	Repository        Project
	Parent, Candidate string
}

// PrepareDelivery makes the milestone, the changes between anchor and tip,
// one commit on anchor in the project and in each submodule it changed, for
// the caller to review before Deliver. These are the files the workers
// checked.
func (m *Manager) PrepareDelivery(ctx context.Context, project Project, anchor, tip, subject string) (Delivery, error) {
	delivery := Delivery{TargetRef: project.TargetRef, Anchor: anchor, Tip: tip, Parent: anchor}
	return delivery, m.makeCandidate(ctx, project, &delivery, subject, nil)
}

// DeliverAsIs delivers candidate, finished work that is in the upstream or on
// its way there, with the commits it has.
func (m *Manager) DeliverAsIs(ctx context.Context, project Project, anchor, tip, candidate string) (Delivery, error) {
	delivery := Delivery{TargetRef: project.TargetRef, Anchor: anchor, Tip: tip, Parent: anchor, Candidate: candidate}
	if err := m.verifyProject(ctx, project); err != nil || len(project.Submodules) == 0 {
		return delivery, err
	}
	if err := m.verifyAttachedSubmodules(ctx, project); err != nil {
		return delivery, err
	}
	old, links, err := m.LinkPair(ctx, project, "HEAD", candidate)
	if err != nil {
		return delivery, err
	}
	for _, s := range project.Submodules {
		delivery.Children = append(delivery.Children, ChildDelivery{Path: s.Path, Repository: s.Repository, Parent: old[s.Path], Candidate: links[s.Path]})
	}
	return delivery, nil
}

// CatchUp puts a delivery's work on the operator's branches as they are now,
// after the operator moved one: the commit in each repository that moved goes
// onto its branch's tip. The caller checks the result again.
func (m *Manager) CatchUp(ctx context.Context, project Project, delivery Delivery, subject string) (Delivery, error) {
	onto := func(repo Project, base string) (string, error) {
		tip, err := m.TargetTip(ctx, repo)
		if err == nil && m.isAncestor(ctx, repo.Folder, tip, base) {
			return base, nil // the branch only has to move forward
		}
		return tip, err
	}
	var err error
	if delivery.Parent, err = onto(project, delivery.Anchor); err != nil {
		return delivery, err
	}
	return delivery, m.makeCandidate(ctx, project, &delivery, subject, onto)
}

func (m *Manager) makeCandidate(ctx context.Context, project Project, delivery *Delivery, subject string, onChild func(Project, string) (string, error)) error {
	if err := m.verifyProject(ctx, project); err != nil {
		return err
	}
	if err := m.verifyAttachedSubmodules(ctx, project); err != nil {
		return err
	}
	var err error
	delivery.Candidate, delivery.Children, err = m.put(ctx, project, delivery.Parent, delivery.Anchor, delivery.Tip, onChild, func(folder, files, parent string) (string, error) {
		if m.Signs(ctx, folder) {
			return m.commitTree(ctx, folder, files, parent, subject, "-S")
		}
		return m.commitTree(ctx, folder, files, parent, subject)
	})
	return err
}

// Signs reports whether the operator signs the commits made in this folder.
func (m *Manager) Signs(ctx context.Context, folder string) bool {
	sign, _ := m.line(ctx, folder, "config", "--type=bool", "--get", "commit.gpgSign")
	return sign == "true"
}

// ChangedSubmodules lists the submodules the delivery changes.
func (d Delivery) ChangedSubmodules() []string {
	var paths []string
	for _, c := range d.Children {
		if c.Parent != c.Candidate {
			paths = append(paths, c.Path)
		}
	}
	return paths
}

// TargetTip is the commit of the operator's checked-out branch.
func (m *Manager) TargetTip(ctx context.Context, project Project) (string, error) {
	branch, err := m.line(ctx, project.Folder, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || branch != project.TargetRef {
		return "", fmt.Errorf("%w: target branch is not checked out", ErrPending)
	}
	tip, err := m.resolve(ctx, project.Folder, project.TargetRef)
	if exitCode(err, 128) {
		return "", fmt.Errorf("%w: target branch has no initial commit", ErrPending)
	}
	return tip, err
}

// The states of a delivery, as Git shows them.
const (
	Delivered = "delivered"
	Moved     = "moved"
	Ready     = "ready"
)

// move is one checked-out branch a delivery moves forward to its candidate.
type move struct {
	repo          Project
	path, ref, to string
}

// moves lists the branches a delivery moves, submodules first and the
// project last, since the project records its submodules' new commits.
func (d Delivery) moves(p Project) []move {
	var out []move
	for _, c := range d.Children {
		if c.Parent != c.Candidate {
			out = append(out, move{repo: c.Repository, path: c.Path, ref: c.Repository.TargetRef, to: c.Candidate})
		}
	}
	return append(out, move{repo: p, ref: p.TargetRef, to: d.Candidate})
}

// at reads where the move's branch is, "" when there is no such branch, and
// whether it contains the candidate already.
func (m *Manager) at(ctx context.Context, mv move) (string, bool) {
	tip, err := m.resolve(ctx, mv.repo.Folder, mv.ref)
	if err != nil {
		return "", false
	}
	return tip, tip == mv.to || m.isAncestor(ctx, mv.repo.Folder, mv.to, tip)
}

// DeliveryState only reads Git. A delivery is Delivered once the project's
// branch contains its candidate, Moved when the operator's branch (or a
// submodule's) can't fast-forward to it any more, and Ready otherwise.
func (m *Manager) DeliveryState(ctx context.Context, project Project, d Delivery) (string, error) {
	if err := m.verifyProject(ctx, project); err != nil {
		return "", err
	}
	moves := d.moves(project)
	if _, done := m.at(ctx, moves[len(moves)-1]); done {
		return Delivered, nil
	}
	for _, mv := range moves {
		if tip, done := m.at(ctx, mv); !done && !m.isAncestor(ctx, mv.repo.Folder, tip, mv.to) {
			return Moved, nil
		}
	}
	return Ready, nil
}

func (m *Manager) isAncestor(ctx context.Context, folder, commit, tip string) bool {
	_, err := m.line(ctx, folder, "merge-base", "--is-ancestor", commit, tip)
	return err == nil
}

// Deliver moves each branch that doesn't have its candidate yet, submodules
// first, with `git merge --ff-only`, so Git refuses rather than overwrite
// anything. Running it again after a crash finishes what is left.
func (m *Manager) Deliver(ctx context.Context, project Project, d Delivery) error {
	defer open(project.Folder, d.Open)()
	for _, mv := range d.moves(project) {
		tip, done := m.at(ctx, mv)
		if done {
			continue
		}
		if !m.isAncestor(ctx, mv.repo.Folder, tip, mv.to) {
			return fmt.Errorf("%w: %s moved", ErrStale, mv.ref)
		}
		if _, err := m.TargetTip(ctx, mv.repo); err != nil {
			return branchError(mv.path, err)
		}
		if err := m.fastForward(ctx, mv); err != nil {
			return err
		}
	}
	return nil
}

// fastForward is `git merge --ff-only`. When Git refuses, the error names
// the files Git names.
func (m *Manager) fastForward(ctx context.Context, mv move) error {
	_, err := m.line(ctx, mv.repo.Folder, "merge", "--ff-only", "--no-overwrite-ignore", "--no-autostash", mv.to)
	refused := &DeliveryRefusedError{}
	refused.addNamed(mv.path, err)
	if len(refused.Paths) != 0 {
		return refused
	}
	return err
}

// protected lists the write-protected folders in which the move has something
// to write, relative to the repository. On Windows the mark on a folder stops
// nobody.
func (m *Manager) protected(ctx context.Context, mv move) []string {
	files, err := m.ChangedFiles(ctx, Project{Folder: mv.repo.Folder}, mv.ref, mv.to)
	if err != nil || runtime.GOOS == "windows" {
		return nil // Git says itself what is wrong
	}
	found := map[string]bool{}
	for _, file := range files {
		if slices.ContainsFunc(mv.repo.Submodules, func(sub Submodule) bool { return sub.Path == file }) {
			continue // it moves by itself
		}
		folder := path.Dir(file)
		info, err := os.Lstat(filepath.Join(mv.repo.Folder, folder))
		for errors.Is(err, os.ErrNotExist) && folder != "." { // Git makes it in the one above
			folder = path.Dir(folder)
			info, err = os.Lstat(filepath.Join(mv.repo.Folder, folder))
		}
		if err == nil && info.IsDir() && info.Mode()&0o200 == 0 {
			found[folder] = true
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// open lets Git write in these protected folders of a project, and returns what
// protects them again. It never leaves the project, whatever a move puts there.
func open(project string, folders []string) (protect func()) {
	root, err := os.OpenRoot(project)
	if err != nil {
		return func() {} // Git says itself what is wrong
	}
	change := func(mode func(os.FileMode) os.FileMode) {
		for _, folder := range folders {
			if info, err := root.Lstat(folder); err == nil && info.IsDir() { // the move can have put something else there
				_ = root.Chmod(folder, mode(info.Mode()))
			}
		}
	}
	change(func(mode os.FileMode) os.FileMode { return mode | 0o200 })
	return func() {
		change(func(mode os.FileMode) os.FileMode { return mode &^ 0o200 })
		_ = root.Close()
	}
}
