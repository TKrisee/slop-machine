package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/server"
)

const (
	launcherName = ".launcher.sock"
	// A second start leaves this file before it connects, with its build, and
	// the proof of its own link when it wants to show one instead of the
	// browser. Only a program that may write in the data folder can, so not a
	// worker's command behind the write fence.
	openRequestName = ".open-request"
)

func privateDataDirectory(directory string) (string, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return "", fmt.Errorf("create data directory: %w", err)
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(directory)
}

func listenLauncher(directory string) (*net.UnixListener, error) {
	path := filepath.Join(directory, launcherName)
	// Only the process holding the data-directory lock may remove a stale socket.
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("launcher path exists and is not a socket")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

// handingOver is the running app's reply to another build.
const handingOver = "handing over"

// build tells two versions of the app apart, and two places of one: the login
// entry must name the place the operator opens it from.
func build() string {
	version, commit := server.AppVersion()
	place, _ := os.Executable()
	return version + " " + commit + " " + place
}

// serveLauncher opens the app for each second start that asks: in the browser,
// or, when it brings a link's proof, by telling the page's address. The version
// the operator opens is the one that runs, so for another build this one
// quits. A start while this one is quitting, when ctx has ended, waits the
// same way. The reply is what open returns, handingOver or the error. It never
// holds the sign-in link: any program of the operator can connect.
func serveLauncher(ctx context.Context, listener *net.UnixListener, directory, own string, open func(proof string) (string, error), quit func()) {
	for {
		connection, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		reply, request := "", filepath.Join(directory, openRequestName)
		asked, err := os.ReadFile(request)
		other, proof, _ := strings.Cut(string(asked), "\n")
		if err = errors.Join(err, os.Remove(request)); err != nil {
			reply = "only a second start of Slop Machine can ask this"
		} else if other != own || ctx.Err() != nil {
			reply = handingOver
			quit()
		} else if reply, err = open(proof); err != nil {
			reply = err.Error()
		}
		_ = connection.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = fmt.Fprintln(connection, reply)
		_ = connection.Close()
	}
}

// errNoAnswer says the running app is still starting, or already quitting.
var errNoAnswer = errors.New("the running app doesn't answer")

// requestOpen asks the running app to open itself in the browser, or for the
// page's address when there is a proof. It waits longer than opening may
// take. It reports whether that app is another build, which then quits.
func requestOpen(ctx context.Context, directory, own, proof string) (address string, quits bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*platform.OpenTimeout)
	defer cancel()
	request := filepath.Join(directory, openRequestName)
	if err := os.WriteFile(request, []byte(own+"\n"+proof), 0600); err != nil {
		return "", false, err
	}
	defer os.Remove(request)
	connection, err := new(net.Dialer).DialContext(ctx, "unix", filepath.Join(directory, launcherName))
	if err != nil {
		return "", false, errNoAnswer
	}
	defer connection.Close()
	deadline, _ := ctx.Deadline()
	_ = connection.SetReadDeadline(deadline)
	reply, err := bufio.NewReader(io.LimitReader(connection, 1024)).ReadString('\n')
	if err != nil {
		return "", false, fmt.Errorf("read the running app's reply: %w", err)
	}
	reply = strings.TrimSuffix(reply, "\n")
	if reply == handingOver {
		return "", true, nil
	} else if reply == "" || strings.HasPrefix(reply, "http://") {
		return reply, false, nil
	}
	return "", false, errors.New(reply)
}

// linkText says how to open the page where the app doesn't open a browser.
// connection is SSH_CONNECTION, whose last two parts are this computer's
// address and port: the operator then sits at another computer, where the app's
// own port may belong to the one that runs there.
func linkText(link, account, connection string) string {
	page, err := url.Parse(link)
	if err != nil {
		return link
	}
	parts, how := strings.Fields(connection), "Slop Machine is running. Open"
	if len(parts) == 4 {
		port, _ := strconv.Atoi(page.Port())
		there := fmt.Sprintf("127.0.0.1:%d", port+1)
		how = fmt.Sprintf("Slop Machine is running. To open its page on the computer you sit at, run this there and leave it open:\nssh -o ExitOnForwardFailure=yes -p %s -L %s:%s %s@%s\nThen open", parts[3], there, page.Host, account, parts[2])
		page.Host = there
	}
	return how + " this link. It works once, for 2 minutes:\n" + page.String()
}

// takeOver has the running app open itself, or waits for the lock while that
// app quits: for this build, or because the operator pressed Quit. Its
// agents' programs end first. No lock and no error means the running app has
// opened, or told its page's address for this proof.
func takeOver(ctx context.Context, directory, own, proof string) (lock *os.File, address string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for asked := false; ; {
		if !asked {
			address, quits, err := requestOpen(ctx, directory, own, proof)
			if err == nil && !quits {
				return nil, address, nil
			}
			if err != nil && !errors.Is(err, errNoAnswer) {
				return nil, "", fmt.Errorf("Slop Machine is already running but could not open your browser: %w", err)
			}
			asked = quits
		}
		lock, err := lockDirectory(directory)
		if !errors.Is(err, errInstanceRunning) {
			return lock, "", err
		}
		select {
		case <-ctx.Done():
			return nil, "", fmt.Errorf("%w and did not quit", err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}
