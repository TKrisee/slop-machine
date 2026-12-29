package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

// CopyTo writes the database as it is at this moment to a new file, while
// others go on reading and writing. The copy is marked as a backup, and has
// nothing of what holds only on this computer: signed-in browsers and the
// computers that belong to it.
func (s *Store) CopyTo(ctx context.Context, file string) error {
	from, err := openFile(s.path, "mode=ro&_busy_timeout=5000")
	if err != nil {
		return err
	}
	_, err = from.ExecContext(ctx, "VACUUM INTO ?", file)
	if err = errors.Join(err, from.Close()); err != nil {
		return err
	}
	return change(ctx, file, func(tx *sql.Tx) error {
		settings, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		without := defaultSettings()
		settings.Computers, settings.MainComputer = without.Computers, nil
		settings.ProjectComputers, settings.ProjectReadiness = without.ProjectComputers, without.ProjectReadiness
		settings.FromBackup = time.Now().UTC().Format(time.RFC3339)
		if err := writeSettings(ctx, tx, settings); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM browser_session")
		return err
	})
}

// change changes a database file that no Store has open. What is deleted in it
// can't be read in the file any more.
func change(ctx context.Context, file string, with func(*sql.Tx) error) error {
	db, err := openFile(file, "mode=rw&_secure_delete=on")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := with(tx); err != nil {
		return err
	}
	return errors.Join(tx.Commit(), db.Close())
}

// located are the columns with folders of this computer in them.
var located = []struct {
	table, column string
	json          bool
}{
	{"projects", "folder", false}, {"project_folders", "path", false}, {"project_folders", "common_dir", false},
	{"project_states", "state", true}, {"project_parts", "data", true}, {"messages", "card", true}, {"messages", "interaction", true},
	{"delivery_launches", "spec", true}, {"mcp_servers", "data", true},
}

// Relocate has a copied database name the folders where they are now: moved
// has each new one by the old. What is a path in or below one of them changes.
// In a text only the app's own data folder does, which the app itself wrote there.
// New projects go in projectsDir.
func Relocate(ctx context.Context, file, oldData, data, projectsDir string, moved map[string]string) error {
	old := slices.SortedFunc(maps.Keys(moved), func(a, b string) int { return len(b) - len(a) }) // the innermost first
	inTexts := strings.NewReplacer(oldData+"/", data+"/", oldData+`\`, data+`\`)
	at := func(text string) string {
		for _, from := range old {
			if rest, ok := strings.CutPrefix(text, from); ok && (rest == "" || os.IsPathSeparator(rest[0])) {
				return moved[from] + inTexts.Replace(rest)
			}
		}
		return inTexts.Replace(text)
	}
	return change(ctx, file, func(tx *sql.Tx) error {
		for _, in := range located {
			rows, err := queryMap[[]byte](ctx, tx, "SELECT rowid,"+in.column+" FROM "+in.table+" WHERE "+in.column+" IS NOT NULL")
			if err != nil {
				return err
			}
			if !in.json { // two projects may change places, and no two have the same one
				if _, err := tx.ExecContext(ctx, "UPDATE "+in.table+" SET "+in.column+"='moving '||rowid WHERE "+in.column+" IS NOT NULL"); err != nil {
					return err
				}
			}
			for row, was := range rows {
				var now any = at(string(was))
				if in.json {
					if now, err = relocateJSON(was, at); err != nil {
						return fmt.Errorf("%s.%s: %w", in.table, in.column, err)
					}
				}
				if _, err := tx.ExecContext(ctx, "UPDATE "+in.table+" SET "+in.column+"=? WHERE rowid=?", now, row); err != nil {
					return err
				}
			}
		}
		settings, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		settings.ProjectsDir = projectsDir
		return writeSettings(ctx, tx, settings)
	})
}

func relocateJSON(data []byte, at func(string) string) ([]byte, error) {
	var value any
	read := json.NewDecoder(bytes.NewReader(data))
	read.UseNumber()
	if err := read.Decode(&value); err != nil {
		return nil, err
	}
	var walk func(any) any
	walk = func(value any) any {
		switch value := value.(type) {
		case string:
			return at(value)
		case []any:
			for i := range value {
				value[i] = walk(value[i])
			}
		case map[string]any:
			for _, key := range slices.Collect(maps.Keys(value)) {
				item := value[key]
				delete(value, key)
				value[at(key)] = walk(item)
			}
		}
		return value
	}
	return json.Marshal(walk(value))
}
