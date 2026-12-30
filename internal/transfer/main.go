package transfer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Main is the main computer's side.
type Main struct {
	Root       string // a folder of its own, one folder in it for each attempt
	Workspaces *workspace.Manager
	Limit      int64 // the most one attempt may send, in bytes
}

// Attempt serves the files of one attempt and takes its work back. Its handler
// is for the other computer's Client, and its methods for one caller at a time.
type Attempt struct {
	http.Handler
	Assignment Assignment // to send to the other computer, again after Update
	main       *Main
	writable   []string // the submodules that the part may change
	dir        string
	repos      map[string]*repository
	open       context.Context // until Close, which ends every request
	end        context.CancelFunc
	receiving  turn  // one at a time, so that together they stay within the limit
	arrived    int64 // the size of the files sent, -1 before it is asked for
	offered    atomic.Pointer[offer]
}

// offer is what the parts before gave the customer.
type offer struct {
	files []File
	paths map[string]string // here, by their hash
}

// repository is a folder of the project or a submodule. The other computer
// reads from out, which it can't write to and which has only the commits it is
// given. It writes to in, which borrows from out.
type repository struct {
	source   workspace.Project // the operator's
	out, in  string
	writable bool
	mu       sync.Mutex
	store    string // where Git LFS keeps the operator's large files, once asked for
}

// Open makes the folders for an attempt at a project's part, or finds those from
// before a restart. The part's tree says what goes out, and takes the same then,
// also when Update gave newer commits since. begun is how far an earlier attempt
// came on its Base, as Take brought it here, or "".
func (m *Main) Open(ctx context.Context, project, attempt string, tree workspace.Worktree, begun string) (*Attempt, error) {
	dir, err := under(m.Root, attempt)
	if err != nil {
		return nil, err
	}
	a := &Attempt{main: m, dir: dir, receiving: make(turn, 1), arrived: -1, repos: map[string]*repository{}, Assignment: Assignment{Project: project, Attempt: attempt}}
	a.offered.Store(&offer{})
	a.open, a.end = context.WithCancel(context.Background())
	a.Handler = a.whileOpen(a.paths())
	if err := os.MkdirAll(filepath.Join(dir, "sent"), 0o700); err != nil {
		return nil, err
	}
	var paths, commits []string
	folders := append([]workspace.Worktree{tree}, tree.Siblings...)
	for _, folder := range folders {
		paths = append(paths, folder.Project.Folder)
	}
	layout, err := workspace.CompositeLayout(paths)
	if err != nil {
		return nil, err
	}
	for i, folder := range folders {
		f := Folder{Path: filepath.ToSlash(layout[i]), Repo: fmt.Sprint(i)}
		if err := a.add(ctx, f.Repo, folder.Project, folder.Base, i == 0); err != nil {
			return nil, err
		}
		for at, sub := range folder.Project.Submodules {
			s := Submodule{Path: sub.Path, Name: sub.Name}
			if slices.ContainsFunc(folder.Submodules, func(there workspace.SubmoduleCheckout) bool { return there.Path == sub.Path }) {
				s.Repo = fmt.Sprintf("%d.%d", i, at)
				if err := a.add(ctx, s.Repo, sub.Repository, folder.Base, false); err != nil {
					return nil, err
				}
			}
			f.Submodules = append(f.Submodules, s)
		}
		commits = append(commits, folder.Base)
		a.Assignment.Folders = append(a.Assignment.Folders, f)
	}
	a.Allow(tree.Writable())
	if err := a.Update(ctx, commits); err != nil || begun == "" {
		return a, err
	}
	if err := a.buildsOn(ctx, commits[0], begun); err != nil {
		return nil, err
	}
	a.Assignment.Folders[0].Begun = begun
	return a, a.give(ctx, 0, begun, false)
}

// Offer lets the other computer have these files and folders of the customer's,
// each under its own name, but for those that are gone: Client.Receive gets them.
func (a *Attempt) Offer(ctx context.Context, paths []string) error {
	all := &offer{paths: map[string]string{}}
	for _, path := range paths {
		folder, err := os.OpenRoot(filepath.Dir(path))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		files, err := filesOf(folder, filepath.Base(path), "", func(file File, name string) error {
			all.paths[file.Hash] = filepath.Join(filepath.Dir(path), filepath.FromSlash(name))
			return ctx.Err()
		})
		if err = errors.Join(err, folder.Close()); err != nil {
			return err
		}
		all.files = append(all.files, files...)
	}
	a.offered.Store(all)
	return nil
}

// Allow says which submodules the part may change from now on. Nothing may be on
// its way from the other computer, which has to hear of it too.
func (a *Attempt) Allow(writable []string) {
	a.writable = writable
	a.Assignment.Allow(writable)
	for _, sub := range a.Assignment.Folders[0].Submodules {
		if sub.Repo != "" {
			a.repos[sub.Repo].writable = sub.Writable
		}
	}
}

// buildsOn refuses work whose history has more than the base, in a submodule
// too: it would go out with it.
func (a *Attempt) buildsOn(ctx context.Context, base, work string) error {
	own := a.repos["0"]
	old, links, err := a.main.Workspaces.LinkPair(ctx, own.source, base, work)
	err = errors.Join(err, own.buildsOn(ctx, base, work))
	for _, sub := range a.Assignment.Folders[0].Submodules {
		if err == nil && sub.Repo != "" {
			err = a.repos[sub.Repo].buildsOn(ctx, old[sub.Path], links[sub.Path])
		}
	}
	return err
}

// Update lets the attempt build on these commits, one for each folder, for what
// the others finished meanwhile. With the new Assignment, Client.Fetch gets
// them, and workspace.Update brings them into the worker's folder there.
func (a *Attempt) Update(ctx context.Context, commits []string) error {
	for i, commit := range commits {
		if err := a.give(ctx, i, commit, true); err != nil {
			return err
		}
		a.Assignment.Folders[i].Commit = commit
	}
	return nil
}

// give lets the other computer have a commit of folder i, with those it
// records for the submodules.
func (a *Attempt) give(ctx context.Context, i int, commit string, base bool) error {
	folder := a.Assignment.Folders[i]
	links, err := a.main.Workspaces.Links(ctx, a.repos[folder.Repo].source, commit)
	for _, sub := range folder.Submodules {
		if err == nil && sub.Repo != "" {
			err = a.repos[sub.Repo].give(ctx, links[sub.Path], base)
		}
	}
	if err != nil {
		return err
	}
	return a.repos[folder.Repo].give(ctx, commit, base)
}

func (a *Attempt) add(ctx context.Context, name string, source workspace.Project, like string, writable bool) error {
	r := &repository{source: source, out: filepath.Join(a.dir, name, "out"), in: filepath.Join(a.dir, name, "in"), writable: writable}
	a.repos[name] = r
	// in names both, as Git LFS doesn't follow what out borrows itself.
	theirs := filepath.ToSlash(filepath.Join(source.CommonDir, "objects")) + "\n"
	for folder, borrowed := range map[string]string{r.out: theirs, r.in: filepath.ToSlash(filepath.Join(r.out, ".git", "objects")) + "\n" + theirs} {
		if err := create(ctx, folder, like); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(folder, ".git", "objects", "info", "alternates"), []byte(borrowed), 0o600); err != nil {
			return err
		}
	}
	return nil
}

const (
	given = "refs/given/"
	// workRef has what the other computer sent last.
	workRef = "refs/slop-machine/work"
)

// give lets the other computer have a commit. It gets nothing from before a
// base it builds on: Git counts that as the first commit there is.
func (r *repository) give(ctx context.Context, commit string, base bool) error {
	for _, folder := range []string{r.out, r.in} { // in refuses work on a commit it has no ref for
		if _, err := gitLine(ctx, folder, "update-ref", given+commit, commit); err != nil {
			return err
		}
	}
	bases := r.bases()
	if !base || slices.Contains(bases, commit) {
		return nil
	}
	return platform.Replace(filepath.Join(r.out, ".git", "shallow"), []byte(strings.Join(append(bases, commit), "\n")+"\n"))
}

func (r *repository) bases() []string {
	list, _ := os.ReadFile(filepath.Join(r.out, ".git", "shallow"))
	return strings.Fields(string(list))
}

// Last is the commit the other computer sent last, "" before that.
func (a *Attempt) Last(ctx context.Context) string {
	commit, _ := gitLine(ctx, a.repos["0"].in, "rev-parse", "--verify", "--quiet", workRef)
	return commit
}

// Take brings the work at commit, the last one sent, into the operator's
// repositories, where a ref keeps it until Close. What it returns is for
// combining as a folder here would be: its Base is what the work builds on, and
// what was packed for the customer is in it, for workspace.HandOver. The
// project's own files aren't. It stays as it is until the next Take.
func (a *Attempt) Take(ctx context.Context, commit string) (workspace.Worktree, error) {
	if err := a.receiving.take(ctx); err != nil { // so that what is looked at doesn't change
		return workspace.Worktree{}, err
	}
	defer a.receiving.end()
	m, first := a.main.Workspaces, a.repos["0"]
	own := first.source
	tree := workspace.Worktree{Path: filepath.Join(a.dir, "taken"), Project: own}
	if last := a.Last(ctx); commit == "" || last != commit {
		return tree, fmt.Errorf("the work at %q isn't what the other computer sent last, %q", commit, last)
	}
	var err error
	if tree.Base, err = first.base(ctx, commit); err != nil {
		return tree, err
	}
	// Later uploads don't reach them there. Without new ones the last stay.
	if sent := filepath.Join(a.dir, "files"); exists(sent) {
		if err := errors.Join(checkscratch.RemoveAll(tree.Path), os.Rename(sent, tree.Path)); err != nil {
			return tree, err
		}
	}
	if err := os.MkdirAll(tree.Path, 0o700); err != nil {
		return tree, err
	}
	if commit == tree.Base { // nothing is left of what it changed before
		return tree, m.Release(ctx, own, a.ref())
	}
	if err := a.takeLarge(ctx, first, tree.Base, commit); err != nil {
		return tree, err
	}
	from := own
	from.Folder, from.CommonDir, from.Submodules = first.in, first.in, slices.Clone(own.Submodules)
	old, links, err := m.LinkPair(ctx, from, tree.Base, commit)
	if err != nil {
		return tree, err
	}
	for i, sub := range a.Assignment.Folders[0].Submodules {
		if !sub.Writable || old[sub.Path] == links[sub.Path] {
			continue // Adopt refuses a change of one that isn't writable
		}
		r := a.repos[sub.Repo]
		if err := r.buildsOn(ctx, old[sub.Path], links[sub.Path]); err != nil {
			return tree, fmt.Errorf("submodule %q: %w", sub.Path, err)
		}
		if err := a.takeLarge(ctx, r, old[sub.Path], links[sub.Path]); err != nil {
			return tree, err
		}
		from.Submodules[i].Repository.Folder = r.in
	}
	return tree, m.Adopt(ctx, own, from, tree.Base, commit, a.ref(), a.writable)
}

// base is the commit given to the other computer that its work at commit
// builds on, with none, one or several commits, each on the one before.
func (r *repository) base(ctx context.Context, commit string) (string, error) {
	bases := r.bases()
	list, err := gitLine(ctx, r.in, slices.Concat([]string{"rev-list", "--parents", "--max-count=1000", commit, "--not"}, bases)...)
	for line := range strings.Lines(list) {
		if commits := strings.Fields(line); len(commits) == 2 && commits[0] == commit {
			commit = commits[1]
		}
	}
	if err == nil && !slices.Contains(bases, commit) {
		err = errors.New("the work doesn't build on a commit the other computer was given")
	}
	return commit, err
}

func (r *repository) buildsOn(ctx context.Context, base, work string) error {
	on, err := r.base(ctx, work)
	if err == nil && on != base {
		err = fmt.Errorf("the work builds on %s, not on the project's commit %s", on, base)
	}
	return err
}

// takeLarge puts the large files that changed into the operator's store.
func (a *Attempt) takeLarge(ctx context.Context, r *repository, from, commit string) error {
	files, err := a.main.Workspaces.LFSFiles(ctx, r.in, from, commit)
	for _, hash := range files {
		path, storeErr := r.large(ctx, a.main.Workspaces, hash)
		if storeErr != nil || exists(path) {
			err = errors.Join(err, storeErr)
			continue
		}
		sent, openErr := os.Open(a.sent(hash))
		if openErr != nil {
			return fmt.Errorf("the large file %s of the work hasn't arrived", hash)
		}
		_, saveErr := save(path, hash, a.Assignment.Attempt, sent)
		err = errors.Join(err, saveErr, sent.Close())
	}
	return err
}

// large is where a large file is in the operator's store, or would be.
func (r *repository) large(ctx context.Context, m *workspace.Manager, hash string) (path string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store == "" {
		if r.store, err = m.LFSStore(ctx, r.source.Folder); err != nil {
			return "", err
		}
	}
	return largeFile(r.store, hash), nil
}

// ref keeps what Take brought in the operator's repositories, among the
// unfinished work of copies here.
func (a *Attempt) ref() string {
	return workspace.ArchiveRef(a.Assignment.Project, a.Assignment.Attempt)
}

// Close ends all requests and removes the attempt's folders. What Take brought
// stays in the operator's repositories unless it is combined.
func (a *Attempt) Close(ctx context.Context, combined bool) error {
	a.end()
	if err := a.receiving.take(ctx); err != nil {
		return err
	}
	defer a.receiving.end()
	var err error
	if combined {
		err = a.main.Workspaces.Release(ctx, a.repos["0"].source, a.ref())
	}
	return errors.Join(err, checkscratch.RemoveAll(a.dir))
}

// Clean removes the folders of all attempts but these.
func (m *Main) Clean(attempts []string) error {
	entries, err := os.ReadDir(m.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, entry := range entries {
		if !slices.Contains(attempts, entry.Name()) {
			err = errors.Join(err, checkscratch.RemoveAll(filepath.Join(m.Root, entry.Name())))
		}
	}
	return err
}
