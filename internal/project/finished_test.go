package project

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// A milestone that only packs what the one before built changes no source
// file. It is delivered all the same, and the customer gets what was packed.
func TestAMilestoneThatOnlyPacksIsDelivered(t *testing.T) {
	t.Parallel()
	for name, push := range map[string]bool{"on this computer": false, "online": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var p anyRemoteProject
			if push {
				p = newOnlineProject(t, "ssh://git@github.com/acme/app.git").anyRemoteProject
			} else {
				p = newAnyRemoteProject(t, false, nil)
			}
			p.run(t)
			p.next(t)
			gittest.Write(t, p.folder, "Finished/2026-01-02 15.04.05 Before/Game.zip", "the old game")
			p.state.Plan.Parts[0].Check.Command = "echo ran >> Finished/.runs; printf 'the game' > Finished/Game.zip"
			workers, review, started := 0, "", false
			p.engine.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
				channel, err := p.fake(ctx, opts)
				return scriptedChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
					if strings.HasPrefix(turn.Input, "Review milestone") {
						review, started = turn.Input, p.engine.deliveryStarted(ctx, p.state)
					}
					if opts.Role == "lead" {
						return channel.Start(ctx, turn)
					}
					workers++
					packed := filepath.Join(opts.CWD, workspace.FinishedFolder, "Game.zip")
					if err := os.MkdirAll(filepath.Dir(packed), 0o700); err != nil {
						return nil, err
					}
					// Git can't tell that the check has something new to look at, or to pack.
					if err := errors.Join(callRunCheck(ctx, opts), os.Remove(packed), callRunCheck(ctx, opts)); err != nil {
						return nil, err
					}
					return jsonTurn(workerReport{Status: "done", Summary: "Packed it."})
				}), err
			})}}
			p.run(t)
			if workers != 1 || !strings.Contains(review, " Build command/Game.zip.") || strings.Contains(review, "changed no file") {
				t.Fatalf("%d worker turns, and the Lead reviewed:\n%s", workers, review)
			}
			if started {
				t.Fatal("the delivery counts as begun before anything of it is in the folder")
			}
			messages, err := p.db.FilterMessages(ctx, p.state.ChannelID, "", false, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			given, delivered := "", 0
			for _, m := range messages {
				given = cmp.Or(m.Folder, given)
				if m.Kind == "delivery" {
					delivered++
				}
			}
			if runs, _ := os.ReadFile(filepath.Join(given, ".runs")); string(runs) != "ran\nran\n" || delivered != 2 {
				t.Fatalf("%d deliveries in the chat, and the check ran as %q", delivered, runs)
			}
			if data, err := os.ReadFile(filepath.Join(given, "Game.zip")); err != nil || string(data) != "the game" || filepath.Dir(given) != filepath.Join(p.folder, "Finished") {
				t.Fatalf("the chat leads to %q with %q: %v", given, data, err)
			}
			if left, err := os.ReadDir(filepath.Dir(given)); err != nil || len(left) != 1 {
				t.Fatalf("the customer still has the old game: %v, %v", left, err)
			}
		})
	}
}

// What the button on the delivery opens can be a file the customer got, also
// from an earlier milestone, when it is there. For a program of another system
// it opens the folder.
func TestALaunchCanOpenAFinishedFile(t *testing.T) {
	t.Parallel()
	_, s, _ := checkedDelivery(t)
	others := map[string]string{"linux": "MZ\x90\x00", "darwin": "MZ\x90\x00", "windows": "\x7fELF"}[runtime.GOOS]
	gittest.Write(t, s.Repository.Folder, "Finished/2026-01-02 Game/Tower.txt", "MZ is how it begins")
	gittest.Write(t, s.Repository.Folder, "Finished/2026-01-02 Game/Other", others+" program")
	gittest.Write(t, s.Repository.Folder, "page.html", "of a folder that the milestone doesn't change")
	for name, ok := range map[string]bool{"page.html": true, "Finished/2026-01-02 Game/Tower.txt": true, "Finished/2026-01-02 Game/Other": true, "Finished/2026-01-02 Game/Gone.txt": false, "Finished/2026-01-02 Game": false, "result.txt": false} {
		err := s.validateLaunch(&deliveryIntent{}, &review{Verdict: "accept", Launch: &store.LaunchSpec{Kind: "open", Path: name}})
		if (err == nil) != ok {
			t.Errorf("%s can open: %v, want %v", name, err, ok)
		}
	}
}

// An older file stays while the customer's button opens it or an unfinished part
// builds on it, and as long as the delivered milestone packed nothing.
func TestAnOlderFinishedFileStaysWhileItIsUsed(t *testing.T) {
	t.Parallel()
	_, s, _ := checkedDelivery(t)
	at := func(day, file string) string {
		return filepath.Join(s.Repository.Folder, "Finished", "2026-01-"+day+" 15.04.05 Game", file)
	}
	for _, day := range []string{"02", "03", "04", "05", "06"} {
		gittest.Write(t, filepath.Dir(at(day, "")), filepath.Base(at(day, ""))+"/Game.zip", day)
	}
	s.Plan.Parts = []partSpec{{ID: "now"}, {ID: "next", Milestone: 2, Received: []string{at("03", "Game.zip")}}}
	left := func() (days string) {
		for _, day := range []string{"02", "03", "04", "05", "06"} {
			if _, err := os.Stat(at(day, "Game.zip")); err == nil {
				days += day + " "
			}
		}
		return days
	}
	launch := &store.LaunchSpec{Folder: s.Members[0].ID, Kind: "open", Path: "Finished/2026-01-04 15.04.05 Game/Game.zip"}
	program := &store.LaunchSpec{Kind: "run", Command: []string{"java", "-jar", "Finished/2026-01-03 15.04.05 Game/Game.zip"}}
	s.Completed = map[string]partReceipt{}
	s.clearFinished(launch)
	if days := left(); days != "02 03 04 05 06 " {
		t.Fatalf("a milestone without files left those of %s", days)
	}
	s.Completed["now"] = partReceipt{Files: []string{at("06", "Game.zip")}}
	s.clearFinished(launch)
	if days := left(); days != "03 04 06 " {
		t.Fatalf("those of %s are left", days)
	}
	s.Plan.Parts = s.Plan.Parts[:1]
	s.clearFinished(program)
	if days := left(); days != "03 06 " {
		t.Fatalf("those of %s are left beside what the button runs", days)
	}
}

// The Reviewer tries what the customer gets, also when no source file changed.
func TestTheReviewerTriesWhatWasPacked(t *testing.T) {
	t.Parallel()
	m := newReviewedMilestone(t, func(int, string) (finding, error) { return finding{}, nil })
	m.state.Plan.Parts[0].Check.Command = "test -s Finished/page.txt"
	worker := m.engine.cfg.Runner
	m.engine.cfg.Runner = scriptedRunner(func(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		if opts.Role != "lead" && !strings.HasPrefix(opts.DeveloperInstructions, "# Reviewer turn") {
			opts.CWD = filepath.Join(opts.CWD, workspace.FinishedFolder)
			if err := os.MkdirAll(opts.CWD, 0o700); err != nil {
				return nil, err
			}
		}
		return worker.Open(ctx, opts)
	})
	m.run(t)
	if len(m.looks) != 1 || !strings.Contains(m.looks[0], "in its folder Finished: page.txt.") {
		t.Fatalf("the Reviewer was asked: %q", m.looks)
	}
}
