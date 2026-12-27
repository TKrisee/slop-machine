package workspace

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// usesLFS reports a commit whose tree uses Git LFS: a .gitattributes
// anywhere in it names the lfs filter.
func (m *Manager) usesLFS(ctx context.Context, folder, commit string) (bool, error) {
	files, err := m.git(ctx, folder, nil, "ls-tree", "-r", "-z", "--name-only", commit)
	if err != nil {
		return false, err
	}
	attributes := slices.DeleteFunc(splitNUL(files), func(name string) bool { return path.Base(name) != ".gitattributes" })
	if len(attributes) == 0 {
		return false, nil
	}
	_, err = m.git(ctx, folder, nil, append([]string{"grep", "--quiet", "--fixed-strings", "filter=lfs", commit, "--"}, attributes...)...)
	if exitCode(err, 1) {
		return false, nil
	}
	return err == nil, err
}

// checkLFSObjects asks git-lfs whether every large file between from and to
// is present and intact locally, without moving anything, when the project
// uses Git LFS; git-lfs's own error, including a missing git-lfs, is the
// refusal.
func (m *Manager) checkLFSObjects(ctx context.Context, folder, from, to string) error {
	if lfs, err := m.usesLFS(ctx, folder, to); err != nil || !lfs {
		return err
	}
	_, err := m.git(ctx, folder, nil, "lfs", "fsck", "--objects", "--dry-run", from+".."+to)
	var gitErr *gitError
	if !errors.As(err, &gitErr) || gitErr.detail == "" {
		return err
	}
	return &DeliveryRefusedError{Detail: "git lfs: " + strings.ReplaceAll(gitErr.detail, "\n", "; ")}
}

// LFSFiles names the large files of a commit by the hash of their content, or
// those that changed since from when that isn't "".
func (m *Manager) LFSFiles(ctx context.Context, folder, from, commit string) ([]string, error) {
	if !objectID.MatchString(commit) || from != "" && !objectID.MatchString(from) {
		return nil, ErrUnsafe
	}
	if lfs, err := m.usesLFS(ctx, folder, commit); err != nil || !lfs {
		return nil, err
	}
	out, err := m.git(ctx, folder, nil, slices.DeleteFunc([]string{"lfs", "ls-files", "--long", from, commit}, func(arg string) bool { return arg == "" })...)
	if err != nil {
		return nil, fmt.Errorf("the project's large files need Git LFS: %w", err)
	}
	var files []string
	for line := range strings.Lines(string(out)) {
		if hash, _, _ := strings.Cut(line, " "); LFSHash.MatchString(hash) {
			files = append(files, hash)
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

// LFSHash is the name Git LFS gives a large file: its content's SHA-256.
var LFSHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// LFSStore is the folder in which Git LFS keeps a repository's large files.
func (m *Manager) LFSStore(ctx context.Context, folder string) (string, error) {
	out, err := m.line(ctx, folder, "lfs", "env")
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(out) {
		if store, ok := strings.CutPrefix(strings.TrimSpace(line), "LocalMediaDir="); ok {
			return filepath.FromSlash(store), nil
		}
	}
	return "", errors.New("Git LFS doesn't say where it keeps large files")
}
