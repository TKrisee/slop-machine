package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/TKrisee/slop-machine/internal/store"
)

// FindPiece finds the piece in what is finished of the project, on its own branch,
// and gives that branch's tip.
func (m *Manager) FindPiece(ctx context.Context, project Project, piece store.Piece) (tip string, err error) {
	if tip, err = m.InternalTip(ctx, project); err != nil {
		return "", err
	}
	if outside := slices.IndexFunc(piece.Files, func(file string) bool { return !fs.ValidPath(file) }); outside >= 0 {
		return "", fmt.Errorf("%q isn't in %q: take as top a folder that holds all of it", piece.Files[outside], piece.Top)
	}
	for _, name := range piece.Paths() {
		if name == "." || !fs.ValidPath(name) {
			return "", fmt.Errorf("%q isn't a part of the project", name)
		}
		kind, err := m.line(ctx, project.Folder, "ls-tree", "--format=%(objecttype)", tip, "--", name)
		if err != nil {
			return "", err
		}
		if kind != "tree" && (kind != "blob" || len(piece.Files) == 0) {
			return "", fmt.Errorf("there is no %q in what is finished of the project", name)
		}
	}
	return tip, nil
}

// CreateFrom makes a new folder with a repository of its own, whose first commit has a
// piece of another project's, with its Top as the new folder. It only reads there. Git
// writes the files as in a checkout, so what Git LFS keeps is there itself.
func (m *Manager) CreateFrom(ctx context.Context, folder string, from Project, piece store.Piece, title string) (Project, error) {
	return m.create(ctx, folder, title, func(folder string) error {
		tip, err := m.FindPiece(ctx, from, piece)
		if err != nil {
			return err
		}
		inside := filepath.Join(folder, ".git", "piece") // on the new folder's disk, and gone with it
		run := gitRun{env: []string{"GIT_INDEX_FILE=" + inside + ".index"}}
		if _, err := execGit(ctx, from.Folder, run, "read-tree", tip); err != nil {
			return err
		}
		if run.stdin, err = execGit(ctx, from.Folder, run, append([]string{"ls-files", "-z", "--"}, piece.Paths()...)...); err != nil {
			return err
		}
		if _, err := execGit(ctx, from.Folder, run, "checkout-index", "-z", "--stdin", "--prefix="+filepath.ToSlash(inside)+"/"); err != nil {
			return err
		}
		top := filepath.Join(inside, filepath.FromSlash(piece.Top))
		entries, err := os.ReadDir(top)
		for _, entry := range entries {
			err = errors.Join(err, os.Rename(filepath.Join(top, entry.Name()), filepath.Join(folder, entry.Name())))
		}
		return errors.Join(err, os.RemoveAll(inside), os.Remove(inside+".index"))
	})
}
