package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Windows can only kill a Git that is stopped, and that reports 1. Some
// commands answer with 1, such as a merge with a conflict, so what a stopped
// one reports must never be read as an answer.
func TestAStoppedGitGivesNoAnswer(t *testing.T) {
	if runtime.GOOS != "windows" {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n[ $1 = config ] && exit\ntrap 'exit 1' TERM\nwhile :; do sleep 0.1; done\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	ctx, stop := context.WithCancel(t.Context())
	time.AfterFunc(time.Second, stop)
	_, err := execGit(ctx, ".", gitRun{}, "-c", "alias.wait=!sleep 8", "wait")
	if !errors.Is(err, context.Canceled) || exitCode(err, 1) {
		t.Fatalf("a stopped Git answered: %v", err)
	}
}
