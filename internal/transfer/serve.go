package transfer

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// whileOpen ends a request when Close is called, also one whose sender has gone
// quiet.
func (a *Attempt) whileOpen(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(a.open, func() {
			cancel()
			_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		})()
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

// paths are what the other computer can ask for.
func (a *Attempt) paths() *http.ServeMux {
	mux := http.NewServeMux()
	// Git's own protocol, where service is git-upload-pack or git-receive-pack.
	mux.HandleFunc("GET /git/{repo}/info/refs", func(w http.ResponseWriter, r *http.Request) { a.git(w, r, r.URL.Query().Get("service"), true) })
	mux.HandleFunc("POST /git/{repo}/{service}", func(w http.ResponseWriter, r *http.Request) { a.git(w, r, r.PathValue("service"), false) })
	// Files by their hash. HEAD asks whether one is here. Only who has a commit
	// with a large file knows its hash.
	mux.HandleFunc("GET /git/{repo}/lfs/{hash}", func(w http.ResponseWriter, r *http.Request) {
		repo, hash := a.repos[r.PathValue("repo")], r.PathValue("hash")
		if repo != nil && workspace.LFSHash.MatchString(hash) {
			if path, err := repo.large(r.Context(), a.main.Workspaces, hash); err == nil && exists(path) {
				sendFile(w, r, path)
				return
			}
		}
		sendFile(w, r, a.sent(hash))
	})
	mux.HandleFunc("GET /sent/{hash}", func(w http.ResponseWriter, r *http.Request) { sendFile(w, r, a.sent(r.PathValue("hash"))) })
	mux.HandleFunc("PUT /sent/{hash}", func(w http.ResponseWriter, r *http.Request) {
		a.receive(w, r, func(left int64) error {
			hash := r.PathValue("hash")
			if !workspace.LFSHash.MatchString(hash) {
				return errors.New("that is no hash")
			}
			size, err := save(a.sent(hash), hash, "", http.MaxBytesReader(w, r.Body, left))
			if err == nil {
				a.arrived += size
			}
			return err
		})
	})
	// What the parts before finished: the list, and its files by their hash.
	mux.HandleFunc("GET /received", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(a.offered.Load().files) })
	mux.HandleFunc("GET /received/{hash}", func(w http.ResponseWriter, r *http.Request) {
		sendFile(w, r, a.offered.Load().paths[r.PathValue("hash")])
	})
	// The list of all files for the customer, once they are here.
	mux.HandleFunc("PUT /finished", func(w http.ResponseWriter, r *http.Request) {
		a.receive(w, r, func(int64) error {
			var files []File
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&files); err != nil {
				return err
			}
			return a.layOut(r.Context(), files)
		})
	})
	return mux
}

// git runs the main computer's side of one Git request, as git http-backend
// would.
func (a *Attempt) git(w http.ResponseWriter, r *http.Request, service string, advertise bool) {
	repo := a.repos[r.PathValue("repo")]
	push := service == "git-receive-pack"
	var folder string
	var args []string
	var left int64
	switch {
	case repo != nil && service == "git-upload-pack":
		folder, args = repo.out, []string{"upload-pack", "--strict"}
	case repo != nil && push && repo.writable:
		var err error
		if left, err = a.left(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer a.receiving.end()
		folder, args = repo.in, []string{"-c", "receive.fsckObjects=true", "-c", fmt.Sprint("receive.maxInputSize=", left), "-c", "receive.unpackLimit=1",
			// One ref can be written, and Git tells of no other commits than those given.
			"-c", "receive.hideRefs=refs/", "-c", "receive.hideRefs=!" + workRef, "-c", "core.alternateRefsPrefixes=" + given, "receive-pack"}
	default:
		http.Error(w, "that isn't part of the work", http.StatusForbidden)
		return
	}
	args, kind, body := append(args, "--stateless-rpc"), "result", io.Reader(r.Body)
	if advertise {
		args, kind = append(args, "--http-backend-info-refs"), "advertisement"
	}
	if r.Header.Get("Content-Encoding") == "gzip" {
		var err error
		if body, err = gzip.NewReader(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if !advertise {
		asked, err := repo.asked(r.Context(), push, body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		rest := body
		body = bytes.NewReader(asked)
		if push { // Git's own limit is for the packed files only
			body = io.MultiReader(body, http.MaxBytesReader(w, io.NopCloser(rest), left))
		}
	}
	w.Header().Set("Content-Type", "application/x-"+service+"-"+kind)
	if advertise {
		line := "# service=" + service + "\n"
		fmt.Fprintf(w, "%04x%s0000", len(line)+4, line)
	}
	cmd := git(r.Context(), folder, append(args, filepath.Join(folder, ".git"))...)
	cmd.Stdin, cmd.Stdout = body, flushing{w}
	if err := cmd.Run(); err != nil {
		slog.Warn("a transfer with another computer ended early", "service", service, "error", err)
		panic(http.ErrAbortHandler) // so that half an answer isn't taken for a whole one
	}
}

// asked reads what a request begins with: the commands of a push, or all of a
// fetch. A push may have only a few, as Git holds them in memory. A fetch may
// want the commits given and nothing about their history: Git itself would give
// out everything of the operator's by its hash.
func (r *repository) asked(ctx context.Context, push bool, body io.Reader) ([]byte, error) {
	list, err := gitLine(ctx, r.out, "for-each-ref", "--format=%(objectname)", given)
	if err != nil {
		return nil, err
	}
	may := strings.Fields(list)
	var all bytes.Buffer
	from := io.TeeReader(http.MaxBytesReader(nil, io.NopCloser(body), 1<<20), &all)
	for {
		head := make([]byte, 4)
		if _, err := io.ReadFull(from, head); err != nil {
			if err == io.EOF {
				err = nil
			}
			return all.Bytes(), err
		}
		size, err := strconv.ParseUint(string(head), 16, 16)
		if err == nil && size == 0 { // the end of a part
			if push {
				return all.Bytes(), nil
			}
			continue
		}
		line := make([]byte, max(size, 4)-4)
		if _, readErr := io.ReadFull(from, line); err != nil || size < 4 || readErr != nil {
			return nil, errors.New("that isn't what Git sends")
		}
		if push {
			continue // only one ref is there for it
		}
		words := append(strings.Fields(string(line)), "", "")
		switch words[0] {
		case "have", "shallow", "done":
			continue
		case "want":
			if slices.Contains(may, words[1]) {
				continue
			}
		}
		return nil, errors.New("only the commits given are part of the work, without their history")
	}
}

// flushing passes on at once what Git writes to keep a quiet connection alive.
type flushing struct{ http.ResponseWriter }

func (w flushing) Write(p []byte) (int, error) {
	defer func() { _ = http.NewResponseController(w.ResponseWriter).Flush() }()
	return w.ResponseWriter.Write(p)
}

func sendFile(w http.ResponseWriter, r *http.Request, path string) {
	file, err := os.Open(path)
	if err != nil {
		http.Error(w, "the main computer doesn't have this file", http.StatusNotFound)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", time.Time{}, file)
}

// sent is where a file is that the other computer sent, "" for what is no hash.
func (a *Attempt) sent(hash string) string {
	if !workspace.LFSHash.MatchString(hash) {
		return ""
	}
	return filepath.Join(a.dir, "sent", hash)
}

// receive has take write what arrives, up to what the attempt may still send.
func (a *Attempt) receive(w http.ResponseWriter, r *http.Request, take func(left int64) error) {
	left, err := a.left(r.Context())
	if err == nil {
		defer a.receiving.end()
		err = take(left)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// left waits for the turn to receive something, and says how much the attempt
// may still send. Without an error the turn is the caller's to end.
func (a *Attempt) left(ctx context.Context) (left int64, err error) {
	if err := a.receiving.take(ctx); err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			a.receiving.end()
		}
	}()
	if a.arrived < 0 {
		arrived, err := size(filepath.Join(a.dir, "sent"))
		if err != nil {
			return 0, err
		}
		a.arrived = arrived
	}
	left = a.main.Limit - a.arrived
	for _, repo := range a.repos {
		pushed, err := size(repo.in) // a few files, as each push is one
		if err != nil {
			return 0, err
		}
		left -= pushed
	}
	if left <= 0 {
		return 0, errors.New("the other computer has sent more than one part may")
	}
	return left, nil
}

// size is what the files in a folder take, without those a restart left half
// written: they are written over.
func size(folder string) (sum int64, err error) {
	err = filepath.WalkDir(folder, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.Contains(entry.Name(), half) {
			return err
		}
		info, err := entry.Info()
		if err == nil {
			sum += info.Size()
		}
		return err
	})
	return sum, err
}

// layOut makes the folder that Take takes, with the files for the customer.
// Links come last, when every folder is there: then no file goes through one,
// and a name can't go on behind one.
func (a *Attempt) layOut(ctx context.Context, files []File) error {
	all := map[string]bool{} // with the folders
	for _, file := range files {
		if strings.Count(file.Name, "/") > 60 {
			return fmt.Errorf("the finished file %q is in too many folders", file.Name)
		}
		for name := file.Name; name != "." && name != "/" && !all[name]; name = path.Dir(name) {
			all[name] = true
		}
		if len(all) > 200_000 {
			return errors.New("there are too many finished files. Pack them into an archive")
		}
	}
	next, whole := filepath.Join(a.dir, "next"), filepath.Join(a.dir, "files")
	finished := filepath.Join(next, workspace.FinishedFolder)
	if err := errors.Join(checkscratch.RemoveAll(next), os.MkdirAll(finished, 0o700)); err != nil {
		return err
	}
	links := map[string]string{}
	var given int64 // a file counts for each of its names, as each becomes one in the project folder
	for _, file := range files {
		at, err := under(finished, file.Name)
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = os.MkdirAll(filepath.Dir(at), 0o700)
		}
		switch {
		case err != nil:
		case file.Link != "":
			if inside := path.Join(path.Dir(file.Name), file.Link); path.Clean(file.Link) != file.Link || path.IsAbs(file.Link) || strings.Contains(file.Link, `\`) || !filepath.IsLocal(filepath.FromSlash(inside)) {
				err = errors.New("the link leads out of the folder")
			}
			links[at] = filepath.FromSlash(file.Link)
		default:
			if info, statErr := os.Stat(a.sent(file.Hash)); statErr == nil {
				given += info.Size()
			}
			if given > a.main.Limit {
				return errors.New("the finished files are larger than one part may make")
			}
			if err = os.Link(a.sent(file.Hash), at); err == nil && file.Program {
				err = os.Chmod(at, 0o700)
			}
		}
		if err != nil {
			return fmt.Errorf("the finished file %q: %w", file.Name, err)
		}
	}
	for at, to := range links {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Symlink(to, at); err != nil {
			return err
		}
	}
	if _, err := a.main.Workspaces.Finished(workspace.Worktree{Path: next}); err != nil {
		return err
	}
	if err := checkscratch.RemoveAll(whole); err != nil {
		return err
	}
	return os.Rename(next, whole)
}
