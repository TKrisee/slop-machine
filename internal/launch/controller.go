package launch

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
)

// Controller runs a delivered project the way the operator would by hand:
// the Lead names a file to open, or a start command with the local URL it
// serves, if it serves one. The command runs in the project folder with the operator's own
// environment; the chat opens the URL once it answers.
type Controller struct {
	mu      sync.Mutex
	running map[string]*localServer
	closed  bool
	open    func(context.Context, string) error
}

type localServer struct {
	address string
	ready   bool
	group   *platform.Group
	ended   chan struct{} // closed once it is out of running
}

func (s *localServer) stop() {
	_ = s.group.End()
	<-s.ended
}

// readyTimeout bounds how long a start command may take to answer its URL.
const readyTimeout = 2 * time.Minute

func New() *Controller {
	return &Controller{running: make(map[string]*localServer), open: platform.OpenWithSystem}
}

func (c *Controller) Launch(ctx context.Context, target store.LaunchTarget) (store.LaunchResult, error) {
	spec := target.Spec
	if spec == nil || !filepath.IsAbs(target.Folder) {
		return store.LaunchResult{}, errors.New("no recorded project launch")
	}
	switch spec.Kind {
	case "open":
		file, system := target.File()
		if _, err := os.Stat(file); err != nil {
			return store.LaunchResult{}, fmt.Errorf("launch file is missing: %w", err)
		}
		if system != "" {
			return store.LaunchResult{}, c.open(ctx, filepath.Dir(file))
		}
		if platform.ProgramFor(file) == "linux" { // the opener there starts no program
			return store.LaunchResult{}, show(filepath.Dir(file), file)
		}
		return store.LaunchResult{}, c.open(ctx, file)
	case "run":
		if spec.URL == "" {
			return store.LaunchResult{}, show(target.Folder, spec.Command...)
		}
		return c.run(ctx, target)
	default:
		return store.LaunchResult{}, errors.New("unsupported project launch kind")
	}
}

func (c *Controller) run(ctx context.Context, target store.LaunchTarget) (store.LaunchResult, error) {
	spec := target.Spec
	address, err := url.Parse(spec.URL)
	if err != nil || len(spec.Command) == 0 {
		return store.LaunchResult{}, errors.New("launch needs a start command and a URL")
	}
	ready := address
	if spec.Ready != "" {
		if reference, err := url.Parse(spec.Ready); err == nil {
			ready = address.ResolveReference(reference)
		}
	}
	cmd := exec.Command(spec.Command[0], spec.Command[1:]...)
	cmd.Dir = target.Folder
	// Servers that read HOST and PORT listen where the launch URL points.
	cmd.Env = append(os.Environ(), "HOST="+address.Hostname(), "PORT="+address.Port())
	group := platform.NewGroup(cmd)
	group.Own = true
	output := &platform.Tail{}
	cmd.Stdout, cmd.Stderr = output, output
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return store.LaunchResult{}, errors.New("project launcher is closed")
	}
	if current := c.running[target.ProjectID]; current != nil {
		c.mu.Unlock()
		if current.address == address.String() && current.ready {
			return store.LaunchResult{URL: current.address, Running: true}, nil
		}
		return store.LaunchResult{}, errors.New("stop the existing project launch before starting another")
	}
	if err := group.Start(); err != nil {
		c.mu.Unlock()
		return store.LaunchResult{}, fmt.Errorf("start %s: %w", spec.Command[0], err)
	}
	current := &localServer{address: address.String(), group: group, ended: make(chan struct{})}
	c.running[target.ProjectID] = current
	c.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		_ = group.End()
		c.mu.Lock()
		delete(c.running, target.ProjectID)
		c.mu.Unlock()
		close(current.ended)
	}()
	if err := waitReady(ctx, current.ended, ready.String()); err != nil {
		current.stop()
		if last := output.LastLine(); last != "" {
			err = fmt.Errorf("%w: %s", err, last)
		}
		return store.LaunchResult{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[target.ProjectID] != current {
		return store.LaunchResult{}, errors.New("the project stopped before its URL answered")
	}
	current.ready = true
	return store.LaunchResult{URL: current.address, Running: true}, nil
}

// show starts a program with a window of its own, such as a game. It isn't
// tracked: the operator closes the window.
func show(folder string, command ...string) error {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = folder
	group := platform.NewGroup(cmd)
	group.Own = true
	output := &platform.Tail{}
	cmd.Stdout, cmd.Stderr = output, output
	if err := group.Start(); err != nil {
		return fmt.Errorf("start %s: %w", command[0], err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		_ = group.End()
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%s ended at once: %w: %s", command[0], err, output.LastLine())
		}
	case <-time.After(2 * time.Second):
	}
	return nil
}

// waitReady waits until the URL answers any HTTP response.
func waitReady(ctx context.Context, done <-chan struct{}, address string) error {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	client := &http.Client{Timeout: time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return errors.New("the project did not answer on its URL")
		case <-done:
			return errors.New("the start command exited before its URL answered")
		case <-tick.C:
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
			if err != nil {
				return err
			}
			if response, err := client.Do(req); err == nil {
				_ = response.Body.Close()
				return nil
			}
		}
	}
}

func (c *Controller) Status(projectID string) store.LaunchResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	if current := c.running[projectID]; current != nil && current.ready {
		return store.LaunchResult{URL: current.address, Running: true}
	}
	return store.LaunchResult{}
}

func (c *Controller) Stop(projectID string) {
	c.mu.Lock()
	current := c.running[projectID]
	c.mu.Unlock()
	if current != nil {
		current.stop()
	}
}

func (c *Controller) Close() {
	c.mu.Lock()
	c.closed = true
	servers := slices.Collect(maps.Values(c.running))
	c.mu.Unlock()
	for _, current := range servers {
		current.stop()
	}
}
