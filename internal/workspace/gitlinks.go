package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/TKrisee/slop-machine/internal/store"
)

// gitlinks reads trees, never URLs, remote configuration, or nested worktrees.
func (m *Manager) gitlinks(ctx context.Context, folder, commit string) (map[string]string, error) {
	if commit != "HEAD" && !objectID.MatchString(commit) {
		return nil, ErrUnsafe
	}
	links, safe := make(map[string]string), true
	err := m.readTree(ctx, folder, commit, func(kind, path string) {
		if strings.HasPrefix(kind, "160000 ") {
			oid, valid := strings.CutPrefix(kind, "160000 commit ")
			safe = safe && valid && objectID.MatchString(oid) && store.RepoPath(path)
			links[path] = oid
		}
	})
	if err == nil && !safe {
		err = ErrUnsafe
	}
	return links, err
}

// readTree calls each with everything in a commit or tree, folders too: its
// mode, type and hash, and its path. A tree of a few kilobytes can have
// millions of files, as folders with the same content are there only once. One
// whose list is longer than treeLimit is refused, and nobody has to hold it.
func (m *Manager) readTree(ctx context.Context, folder, tree string, each func(kind, path string)) error {
	list := &treeList{left: m.treeLimit, each: each}
	_, err := execGit(ctx, folder, gitRun{out: list}, "ls-tree", "-r", "-t", "-z", tree, "--")
	if list.left < 0 {
		return fmt.Errorf("%w: there are too many files for the app", ErrUnsafe)
	}
	return err
}

// treeList reads what git ls-tree -z writes.
type treeList struct {
	left int
	rest []byte // of an entry whose end hasn't come yet
	each func(kind, path string)
}

func (l *treeList) Write(p []byte) (int, error) {
	if l.left -= len(p); l.left < 0 {
		return 0, ErrUnsafe
	}
	size := len(p)
	for {
		part, after, whole := bytes.Cut(p, []byte{0})
		l.rest = append(l.rest, part...)
		if !whole {
			return size, nil
		}
		kind, path, _ := strings.Cut(string(l.rest), "\t")
		l.each(kind, path)
		l.rest, p = l.rest[:0], after
	}
}

// Links are the commits the project records for its submodules at revision, by
// path. A submodule added or removed since the project was attached is refused.
func (m *Manager) Links(ctx context.Context, project Project, revision string) (map[string]string, error) {
	links, err := m.gitlinks(ctx, project.Folder, revision)
	if err != nil {
		return nil, err
	}
	if len(links) != len(project.Submodules) {
		return nil, fmt.Errorf("%w: the set of submodules changed", ErrStale)
	}
	for _, child := range project.Submodules {
		if links[child.Path] == "" {
			return nil, fmt.Errorf("%w: submodule %q moved or was removed", ErrStale, child.Path)
		}
	}
	return links, nil
}

// LinkPair is Links at two revisions.
func (m *Manager) LinkPair(ctx context.Context, project Project, first, second string) (one, two map[string]string, err error) {
	if one, err = m.Links(ctx, project, first); err == nil {
		two, err = m.Links(ctx, project, second)
	}
	return one, two, err
}

// treeWithLinks is the files of base, a commit or a tree, with each
// submodule path in links recorded at its commit.
func (m *Manager) treeWithLinks(ctx context.Context, folder, base string, links map[string]string) (string, error) {
	tmp, err := os.MkdirTemp(m.root, "index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	run := gitRun{env: []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}}
	if _, err := execGit(ctx, folder, run, "read-tree", base); err != nil {
		return "", err
	}
	for path, commit := range links {
		if _, err := execGit(ctx, folder, run, "update-index", "--cacheinfo", "160000", commit, path); err != nil {
			return "", err
		}
	}
	out, err := execGit(ctx, folder, run, "write-tree")
	return strings.TrimSpace(string(out)), err
}
