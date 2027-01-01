package platform

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

const groupEnv, childEnv = "PLATFORM_TEST_GROUP", "PLATFORM_TEST_CHILD_FOLDER"

// The test binary is also the command: the leader leaves a child running
// that holds the leader's output open, and the terminal waits for its child, which
// runs in another folder.
func TestMain(m *testing.M) {
	switch as := os.Getenv(groupEnv); as {
	case "leader", "terminal":
		child := exec.Command(os.Args[0], os.Args[1:]...)
		if as == "terminal" {
			child.Dir = os.Getenv(childEnv)
		}
		child.Env = append(os.Environ(), groupEnv+"=child")
		child.Stdout = os.Stdout
		if child.Start() != nil {
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString("ready\n")
		if as == "terminal" {
			_ = child.Wait()
		}
		os.Exit(0)
	case "spinner": // keeps a quarter of the processor busy: other tests run beside this one
		_, _ = os.Stdout.WriteString("ready\n")
		for range max(1, runtime.NumCPU()/4) {
			go func() {
				for {
				}
			}()
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "child":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// start runs the test binary as that command in the folder, until it is ready.
func start(t *testing.T, as, folder string, args ...string) (*Group, *bufio.Reader) {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path, args...)
	cmd.Dir, cmd.Env = folder, append(os.Environ(), groupEnv+"="+as)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { read.Close() })
	cmd.Stdout = write
	group := NewGroup(cmd)
	err = group.Start()
	_ = write.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = group.End(), cmd.Wait() })
	out := bufio.NewReader(read)
	if line, err := out.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("start: %q %v", line, err)
	}
	return group, out
}

// leave has a command in the folder leave a child running, and returns the
// command's group and a function that waits until the child has ended.
func leave(t *testing.T, folder string, args ...string) (group *Group, ended func()) {
	t.Helper()
	group, out := start(t, "leader", folder, args...)
	if err := group.Cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	return group, func() {
		t.Helper()
		ended := make(chan error, 1)
		go func() { _, err := out.ReadByte(); ended <- err }()
		select {
		case err := <-ended:
			if err != io.EOF {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the child still runs")
		}
	}
}

func TestEndingAGroupEndsWhatTheCommandLeftRunning(t *testing.T) {
	group, ended := leave(t, "")
	if err := group.End(); err != nil {
		t.Fatal(err)
	}
	ended()
}

func TestProgramsLeftInAFolderEnd(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "Játék ő")
	inside, beside := filepath.Join(folder, "web"), folder+" 2"
	if err := errors.Join(os.MkdirAll(inside, 0o700), os.Mkdir(beside, 0o700)); err != nil {
		t.Fatal(err)
	}
	_, server := leave(t, inside)
	_, game := leave(t, "", "--level="+filepath.Join(folder, "level.json"))
	_, other := leave(t, beside, beside)
	t.Setenv(childEnv, inside)
	start(t, "terminal", "") // of the operator's, or an agent at work

	if names := EndPrograms(t.Context(), folder); len(names) != 2 {
		t.Errorf("ended %q", names)
	}
	server()
	game()
	if names := EndPrograms(t.Context(), beside); len(names) != 1 {
		t.Errorf("ended %q beside it", names)
	}
	other()
}

// What the operator started themselves doesn't count, nor does what has ended count twice.
func TestWhatTheProgramsUseOfTheProcessorAddsUp(t *testing.T) {
	lately := func() time.Duration {
		before := AgentsUsed()
		time.Sleep(600 * time.Millisecond)
		return AgentsUsed() - before
	}
	group, _ := start(t, "spinner", t.TempDir())
	if got := lately(); got < 50*time.Millisecond {
		t.Errorf("a busy program used %v", got)
	}
	if err := group.End(); err != nil {
		t.Fatal(err)
	}
	_ = group.Cmd.Wait()
	own := exec.Command(os.Args[0])
	own.Env = append(os.Environ(), groupEnv+"=spinner")
	mine := NewGroup(own)
	mine.Own = true
	if err := mine.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = mine.End(), own.Wait() })
	_ = AgentsUsed()
	if got := lately(); got > 50*time.Millisecond {
		t.Errorf("the operator's own program counts with %v", got)
	}
}
