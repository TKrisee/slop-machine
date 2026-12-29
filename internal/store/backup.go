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
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// CopyTo writes the database as it is at this moment to a new file, while
// others go on reading and writing. The copy is marked as a backup, and has
// nothing of what holds only on this computer: signed-in browsers, the computers
// that belong to it, and sign-ins, whose secrets aren't in the database.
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
		settings.Backup = Backup{} // with an ID of its own later, because this app may go on too
		settings.FromBackup = time.Now().UTC().Format(time.RFC3339)
		if err := writeSettings(ctx, tx, settings); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM browser_session;
UPDATE mcp_servers SET data=json_set(CAST(data AS TEXT),'$.SignedIn',json('false')) WHERE json_extract(CAST(data AS TEXT),'$.SignedIn')`)
		return err
	})
}

// SignInTo keeps the browsers that are signed in here signed in on a copied
// database, which is about to take this one's place.
func (s *Store) SignInTo(ctx context.Context, file string) error {
	type session struct {
		verifier []byte
		expires  int64
	}
	sessions, err := queryAll(ctx, s.db, func(scan scanner) (one session, err error) {
		return one, scan.Scan(&one.verifier, &one.expires)
	}, "SELECT verifier,expires FROM browser_session")
	if err != nil {
		return err
	}
	return change(ctx, file, func(tx *sql.Tx) error {
		for _, one := range sessions {
			if _, err := tx.ExecContext(ctx, "INSERT INTO browser_session(verifier,expires) VALUES(?,?)", one.verifier, one.expires); err != nil {
				return err
			}
		}
		return nil
	})
}

// ErrBackupFolder is a folder that backups can't be in.
var ErrBackupFolder = fmt.Errorf("%w: backups can't be in this folder", ErrInvalid)

// backupFolder checks a folder that was chosen for backups. One in a project or
// in the app's own data can be cleared away, and the backups with it.
func (s *Store) backupFolder(ctx context.Context, folder string) (string, error) {
	if folder == "" {
		return "", nil
	}
	if path, err := AbsoluteFolder(folder); err == nil { // else it can be a whole drive
		folder = path
	}
	real, err := filepath.EvalSymlinks(folder)
	if err != nil || !filepath.IsAbs(folder) {
		return "", ErrBackupFolder
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return "", ErrBackupFolder
	}
	own, err := filepath.EvalSymlinks(filepath.Dir(s.path))
	if err != nil {
		return "", err
	}
	projects, err := queryAll(ctx, s.db, scanValue[string], "SELECT folder FROM projects UNION ALL SELECT path FROM project_folders")
	if slices.ContainsFunc(append(projects, own), func(root string) bool { return platform.Inside(root, real) }) {
		return "", ErrBackupFolder
	}
	return folder, err
}

// NoteBackup changes what is known of the daily backups.
func (s *Store) NoteBackup(ctx context.Context, change func(*Backup)) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		settings, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		change(&settings.Backup)
		return errors.Join(writeSettings(ctx, tx, settings), addEvent(ctx, tx, ShopID, "settings.updated", settings))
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
