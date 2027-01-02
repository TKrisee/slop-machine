package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/remote"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/update"
)

// restart is what a program gets on its command line that an update starts:
// the new version, or the old one again.
type restart struct {
	port    int    // of the page that waits for it, or 0 after an ordinary start
	problem string // why the old version is back, or ""
}

// upName is the file in which the new version says that it is up, with what
// keeps its agents from working, if anything does.
const upName = ".up"

// startNew starts the version that is now in this one's place, which has let go
// of the data folder, and stays until that one is up. If it doesn't get there,
// the old version is put back and starts again.
func startNew(installer *update.Installer, directory string, port int, agentProblem string) error {
	up := filepath.Join(directory, upName)
	_ = os.Remove(up)
	defer os.Remove(up)
	problem := "The new version didn’t start on this computer, so the old one is back."
	child, ended, err := start(installer.Program, restart{port: port})
	if err == nil {
		var said string
		if said, err = comesUp(directory, child, ended); err == nil && (said == "" || agentProblem != "") {
			return nil
		} else if err == nil {
			problem = "Agents can’t work with the new version on this computer, so the old one is back. " + said
		}
		if child.Process.Signal(syscall.SIGTERM) != nil { // Windows has none
			_ = child.Process.Kill()
		}
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			_ = child.Process.Kill()
			<-ended
		}
	}
	slog.Error("the update is undone: "+problem, "error", err)
	if err := installer.PutBack(); err != nil {
		slog.Error("the old version could not be put back", "error", err)
	}
	_, _, err = start(installer.Program, restart{port, problem})
	return err
}

func start(program string, with restart) (*exec.Cmd, <-chan struct{}, error) {
	args := os.Args[1:]
	if last := slices.Index(args, "--updated-port"); last >= 0 {
		args = args[:last] // what an update before this one added
	}
	cmd := exec.Command(program, append(slices.Clone(args), "--updated-port", strconv.Itoa(with.port), "--update-problem", with.problem)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	platform.NewGroup(cmd) // without its Start, after which Windows would end it together with this one
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	return cmd, ended, nil
}

// trial is how long the new version has to run before the old one lets go.
const trial = 5 * time.Second

// comesUp waits until the new version is up and has run for that long. It
// returns what that one says of its agents.
func comesUp(directory string, child *exec.Cmd, ended <-chan struct{}) (string, error) {
	var said []byte
	late := time.After(2 * time.Minute)
	for isUp := false; ; {
		select {
		case <-ended:
			if isUp && child.ProcessState.Success() {
				return "", nil // the operator has stopped it
			}
			lock, err := lockDirectory(directory)
			if errors.Is(err, errInstanceRunning) {
				return "", nil // the operator was faster and has opened it
			}
			return "", errors.Join(errors.New("it ended: "+child.ProcessState.String()), err, lock.Close())
		case <-late:
			if isUp {
				return string(said), nil
			}
			return "", errors.New("it is not up after two minutes")
		case <-time.After(200 * time.Millisecond):
		}
		if data, err := os.ReadFile(filepath.Join(directory, upName)); err == nil && !isUp {
			said, isUp, late = data, true, time.After(trial)
		}
	}
}

// mainVersion is Installer.Main.
func mainVersion(computers *remote.Computers, current string) (version string, helps bool) {
	main := computers.View().Main
	if main != nil && main.State == store.ComputerOutdated && update.Newer(main.Version, current) {
		version = main.Version
	}
	return version, main != nil
}

// keepUp has a computer that helps get its main one's version, and a main one
// look for a newer release when a computer that helps already has it.
func keepUp(ctx context.Context, computers *remote.Computers, updates *update.Installer) {
	const again = 30 * time.Minute
	var last time.Time
	if updates.Problem() != "" { // it has just tried
		last = time.Now()
	}
	ahead := func() (main, helping bool) {
		newer, _ := updates.Main()
		return newer != "", slices.ContainsFunc(computers.View().Computers, func(c store.ComputerNow) bool {
			return c.State == store.ComputerOutdated && update.Newer(c.Version, updates.Current)
		})
	}
	for {
		changed := computers.Changed()
		if main, helping := ahead(); (main || helping) && time.Since(last) > again {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * trial): // that one may still go back to its old version
			}
			if main, helping = ahead(); main {
				updates.Install()
			} else if helping {
				updates.Check(ctx)
			}
			if main || helping {
				last = time.Now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(again):
		}
	}
}
