package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

const asideForUpdate = "Slop Machine: put aside to update the folder"

// UpdateFolder brings the finished parts into the customer's own project
// folder before the milestone is delivered, because they pressed the button.
// Files they changed and didn't save in Git stay as they are. When those are
// in the way, or a program has the folder open and may hold unsaved work,
// nothing happens and the answer names them. With anyway it goes ahead, and
// puts the files that the customer has seen named aside for the update and back
// after it. Note says what came of it.
func (e *Engine) UpdateFolder(ctx context.Context, projectID string, anyway bool, seen []string) (store.FolderUpdate, error) {
	s, err := e.copyOf(ctx, projectID)
	if s == nil {
		return store.FolderUpdate{}, cmp.Or(err, store.ErrNotFound)
	}
	note := func(text string) (store.FolderUpdate, error) { return store.FolderUpdate{Note: text}, nil }
	if s.Delivery != nil {
		return note("The milestone is being checked and delivered into your folder right now.")
	}
	ctx = context.WithoutCancel(ctx) // closing the page doesn't leave this half done
	git := e.cfg.Workspaces
	deliveries := map[string]workspace.Delivery{}
	refused := &workspace.DeliveryRefusedError{}
	var fresh []workspace.Commit
	for _, member := range s.Members {
		repo, work := member.Repository, member.start()
		mine, err := git.TargetTip(ctx, repo)
		if errors.Is(err, workspace.ErrPending) {
			return note("Nothing changed, because your folder " + repo.Folder + " is on another branch than the project's.")
		}
		if err != nil {
			return store.FolderUpdate{}, err
		}
		news, err := git.Missing(ctx, repo, work, mine)
		if err != nil {
			return store.FolderUpdate{}, err
		}
		if len(news) == 0 {
			continue
		}
		fresh = append(fresh, news...)
		candidate, err := git.Join(ctx, repo, mine, work)
		if conflict := (*workspace.ConflictError)(nil); errors.As(err, &conflict) {
			return note("Nothing changed, because your own commits and the finished tasks changed the same files: " + strings.Join(conflict.Paths, ", ") + ". An agent brings them together when the milestone is delivered.")
		}
		if err != nil {
			return store.FolderUpdate{}, err
		}
		delivery, err := git.DeliverAsIs(ctx, repo, mine, work, candidate)
		if err == nil {
			err = git.CheckDelivery(ctx, repo, delivery)
		}
		if folder := (*workspace.DeliveryRefusedError)(nil); errors.As(err, &folder) {
			for _, path := range folder.Protected {
				refused.Protected = append(refused.Protected, s.fileName(member, path))
			}
			delivery.Open = folder.Protected // it goes ahead once the customer has seen them all
			if folder.Detail != "" {
				return note("Git didn't let the app update your folder: " + folder.Detail)
			}
			for _, path := range folder.Paths {
				refused.Paths = append(refused.Paths, s.fileName(member, path))
			}
		} else if err != nil {
			return store.FolderUpdate{}, err
		}
		deliveries[member.ID] = delivery
	}
	if len(deliveries) == 0 {
		e.noteFolders(ctx, s)
		return note("Your folder already has everything that is finished.")
	}
	programs := e.programsIn(ctx, s)
	unseen := func(file string) bool { return !slices.Contains(seen, file) } // saved since then, perhaps
	if len(programs) != 0 && !anyway || slices.ContainsFunc(slices.Concat(refused.Paths, refused.Protected), unseen) {
		return store.FolderUpdate{Files: refused.Paths, Programs: programs, Protected: refused.Protected}, nil
	}
	stashes, err := e.saveOperatorChanges(ctx, s, "stash", refused.Paths, asideForUpdate)
	for _, member := range s.Members {
		if delivery, ok := deliveries[member.ID]; ok && err == nil {
			err = git.Deliver(ctx, member.Repository, delivery)
		}
	}
	text := "Your project folder is up to date now."
	for _, stash := range stashes {
		clash, backErr := git.BringBack(ctx, stash)
		err = errors.Join(err, backErr)
		if clash {
			text += fmt.Sprintf(" Your own changes in %s clash with them, so Git keeps yours in its stash as “%s”.", stash.Folder, asideForUpdate)
		}
	}
	text += loadAgain(programs)
	e.noteFolders(ctx, s)
	if err != nil {
		return store.FolderUpdate{}, err
	}
	_, err = e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, Text: text, Detail: "New there:\n" + workspace.Listed(fresh)})
	return store.FolderUpdate{Note: text}, err
}

// programsIn names the customer's programs that have the project open.
func (e *Engine) programsIn(ctx context.Context, s *projectState) []string {
	if e.cfg.ProgramsWriting == nil {
		return nil
	}
	return e.cfg.ProgramsWriting(ctx, s.folders())
}

// loadAgain tells what to do in programs whose files changed under them.
func loadAgain(programs []string) string {
	if len(programs) == 0 {
		return ""
	}
	return fmt.Sprintf(" The project was open in %s. If it asks about changed files, have them loaded again. If you have something there that isn't saved yet, save it under another name first.", strings.Join(programs, ", "))
}

// onTheWay is work that goes online and isn't everywhere yet: how many finished
// parts and changes of others the customer's own folder lacks, and why delivered
// work isn't merged online.
type onTheWay struct {
	behind    int
	notOnline string
}

func (e *Engine) OnTheWay(projectID string) (behind int, notOnline string) {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	now := e.onTheWay[projectID]
	return now.behind, now.notOnline
}

// noteFolders looks again and tells the page when that changed.
func (e *Engine) noteFolders(ctx context.Context, s *projectState) {
	var now onTheWay
	if s.BranchMode != nil && s.BranchMode.Enabled {
		for _, member := range s.Members {
			news, err := e.cfg.Workspaces.Missing(ctx, member.Repository, member.start(), member.Repository.TargetRef)
			if err != nil {
				return
			}
			now.behind += len(news)
			// What was delivered last is in the anchor, with what others put online.
			left, err := e.cfg.Workspaces.Missing(ctx, member.Repository, member.Anchor, e.cfg.Workspaces.Seen(ctx, member.Repository))
			if err != nil {
				return
			}
			if len(left) != 0 {
				now.notOnline = strings.TrimSpace(now.notOnline + " " + s.BranchMode.Why[member.ID])
			}
		}
	}
	e.activeMu.Lock()
	changed := e.onTheWay[s.ProjectID] != now
	e.onTheWay[s.ProjectID] = now
	e.activeMu.Unlock()
	if changed {
		_ = e.cfg.Store.NotifyProject(ctx, s.ProjectID)
	}
}
