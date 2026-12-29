package remote

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TKrisee/slop-machine/internal/skills"
)

// mirror gives agents on another computer the files that texts for them name by
// their paths on this one: the project's context packet, what came with chat
// messages, and what the operator wrote about there. No other file goes over for
// being named, as a text can have that computer's own words in it. Skills do for the session they were picked for.
// A file goes over again when it has changed. In the texts its path there takes
// the place of the one here.
type mirror struct {
	here  string // the project's folder for its agents
	there string // the one on the other computer, with / on every system, as JSON and the shell take it
	// written lists the files that the operator wrote about (store.WrittenPaths).
	written func(context.Context) ([]string, error)

	mu    sync.Mutex
	big   []string                // what written said last
	files map[string]mirroredFile // by name there, with /
	paths *strings.Replacer       // from the paths here to those there
}

type mirroredFile struct{ path, stamp string }

// named are what can be named of the project's folder: the context packet, and
// the folder with the chat's files (store.AttachmentPath).
var named = []string{"context.json", "files"}

// largestText is how much of a file is searched for the paths of others.
const largestText = 16 << 20

// tell makes a text one for the other computer.
func (m *mirror) tell(ctx context.Context, text string) (told, error) {
	said, _, err := m.give(ctx, text, nil)
	return said, err
}

// give does so with skills, and returns them with their paths there.
func (m *mirror) give(ctx context.Context, text string, picks []skills.Skill) (said told, given []skill, err error) {
	written, err := m.written(ctx)
	if err != nil {
		return said, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.big = written
	next := map[string]mirroredFile{}
	for name, file := range m.files { // an agent may open one again that an earlier text named
		if err := m.add(next, name, file.path); err != nil {
			return said, nil, err
		}
	}
	for _, pick := range picks {
		folder := filepath.Dir(pick.Path)
		at := func(file string) string { return "picked-skills/" + nameThere(filepath.Dir(folder), file) }
		if err := filepath.WalkDir(folder, func(file string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			return m.add(next, at(file), file)
		}); err != nil {
			return said, nil, err
		}
		given = append(given, skill{pick.Name, path.Join(m.there, at(pick.Path))})
	}
	if err := m.find(next, text); err != nil {
		return said, nil, err
	}
	m.files, m.paths = next, m.replacer(next)
	said.Text = m.paths.Replace(text)
	for name, file := range next {
		said.Files = append(said.Files, note{name, file.stamp})
	}
	return said, given, nil
}

// find adds the files that a text names.
func (m *mirror) find(files map[string]mirroredFile, text string) error {
	for _, here := range slices.Compact([]string{m.here, inJSON(m.here)}) {
		_, rest, found := strings.Cut(text, here)
		for ; found; _, rest, found = strings.Cut(rest, here) {
			if err := m.follow(files, "", rest); err != nil {
				return err
			}
		}
	}
	for _, file := range m.big {
		if !strings.Contains(text, file) && !strings.Contains(text, inJSON(file)) {
			continue
		}
		if opened, err := os.Open(file); err == nil { // else no agent here could use it either
			_ = opened.Close()
			if err := m.add(files, fmt.Sprintf("written/%x/%s", sha256.Sum256([]byte(file)), nameThere(filepath.Dir(file), file)), file); err != nil {
				return err
			}
		}
	}
	return nil
}

// follow adds the file whose path a text goes on with after at. Names can have
// spaces, so what is there decides where a name ends.
func (m *mirror) follow(files map[string]mirroredFile, at, rest string) error {
	rest = strings.TrimLeft(rest, `/\`)
	entries, err := os.ReadDir(filepath.Join(m.here, at))
	if err != nil {
		return nil // nothing of ours after all
	}
	var next fs.DirEntry
	for _, entry := range entries {
		if name := entry.Name(); (strings.HasPrefix(rest, name) || strings.HasPrefix(rest, inJSON(name))) && (next == nil || len(name) > len(next.Name())) {
			next = entry
		}
	}
	if next == nil || at == "" && !slices.Contains(named, next.Name()) {
		return nil
	}
	at = filepath.Join(at, next.Name())
	if next.IsDir() {
		after, plain := strings.CutPrefix(rest, next.Name())
		if !plain {
			after = strings.TrimPrefix(rest, inJSON(next.Name()))
		}
		return m.follow(files, at, after)
	}
	file := filepath.Join(m.here, at)
	return m.add(files, nameThere(m.here, file), file)
}

// nameThere is what a file in a folder is called there: Windows doesn't allow
// every name that a Mac does.
func nameThere(folder, file string) string {
	name, _ := filepath.Rel(folder, file)
	parts := strings.Split(filepath.ToSlash(name), "/")
	for i, part := range parts {
		part = strings.TrimRight(strings.Map(func(r rune) rune {
			if r < ' ' || strings.ContainsRune(`<>:"|?*\`, r) {
				return '_'
			}
			return r
		}, part), " .")
		parts[i] = cmp.Or(part, "_")
	}
	return strings.Join(parts, "/")
}

// add adds a file as it is now, and those it names. One that has gone meanwhile
// is left out.
func (m *mirror) add(files map[string]mirroredFile, name, file string) error {
	if _, known := files[name]; known {
		return nil
	}
	info, err := os.Lstat(file)
	if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
		return nil
	}
	if err != nil {
		return err
	}
	files[name] = mirroredFile{file, fmt.Sprint(info.Size(), " ", info.ModTime().UnixNano())}
	if !names(file, info) {
		return nil
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return m.find(files, string(text))
}

// names reports whether a file is one of the app's that name others.
func names(file string, info fs.FileInfo) bool {
	return filepath.Ext(file) == ".json" && info.Size() <= largestText
}

// replacer puts the paths there in place of those here, whole ones first.
func (m *mirror) replacer(files map[string]mirroredFile) *strings.Replacer {
	var pairs []string
	pair := func(here, name string) {
		there := path.Join(m.there, name)
		pairs = append(pairs, here, there, inJSON(here), there)
	}
	list := make([]string, 0, len(files))
	for name := range files {
		list = append(list, name)
	}
	slices.SortFunc(list, func(a, b string) int { return cmp.Compare(len(files[b].path), len(files[a].path)) })
	for _, name := range list {
		pair(files[name].path, name)
	}
	pair(m.here, "")
	return strings.NewReplacer(pairs...)
}

// serve gives the other computer one of the files, and nothing else.
func (m *mirror) serve(w http.ResponseWriter, r *http.Request, name string) {
	m.mu.Lock()
	file, known := m.files[name]
	paths := m.paths
	m.mu.Unlock()
	opened, err := os.Open(file.path)
	if !known || err != nil {
		http.NotFound(w, r)
		return
	}
	defer opened.Close()
	info, err := opened.Stat()
	if err == nil && names(file.path, info) {
		var text []byte
		if text, err = os.ReadFile(file.path); err == nil {
			_, _ = paths.WriteString(w, string(text))
			return
		}
	}
	if err != nil {
		http.Error(w, "the file can't be read", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, "", time.Time{}, opened)
}

// inJSON is how a path is written in JSON.
func inJSON(text string) string {
	data, _ := json.Marshal(text)
	return string(data[1 : len(data)-1])
}
