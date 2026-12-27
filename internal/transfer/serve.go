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
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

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
	// The list of all files for the customer, once they are here.
	mux.HandleFunc("PUT /finished", func(w http.ResponseWriter, r *http.Request) {
		a.receive(w, r, func(int64) error {
			var files []File
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&files); err != nil {
				return err
			}
			return a.layOut(files)
		})
	})
	return mux
}

// git runs the main computer's side of one Git request, as git http-backend
// would.
func (a *Attempt) git(w http.ResponseWriter, r *http.Request, service string, advertise bool) {
	repo := a.repos[r.PathValue("repo")]
	var folder string
	var args []string
	switch {
	case repo != nil && service == "git-upload-pack":
		folder, args = repo.out, []string{"upload-pack", "--strict"}
	case repo != nil && service == "git-receive-pack" && repo.writable:
		left, err := a.left(r.Context())
		if err != nil {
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
	if service == "git-upload-pack" {
		asked, err := io.ReadAll(http.MaxBytesReader(w, io.NopCloser(body), 16<<20))
		if err != nil || deepen.Match(asked) {
			http.Error(w, "the project's history isn't part of the work", http.StatusForbidden)
			return
		}
		body = bytes.NewReader(asked)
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

// deepen is a request for more history. Asked for it by date, Git goes past
// where the history given ends.
var deepen = regexp.MustCompile(`[0-9a-fA-F]{4}deepen`)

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

// layOut makes the folder Take returns, with the files for the customer. Links
// come last, when every folder is there: then no file goes through one, and a
// name can't go on behind one.
func (a *Attempt) layOut(files []File) error {
	next, whole := filepath.Join(a.dir, "next"), filepath.Join(a.dir, "files")
	finished := filepath.Join(next, workspace.FinishedFolder)
	if err := errors.Join(checkscratch.RemoveAll(next), os.MkdirAll(finished, 0o700)); err != nil {
		return err
	}
	links := map[string]string{}
	for _, file := range files {
		at, err := under(finished, file.Name)
		if slices.ContainsFunc(strings.Split(file.Name, "/"), func(name string) bool { return strings.EqualFold(strings.TrimRight(name, " ."), ".git") }) {
			err = errors.New("a Git repository can name programs to run")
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
			if err = os.Link(a.sent(file.Hash), at); err == nil && file.Program {
				err = os.Chmod(at, 0o700)
			}
		}
		if err != nil {
			return fmt.Errorf("the finished file %q: %w", file.Name, err)
		}
	}
	for at, to := range links {
		if err := os.Symlink(to, at); err != nil {
			return err
		}
	}
	if err := checkscratch.RemoveAll(whole); err != nil {
		return err
	}
	return os.Rename(next, whole)
}
