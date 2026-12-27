package remote

import (
	"cmp"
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
)

// mirror gives agents on another computer the files that texts for them name by
// their paths on this one: the project's context packet, what came with chat
// messages, and skills. A file goes over once something names it, and again when
// it has changed. In the texts its path there takes the place of the one here.
type mirror struct {
	dirs  []mirrored
	there string // the folder on the other computer, with / on every system, as JSON and the shell take it

	mu    sync.Mutex
	files map[string]mirroredFile // by name there, with /
	paths *strings.Replacer       // from the paths here to those there
}

// mirrored is a folder here, and where its files are in the one there.
type mirrored struct {
	here, name string
	whole      bool // a file goes with its folder in here, as a skill does
}

type mirroredFile struct{ path, stamp string }

// largestText is how much of a file is searched for the paths of others.
const largestText = 16 << 20

// tell makes a text one for the other computer.
func (m *mirror) tell(text string) (told, error) {
	texts, files, err := m.tellAll(text)
	return told{texts[0], files}, err
}

func (m *mirror) tellAll(texts ...string) ([]string, []note, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := map[string]mirroredFile{}
	for name, file := range m.files { // an agent may open one again that an earlier text named
		if err := m.add(next, name, file.path); err != nil {
			return texts, nil, err
		}
	}
	for _, text := range texts {
		if err := m.find(next, text); err != nil {
			return texts, nil, err
		}
	}
	m.files, m.paths = next, m.replacer(next)
	var files []note
	for name, file := range next {
		files = append(files, note{name, file.stamp})
	}
	texts = slices.Clone(texts)
	for i, text := range texts {
		texts[i] = m.paths.Replace(text)
	}
	return texts, files, nil
}

// find adds the files that a text names.
func (m *mirror) find(files map[string]mirroredFile, text string) error {
	for _, dir := range m.dirs {
		for _, here := range slices.Compact([]string{dir.here, inJSON(dir.here)}) {
			_, rest, found := strings.Cut(text, here)
			for ; found; _, rest, found = strings.Cut(rest, here) {
				if err := m.follow(files, dir, "", rest); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// follow adds the file in dir whose path a text goes on with after at. Names can
// have spaces, so what is there decides where a name ends.
func (m *mirror) follow(files map[string]mirroredFile, dir mirrored, at, rest string) error {
	rest = strings.TrimLeft(rest, `/\`)
	entries, err := os.ReadDir(filepath.Join(dir.here, at))
	if err != nil {
		return nil // nothing of ours after all
	}
	var next fs.DirEntry
	for _, entry := range entries {
		if name := entry.Name(); (strings.HasPrefix(rest, name) || strings.HasPrefix(rest, inJSON(name))) && (next == nil || len(name) > len(next.Name())) {
			next = entry
		}
	}
	if next == nil {
		return nil
	}
	at = filepath.Join(at, next.Name())
	switch {
	case dir.whole && next.IsDir():
		return filepath.WalkDir(filepath.Join(dir.here, at), func(file string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			return m.add(files, dir.at(file), file)
		})
	case next.IsDir():
		after, plain := strings.CutPrefix(rest, next.Name())
		if !plain {
			after = strings.TrimPrefix(rest, inJSON(next.Name()))
		}
		return m.follow(files, dir, at, after)
	}
	file := filepath.Join(dir.here, at)
	return m.add(files, dir.at(file), file)
}

// at is the name there of a file in the folder: Windows doesn't allow every one
// that a Mac does.
func (d mirrored) at(file string) string {
	name, _ := filepath.Rel(d.here, file)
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
	return path.Join(d.name, strings.Join(parts, "/"))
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
	for _, dir := range m.dirs {
		pair(dir.here, dir.name)
	}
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
