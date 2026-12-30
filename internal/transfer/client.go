package transfer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Client is the helping computer's side.
type Client struct {
	Root       string // a folder of its own, with one for each project's repositories
	Workspaces *workspace.Manager
	turns      sync.Map // for each project, whose repositories take one change at a time
}

// Peer is how a client reaches an Attempt on the main computer: its address,
// and a connection that ends at that computer and no other.
type Peer struct {
	URL       string
	Transport http.RoundTripper
}

// Prepare sets up a worker's folder for an attempt, with the project's other
// folders beside it as on the main computer. Work that was begun before is in
// it, and its Base is still what that builds on. A folder that comes with an
// error is for the caller to drop. An attempt has one folder: when it is lost,
// a new attempt goes on from what was sent.
func (c *Client) Prepare(ctx context.Context, main Peer, a Assignment) (workspace.Worktree, error) {
	folders, err := c.Fetch(ctx, main, a)
	if err != nil {
		return workspace.Worktree{}, err
	}
	tree, err := c.Workspaces.PrepareWork(ctx, folders)
	if err != nil {
		return tree, err
	}
	var writable []string
	for _, sub := range a.Folders[0].Submodules {
		if sub.Writable {
			writable = append(writable, sub.Path)
		}
	}
	tree = tree.Allow(writable)
	if a.Folders[0].Begun == "" {
		return tree, nil
	}
	return tree, c.Workspaces.Continue(ctx, tree, a.Folders[0].Begun)
}

// Fetch brings the assignment's commits into this computer's own repositories
// of the project. With the assignment after an Attempt.Update it moves the
// project's tip there, for workspace.Update.
func (c *Client) Fetch(ctx context.Context, main Peer, a Assignment) ([]workspace.Checkout, error) {
	root, unlock, err := c.lock(ctx, a.Project)
	if err != nil {
		return nil, err
	}
	defer unlock()
	relay, err := startRelay(main)
	if err != nil {
		return nil, err
	}
	defer relay.stop()
	var folders []workspace.Checkout
	for _, folder := range a.Folders {
		at, err := under(root, folder.Path) // laid out as there, so that a worker's folders are too
		if err != nil {
			return nil, err
		}
		p, err := c.repository(ctx, at, a.Attempt, folder.Commit)
		if err == nil {
			err = c.fetch(ctx, relay, folder.Repo, p, folder.Commit, folder.Begun)
		}
		if err != nil {
			return nil, err
		}
		checkout := workspace.Checkout{Commit: folder.Commit}
		for _, sub := range folder.Submodules {
			child := workspace.Submodule{Path: sub.Path, Name: sub.Name}
			if sub.Repo != "" {
				at, err := under(at, sub.Path)
				if err != nil {
					return nil, err
				}
				if child.Repository, err = c.repository(ctx, at, a.Attempt, folder.Commit); err != nil {
					return nil, err
				}
			}
			p.Submodules = append(p.Submodules, child)
		}
		links, err := c.Workspaces.Links(ctx, p, folder.Commit)
		begun := map[string]string{}
		if err == nil && folder.Begun != "" {
			begun, err = c.Workspaces.Links(ctx, p, folder.Begun)
		}
		if err != nil {
			return nil, err
		}
		for i, sub := range folder.Submodules {
			if sub.Repo != "" {
				if err := c.fetch(ctx, relay, sub.Repo, p.Submodules[i].Repository, links[sub.Path], begun[sub.Path]); err != nil {
					return nil, fmt.Errorf("submodule %q: %w", sub.Path, err)
				}
				checkout.Submodules = append(checkout.Submodules, sub.Path)
			}
		}
		checkout.Project = p
		folders = append(folders, checkout)
	}
	return folders, nil
}

// repository finds or makes this computer's repository of a folder. Its tip is
// the attempt's own, as others can work on the project here at the same time.
func (c *Client) repository(ctx context.Context, at, attempt, commit string) (workspace.Project, error) {
	if err := create(ctx, at, commit); err != nil {
		return workspace.Project{}, err
	}
	// Files are here as Git has them, and a program that ends lines the way
	// Windows does changes nothing in what goes back.
	if _, err := gitLine(ctx, at, "config", "core.autocrlf", "input"); err != nil {
		return workspace.Project{}, err
	}
	// Also where nobody has set up Git LFS, large files are to stay large files,
	// the project's first one too. Without the program only a project that has
	// some can't be worked on, and LFSFiles says so.
	_, _ = gitLine(ctx, at, "lfs", "install", "--local", "--skip-repo")
	p, err := c.Workspaces.InspectExisting(ctx, at)
	p.AttachmentID, p.InitialTip, p.IntegrationRef = attempt, commit, attempts+attempt
	return p, err
}

const (
	attempts = "refs/slop-machine/attempts/"
	// lastRef has the commit fetched last, so that the next fetch gets only what
	// is new since. HEAD is on it, as Git LFS doesn't clear up without one.
	lastRef = "refs/heads/main"
)

// lock waits for the project's repositories, which are in the folder root.
func (c *Client) lock(ctx context.Context, project string) (root string, unlock func(), err error) {
	if root, err = under(c.Root, project); err != nil {
		return "", nil, err
	}
	mine, _ := c.turns.LoadOrStore(root, make(turn, 1))
	return root, mine.(turn).end, mine.(turn).take(ctx)
}

// fetch brings the commit an attempt builds on, and the one an earlier attempt
// got to unless that is "", into a repository, with their large files.
func (c *Client) fetch(ctx context.Context, relay relay, repo string, p workspace.Project, commit, begun string) error {
	// Their history isn't there to fetch, which Git takes only when it's told.
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--update-head-ok", "--update-shallow", relay.address + "/git/" + repo, "+" + given + commit + ":" + p.IntegrationRef, "+" + given + commit + ":" + lastRef}
	commits := []string{commit}
	if begun != "" {
		args, commits = append(args, "+"+given+begun+":"+p.IntegrationRef+"-begun"), append(commits, begun)
	}
	if _, err := gitWith(ctx, relay.env, p.Folder, args...); err != nil {
		return fmt.Errorf("get the project from the main computer: %w", err)
	}
	for _, commit := range commits {
		files, err := c.Workspaces.LFSFiles(ctx, p.Folder, "", commit)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			continue
		}
		store, err := c.Workspaces.LFSStore(ctx, p.Folder)
		if err != nil {
			return err
		}
		for _, hash := range files {
			if path := largeFile(store, hash); !exists(path) {
				answer, err := relay.main.do(ctx, http.MethodGet, "/git/"+repo+"/lfs/"+hash, nil)
				if err == nil {
					_, err = save(path, hash, "", answer.Body)
					err = errors.Join(err, answer.Body.Close())
				}
				if err != nil {
					return fmt.Errorf("large file %s: %w", hash, err)
				}
			}
		}
	}
	return nil
}

// Send sends the work in the folder at commit, its last one, to the main
// computer. The project's own commit goes last, so what is there is whole.
func (c *Client) Send(ctx context.Context, main Peer, a Assignment, tree workspace.Worktree, commit string) error {
	old, links, err := c.Workspaces.LinkPair(ctx, tree.Project, tree.Base, commit)
	if err != nil {
		return err
	}
	relay, err := startRelay(main)
	if err != nil {
		return err
	}
	defer relay.stop()
	send := func(repo, folder, base, commit string) error {
		files, err := c.Workspaces.LFSFiles(ctx, folder, base, commit)
		if err != nil {
			return err
		}
		store := ""
		for _, hash := range files {
			if store == "" {
				if store, err = c.Workspaces.LFSStore(ctx, folder); err != nil {
					return err
				}
			}
			if err := main.send(ctx, "/git/"+repo+"/lfs/", hash, func() (io.ReadCloser, error) { return os.Open(largeFile(store, hash)) }); err != nil {
				return fmt.Errorf("large file %s: %w", hash, err)
			}
		}
		_, err = gitWith(ctx, relay.env, folder, "push", "--quiet", "--force", relay.address+"/git/"+repo, commit+":"+workRef)
		return err
	}
	for i, sub := range a.Folders[0].Submodules {
		if sub.Writable && old[sub.Path] != links[sub.Path] {
			if err := send(sub.Repo, tree.Project.Submodules[i].Repository.Folder, old[sub.Path], links[sub.Path]); err != nil {
				return fmt.Errorf("submodule %q: %w", sub.Path, err)
			}
		}
	}
	return send(a.Folders[0].Repo, tree.Project.Folder, tree.Base, commit)
}

// SendFinished sends what the worker packed for the customer, also when that is
// nothing: it replaces what was sent before. Files that are there aren't sent
// again.
func (c *Client) SendFinished(ctx context.Context, main Peer, tree workspace.Worktree) error {
	root, err := os.OpenRoot(tree.Path)
	if err != nil {
		return err
	}
	defer root.Close()
	files, err := filesOf(root, workspace.FinishedFolder, workspace.FinishedFolder+"/", func(file File, path string) error {
		return main.send(ctx, "/sent/", file.Hash, func() (io.ReadCloser, error) { return root.Open(path) })
	})
	if err != nil {
		return fmt.Errorf("send the finished files: %w", err)
	}
	list, err := json.Marshal(files)
	if err != nil {
		return err
	}
	return main.put(ctx, "/finished", bytes.NewReader(list))
}

// Receive makes the folder's workspace.ReceivedFolder the same as what the main
// computer offers. A file that is there already, or in one of the folders beside
// it, isn't sent again, so after a break it goes on.
func (c *Client) Receive(ctx context.Context, main Peer, project string, tree workspace.Worktree, beside []workspace.Worktree) error {
	mine, _ := c.turns.LoadOrStore("received/"+project, make(turn, 1)) // so that the next part finds what this one got
	if err := mine.(turn).take(ctx); err != nil {
		return err
	}
	defer mine.(turn).end()
	answer, err := main.do(ctx, http.MethodGet, "/received", nil)
	if err != nil {
		return err
	}
	var files []File
	err = json.NewDecoder(answer.Body).Decode(&files)
	if err = errors.Join(err, answer.Body.Close()); err == nil {
		err = c.Workspaces.PointGit(tree) // which has Git leave them out
	}
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(tree.Path)
	if err != nil {
		return err
	}
	defer root.Close()
	missing := map[string]string{} // the hashes, by path
	for _, file := range files {
		missing[workspace.ReceivedFolder+"/"+file.Name] = file.Hash
	}
	var folders []string
	err = fs.WalkDir(root.FS(), workspace.ReceivedFolder, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case entry == nil && errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case entry.IsDir():
			folders = append(folders, path)
			return nil
		case entry.Type().IsRegular() && missing[path] != "":
			if hash, err := hashOf(root, path); err == nil && hash == missing[path] {
				delete(missing, path)
				return nil
			}
		}
		return checkscratch.RemoveIn(root, path)
	})
	if err != nil {
		return err
	}
	for _, folder := range slices.Backward(folders) {
		_ = root.Remove(folder) // unless it still has files
	}
	for _, links := range []bool{false, true} { // which come last: then no file goes through one
		for _, file := range files {
			path := workspace.ReceivedFolder + "/" + file.Name
			if _, is := missing[path]; !is || links != (file.Link != "") {
				continue
			}
			if err := main.receive(ctx, root, path, file, beside); err != nil {
				return fmt.Errorf("the finished file %q of a part before: %w", file.Name, err)
			}
		}
	}
	return nil
}

// receive puts one of the files at a path in root that ends with its name.
func (p Peer) receive(ctx context.Context, root *os.Root, path string, file File, beside []workspace.Worktree) error {
	local, err := filepath.Localize(path)
	if err == nil && runtime.GOOS == "windows" && strings.ContainsAny(path, `<>"|?*`) {
		err = errors.New("Windows doesn't take such a name")
	}
	if err == nil && file.Link != "" {
		if err = root.MkdirAll(filepath.Dir(local), 0o700); err == nil {
			err = root.Symlink(filepath.FromSlash(file.Link), local)
		}
	}
	if err != nil { // Windows also lets few people make links
		slog.Warn("a part goes on without a file of a part before that this computer can't have", "file", file.Name, "error", err)
	}
	if err != nil || file.Link != "" {
		return nil
	}
	save := func(from io.ReadCloser) error {
		_, err := saveIn(root, local, file.Hash, "", from)
		if err = errors.Join(err, from.Close()); err == nil && file.Program {
			err = root.Chmod(local, 0o700)
		}
		return err
	}
	for _, other := range beside {
		if there, err := os.OpenInRoot(other.Path, local); err == nil && save(there) == nil {
			return nil
		}
	}
	answer, err := p.do(ctx, http.MethodGet, "/received/"+file.Hash, nil)
	if err != nil {
		return err
	}
	return save(answer.Body)
}

// Forget lets go of an attempt whose folder is dropped, with the large files
// that only it needed.
func (c *Client) Forget(ctx context.Context, a Assignment) error {
	root, unlock, err := c.lock(ctx, a.Project)
	if err != nil {
		return err
	}
	defer unlock()
	for _, folder := range a.Folders {
		paths := []string{folder.Path}
		for _, sub := range folder.Submodules {
			if sub.Repo != "" {
				paths = append(paths, folder.Path+"/"+sub.Path)
			}
		}
		for _, path := range paths {
			at, err := under(root, path)
			if err != nil {
				return err
			}
			for _, ref := range []string{attempts + a.Attempt, attempts + a.Attempt + "-begun"} {
				if _, err := gitLine(ctx, at, "update-ref", "-d", ref); err != nil {
					return err
				}
			}
			if exists(filepath.Join(at, ".git", "lfs", "objects")) {
				if _, err := gitLine(ctx, at, "lfs", "prune"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Remove deletes this computer's repositories of a project. The workers'
// folders are dropped by then.
func (c *Client) Remove(ctx context.Context, project string) error {
	root, unlock, err := c.lock(ctx, project)
	if err != nil {
		return err
	}
	defer unlock()
	return checkscratch.RemoveAll(root)
}

// send sends a file by its hash unless the main computer has it in that place.
func (p Peer) send(ctx context.Context, place, hash string, open func() (io.ReadCloser, error)) error {
	if answer, err := p.do(ctx, http.MethodHead, place+hash, nil); err == nil {
		return answer.Body.Close()
	}
	body, err := open()
	if err != nil {
		return err
	}
	defer body.Close()
	return p.put(ctx, "/sent/"+hash, body)
}

func (p Peer) put(ctx context.Context, path string, body io.Reader) error {
	answer, err := p.do(ctx, http.MethodPut, path, body)
	if err != nil {
		return err
	}
	return answer.Body.Close()
}

func (p Peer) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, p.URL+path, body)
	if err != nil {
		return nil, err
	}
	alone := &http.Client{Transport: p.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	answer, err := alone.Do(request)
	if err == nil && answer.StatusCode != http.StatusOK {
		why, _ := io.ReadAll(io.LimitReader(answer.Body, 1<<10))
		answer.Body.Close()
		err = fmt.Errorf("the main computer says %s: %s", answer.Status, strings.TrimSpace(string(why)))
	}
	return answer, err
}

// relay lets Git reach the attempt through the connection between the two
// computers, whose keys it can't use itself. Every program here can reach the
// relay, so Git gets a secret for it, in its environment as other people here
// can list a program's arguments.
type relay struct {
	main    Peer
	address string
	env     []string // for Git
	stop    func()
}

func startRelay(main Peer) (relay, error) {
	target, err := url.Parse(main.URL)
	if err != nil {
		return relay{}, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return relay{}, err
	}
	const header = "Slop-Machine-Relay"
	secret := rand.Text()
	proxy := &httputil.ReverseProxy{
		Transport: main.Transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Header.Del(header)
		},
		// Git could follow any other answer to another server, or sign in for it.
		ModifyResponse: func(answer *http.Response) error {
			if answer.StatusCode != http.StatusOK {
				return errors.New("the main computer says " + answer.Status)
			}
			return nil
		},
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(header) != secret {
			http.Error(w, "this is for the app's own Git", http.StatusForbidden)
			return
		}
		// Without this, the server closes a request when its answer begins. The
		// Transport can still look for the request's end then, and gives up the
		// connection, with the rest of the answer.
		_ = http.NewResponseController(w).EnableFullDuplex()
		proxy.ServeHTTP(w, r)
	})}
	go func() { _ = server.Serve(listener) }()
	return relay{main: main, address: "http://" + listener.Addr().String(), stop: func() { _ = server.Close() },
		env: []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=" + header + ": " + secret}}, nil
}
