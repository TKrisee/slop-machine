package workspace

import (
	"cmp"
	"context"
	"fmt"
	"slices"
)

// History shows a project's history from its newest work on: the latest
// commits, what one commit changed, or what differs between two. With a path
// it is only what concerns that file or folder. It reads the project's own
// repository, whose settings no agent can write, and never a working copy's.
// What .env files hold stays out, as it does for the agents themselves. ready is
// the commit that is to be delivered, or "".
func (m *Manager) History(ctx context.Context, p Project, ready, commit, other, path string) (string, error) {
	const shown = 64 << 10
	tip, err := m.InternalTip(ctx, p)
	if err != nil {
		return "", err
	}
	from, err := m.published(ctx, p, cmp.Or(commit, tip), tip, ready)
	if err != nil {
		return "", err
	}
	args := []string{"log", "--max-count=50", "--date=short", "--format=%h %ad %s", from}
	switch {
	case other != "":
		to, err := m.published(ctx, p, other, tip, ready)
		if err != nil {
			return "", err
		}
		args = []string{"diff", from, to}
	case commit != "":
		args = []string{"show", "--date=short", "--format=%h %ad %s%n%b", from}
	}
	paths := []string{"--no-color", "--"}
	if path != "" {
		paths = append(paths, ":(literal)"+path)
	}
	if args[0] != "log" {
		args = append(args, "--stat", "--patch", "--no-ext-diff", "--no-textconv")
		paths = append(paths, ":(exclude,glob)**/.env*")
	}
	args = slices.Concat([]string{"--no-literal-pathspecs", "-c", "log.showSignature=false"}, args, paths)
	out, err := execGit(ctx, p.Folder, gitRun{limit: shown}, args...)
	return string(out), err
}

// published resolves a commit of the tips' history, or of a branch's or a tag's. What else the repository has, such as the operator's stash and the
// unfinished work of other agents, isn't for the one that asks.
func (m *Manager) published(ctx context.Context, p Project, name string, tips ...string) (string, error) {
	commit, err := m.resolve(ctx, p.Folder, name)
	if err != nil || slices.ContainsFunc(tips, func(tip string) bool { return tip != "" && m.isAncestor(ctx, p.Folder, commit, tip) }) {
		return commit, err
	}
	ref, err := m.line(ctx, p.Folder, "for-each-ref", "--count=1", "--contains", commit, "--format=%(refname)", "refs/heads", "refs/tags", "refs/remotes")
	if err == nil && ref == "" {
		err = fmt.Errorf("%s isn't in the project's history", name)
	}
	return commit, err
}
