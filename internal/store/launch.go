package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// FinishedFolder in a project folder has what the project gives out as files,
// such as a packed game, an installer or a film.
const FinishedFolder = "Finished"

type LaunchSpec struct {
	Folder  string   `json:"folder,omitempty"`
	Kind    string   `json:"kind"`
	Path    string   `json:"path,omitempty"`
	Command []string `json:"command,omitempty"`
	URL     string   `json:"url,omitempty"`
	Ready   string   `json:"ready,omitempty"`
}

type LaunchPreview struct {
	Kind               string `json:"kind"`
	Label              string `json:"label"`
	Command            string `json:"command,omitempty"`
	Running            bool   `json:"running,omitempty"`
	MergedCheckSkipped bool   `json:"mergedCheckSkipped,omitempty"`
	URL                string `json:"url,omitempty"`
	System             string `json:"system,omitempty"` // of a program that this computer can't start: its folder opens
}
type LaunchTarget struct {
	ProjectID, Folder  string
	Spec               *LaunchSpec
	MergedCheckSkipped bool
}
type LaunchResult struct {
	URL     string `json:"url,omitempty"`
	Running bool   `json:"running"`
}

// RepoPath reports whether name is a slash-separated path inside a
// repository: relative, clean, not the root, free of backslashes and control
// characters, and with no .git component in any letter case.
func RepoPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "\\\x00\r\n\t") &&
		!slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool { return strings.EqualFold(part, ".git") })
}

// ValidateLaunch checks a launch's shape: a relative file path to open, or a
// start command, with the local http://127.0.0.1:PORT URL it serves unless it
// has a window of its own. Its messages go to the Lead.
func ValidateLaunch(spec LaunchSpec) error {
	switch spec.Kind {
	case "open":
		if len(spec.Path) > 512 || !RepoPath(spec.Path) ||
			len(spec.Command) != 0 || spec.URL != "" || spec.Ready != "" {
			return errors.New("launch.open requires a relative path to a checked file")
		}
	case "run":
		if spec.Path != "" || len(spec.Command) == 0 || len(spec.Command) > 32 || strings.TrimSpace(spec.Command[0]) == "" ||
			len(spec.Ready) > 512 || slices.ContainsFunc(spec.Command, func(arg string) bool { return len(arg) > 1024 || strings.ContainsAny(arg, "\x00\r\n") }) {
			return errors.New("launch.run requires the start command as argv")
		}
		if spec.URL == "" && spec.Ready == "" {
			return nil
		}
		address, err := url.Parse(spec.URL)
		if err != nil || address.Scheme != "http" || address.User != nil || address.Hostname() != "127.0.0.1" {
			return errors.New("launch.run URL must be a local http://127.0.0.1:PORT address")
		}
		if port, err := strconv.Atoi(address.Port()); err != nil || port < 1024 || port > 65535 {
			return errors.New("launch.run URL must specify a port between 1024 and 65535")
		}
	default:
		return errors.New("launch kind must be open or run")
	}
	return nil
}

// File is the file that kind open opens, and the system it is a program for
// when this computer can't start it.
func (t LaunchTarget) File() (file, system string) {
	file = filepath.Join(t.Folder, filepath.FromSlash(t.Spec.Path))
	if system = platform.ProgramFor(file); system == runtime.GOOS {
		system = ""
	}
	return file, system
}

// Preview is the header button for the newest delivery's launch.
func (t LaunchTarget) Preview() *LaunchPreview {
	if t.Spec.Kind == "open" {
		label := "Open project"
		if strings.HasPrefix(t.Spec.Path, FinishedFolder+"/") {
			label = "Open " + path.Base(t.Spec.Path)
		}
		_, system := t.File()
		if system != "" {
			label = "Open the folder"
		}
		return &LaunchPreview{Kind: "open", Label: label, System: system, MergedCheckSkipped: t.MergedCheckSkipped}
	}
	kind := "run"
	if t.Spec.URL == "" {
		kind = "open" // the browser has nothing to show
	}
	return &LaunchPreview{Kind: kind, Label: "Run project", Command: shownCommand(t.Spec.Command), MergedCheckSkipped: t.MergedCheckSkipped}
}

// shownCommand is the exact argv for the operator to read before they run it.
// An argument that is empty, has a space or has characters a screen wouldn't
// show is quoted.
func shownCommand(argv []string) string {
	words := make([]string, len(argv))
	for i, arg := range argv {
		words[i] = arg
		if quoted := strconv.Quote(arg); arg == "" || strings.Contains(arg, " ") || quoted != `"`+arg+`"` {
			words[i] = quoted
		}
	}
	return strings.Join(words, " ")
}

func (s *Store) ProjectLaunchTarget(ctx context.Context, projectID string) (LaunchTarget, error) {
	var target LaunchTarget
	var delivery MessageCard
	err := s.db.QueryRowContext(ctx, `
SELECT p.id,p.folder,m.card,l.spec
FROM projects p JOIN channels c ON c.project_id=p.id JOIN messages m ON m.channel_id=c.id AND m.kind='delivery'
LEFT JOIN delivery_launches l ON l.message_id=m.id
WHERE p.id=? ORDER BY m.seq DESC LIMIT 1`, projectID).
		Scan(&target.ProjectID, &target.Folder, asJSON{&delivery}, asJSON{&target.Spec})
	if err != nil {
		return LaunchTarget{}, recordError(err)
	}
	target.MergedCheckSkipped = delivery.MergedCheckSkipped
	if target.Spec == nil {
		return LaunchTarget{}, ErrNotFound
	}
	// A launch in another folder of the project is there while that is still one.
	if folder := target.Spec.Folder; folder != "" && folder != MainFolderID {
		err = s.db.QueryRowContext(ctx, "SELECT path FROM project_folders WHERE project_id=? AND id=?", projectID, folder).Scan(&target.Folder)
	}
	return target, recordError(err)
}

// NotifyProject tells clients that something changed that the server adds to
// every project it sends, such as its launch.
func (s *Store) NotifyProject(ctx context.Context, projectID string) error {
	return s.write(ctx, func(tx *sql.Tx) error { return projectUpdated(ctx, tx, projectID) })
}
