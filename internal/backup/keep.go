package backup

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/platform"
)

// Program is what keeps the backups, as the app installs it.
const Program = "restic@0.20.0"

// FolderName is what the backups are in, inside the folder that the customer chose.
const FolderName = "Slop Machine backups"

// days is how many are kept, the last one of each.
const days = "7"

// Keeper keeps backups in a folder, such as one on a network storage. Each has
// everything, and what didn't change is there only once.
type Keeper struct {
	Restic string // the program
	ID     string // of what is backed up: several apps can share a folder, and each removes only its own
	Place  string // the folder that the customer chose
	Own    string // a folder of the app's own on this computer
}

// Kept is a finished backup.
type Kept struct {
	ID    string    `json:"id"`
	Of    string    `json:"hostname"`
	Time  time.Time `json:"time"`
	Tags  []string  `json:"tags"`
	Paths []string  `json:"paths"` // what it has, by where that was
}

// The tags of a backup. A finished one is complete, or partial when a project
// couldn't be read. Seven days of each are kept: a disk that isn't connected for
// a week must not cost the last backup of what is on it.
const (
	making   = "making"
	complete = "complete"
	partial  = "partial"
)

// keeper has restic, which the app gets when it is first needed.
func (a App) keeper(ctx context.Context, id, place string) (Keeper, error) {
	if err := a.Install(ctx, Program); err != nil {
		return Keeper{}, fmt.Errorf("the app couldn't get restic, the program that keeps the backups: %w", err)
	}
	restic, err := exec.LookPath("restic")
	own := filepath.Join(a.Data, "backup")
	return Keeper{Restic: restic, ID: id, Place: place, Own: own}, errors.Join(err, os.MkdirAll(own, 0o700))
}

// folder has the backups. The customer may have chosen it itself.
func (k Keeper) folder() string {
	if filepath.Base(k.Place) == FolderName {
		return k.Place
	}
	return filepath.Join(k.Place, FolderName)
}

// run runs restic on the kept backups. Its answers are lines of JSON.
func (k Keeper) run(ctx context.Context, args ...string) (out []byte, err error) {
	defer debug.Took("restic", "args", args)(&err)
	cmd := exec.CommandContext(ctx, k.Restic, append([]string{
		"--repo", k.folder(), "--insecure-no-password", "--cache-dir", filepath.Join(k.Own, "cache"), "--cleanup-cache", "--json", "--retry-lock", "1m"}, args...)...)
	cmd.Dir = k.Own
	// Go interrupts its own threads, which some network folders on Linux answer
	// with an error in the middle of a file.
	cmd.Env = append(os.Environ(), "GODEBUG=asyncpreemptoff=1", "GOMAXPROCS=2") // the other processors are for the agents
	group := platform.NewGroup(cmd)
	cmd.Cancel, cmd.WaitDelay = group.End, 10*time.Second
	var stdout bytes.Buffer
	stderr := platform.Tail{}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := group.Start(); err != nil {
		return nil, err
	}
	err = cmd.Wait()
	_ = group.End()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		text, _ := stderr.Text()
		return stdout.Bytes(), fmt.Errorf("%s (%w)", reason(text), err)
	}
	return stdout.Bytes(), nil
}

// reason is what restic says of a failure, one sentence of it.
func reason(text string) string {
	var said string
	for line := range strings.Lines(text) {
		var message struct {
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &message) == nil {
			line = cmp.Or(message.Error.Message, message.Message)
		}
		line = strings.ReplaceAll(line, "Fatal: ", "")
		said = cmp.Or(strings.TrimSpace(line), said)
	}
	return said
}

// Begin makes the place for backups in the chosen folder, unless it is there.
func (k Keeper) Begin(ctx context.Context) error {
	if _, err := os.Stat(k.Place); err != nil { // restic would make it, also where a disk isn't connected
		return fmt.Errorf("%s isn't there", k.Place)
	}
	if _, err := os.Stat(filepath.Join(k.folder(), "config")); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := k.run(ctx, "init")
	return err
}

// Save makes a backup of the app and removes those that are too old. left says
// what couldn't be read. It can be interrupted at any time. It never makes the
// place for backups: where that is gone, a network storage or a disk isn't
// connected.
func (k Keeper) Save(ctx context.Context, from App) (left []string, err error) {
	if _, err := os.Stat(filepath.Join(k.folder(), "config")); err != nil {
		return nil, fmt.Errorf("%s can't be reached. Is the disk or the network storage connected?", k.folder())
	}
	if _, err := k.run(ctx, "unlock"); err != nil { // left by one that was interrupted
		return nil, err
	}
	id, left, err := k.copy(ctx, from)
	if err != nil {
		return nil, err
	}
	finished := complete
	if len(left) != 0 {
		finished = partial
	}
	for _, step := range [][]string{
		{"check", "--read-data-subset", fmt.Sprintf("%d/7", time.Now().YearDay()%7+1)}, // all of it in a week, and before anything goes
		{"tag", "--set", finished, id},
		{"forget", "--host", k.ID, "--tag", making, "--unsafe-allow-remove-all"},
		{"forget", "--host", k.ID, "--group-by", "tags", "--tag", complete, "--tag", partial, "--keep-daily", days, "--prune"},
	} {
		if _, err := k.run(ctx, step...); err != nil {
			return nil, err
		}
	}
	return left, nil
}

// copy brings a picture of this moment, and all that belongs to it, into the
// kept backups. When Git tidies up meanwhile, or a file goes away, something may
// have been missed, so it is done once more.
func (k Keeper) copy(ctx context.Context, from App) (id string, left []string, err error) {
	var failed error
	dir := filepath.Join(k.Own, "now")
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	for range 3 {
		contents, err := from.Take(ctx, dir)
		if err != nil {
			return "", nil, err
		}
		before, err := contents.packed()
		if err != nil {
			return "", nil, err
		}
		list := filepath.Join(k.Own, "paths")
		if err := os.WriteFile(list, []byte(strings.Join(append(contents.Paths(), dir), "\n")), 0o600); err != nil {
			return "", nil, err
		}
		out, saveErr := k.run(ctx, "backup", "--quiet", "--files-from-verbatim", list, "--host", k.ID, "--group-by", "host", "--tag", making)
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		after, err := contents.packed()
		if err != nil {
			return "", nil, err
		}
		if failed = saveErr; failed == nil && !slices.Equal(before, after) {
			failed = errors.New("Git tidied up in a project each time")
		}
		if failed == nil {
			var summary struct {
				ID string `json:"snapshot_id"`
			}
			err := json.Unmarshal(out, &summary)
			return summary.ID, contents.left(), err
		}
	}
	return "", nil, failed
}

// packed is what Git has packed in all of the backup's repositories.
func (c Contents) packed() ([]string, error) {
	var all []string
	for _, project := range c.Projects {
		for _, folder := range project.Folders {
			if folder.LeftOut != "" {
				continue
			}
			packs, err := folder.Repository.Packed()
			if err != nil {
				return nil, err
			}
			all = append(all, packs...)
		}
	}
	return all, nil
}

// List names the finished backups, the latest first, also those of other apps.
// Like all that only reads, it leaves the kept backups as they are: the computer
// that made them may have ended in the middle of one, or use them now.
func (k Keeper) List(ctx context.Context) ([]Kept, error) {
	out, err := k.run(ctx, "snapshots", "--no-lock", "--tag", complete, "--tag", partial)
	if err != nil {
		return nil, err
	}
	var kept []Kept
	err = json.Unmarshal(out, &kept)
	slices.SortFunc(kept, func(a, b Kept) int { return b.Time.Compare(a.Time) })
	return kept, err
}

// Dir is the backup's own folder, by where it was.
func (k Kept) Dir() string {
	return k.Paths[slices.IndexFunc(k.Paths, func(path string) bool { return strings.HasSuffix(inside(path), "/backup/now") })]
}

// contents is what a backup says of itself.
func (k Keeper) contents(ctx context.Context, kept Kept) (c Contents, err error) {
	text, err := k.run(ctx, "dump", "--no-lock", kept.ID, inside(kept.Dir())+"/"+contentsFile)
	if err == nil {
		err = json.Unmarshal(text, &c)
	}
	return c, err
}

// Get brings a folder out of a backup to another one.
func (k Keeper) Get(kept Kept) Get {
	return func(ctx context.Context, from, to string) error {
		if !slices.Contains(kept.Paths, from) {
			return nil
		}
		_, err := k.run(ctx, "restore", "--no-lock", kept.ID+":"+inside(from), "--target", to, "--exclude-xattr", "*")
		return err
	}
}

// inside is how restic names a path in a backup: one from Windows with slashes,
// and with the drive, or the computer and what it shares, as one folder.
func inside(path string) string {
	if strings.HasPrefix(path, "/") {
		return path
	}
	drive := onWindows.FindString(path)
	return "/" + strings.TrimSuffix(drive, ":") + strings.ReplaceAll(path[len(drive):], `\`, "/")
}

var onWindows = regexp.MustCompile(`^([A-Za-z]:|\\\\[^\\]+\\[^\\]+)`)
