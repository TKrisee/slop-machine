package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Someone who never set up Git can start a project too.
func TestAProjectNeedsNoGitNameOrAddress(t *testing.T) {
	m, root := testManager(t)
	for name, value := range map[string]string{"GIT_CONFIG_GLOBAL": filepath.Join(root, "none"), "GIT_CONFIG_NOSYSTEM": "1", "EMAIL": "",
		"GIT_AUTHOR_NAME": "", "GIT_AUTHOR_EMAIL": "", "GIT_COMMITTER_NAME": "", "GIT_COMMITTER_EMAIL": ""} {
		t.Setenv(name, value)
		if value == "" {
			os.Unsetenv(name)
		}
	}
	project, err := m.Create(t.Context(), filepath.Join(root, "project"))
	if err != nil {
		t.Fatal(err)
	}
	if by, err := m.line(t.Context(), project.Folder, "log", "-1", "--format=%ae"); err != nil || by != "slop-machine@localhost" {
		t.Fatalf("%q %v", by, err)
	}
	// Once Git knows a name, that is the one.
	for _, args := range [][]string{{"config", "user.name", "Ann"}, {"commit", "--allow-empty", "-m", "Second"}} {
		if _, err := m.line(t.Context(), project.Folder, args...); err != nil {
			t.Fatal(err)
		}
	}
	if by, err := m.line(t.Context(), project.Folder, "log", "-2", "--format=%an"); err != nil || !strings.HasPrefix(by, "Ann\n") || strings.TrimSpace(by) == "Ann" {
		t.Fatalf("%q %v", by, err)
	}
}

// What a failed start leaves behind would stand in the way of the next one.
func TestAFailedCreateLeavesNoFolder(t *testing.T) {
	m, root := testManager(t)
	t.Setenv("GIT_COMMITTER_DATE", "no date")
	folder := filepath.Join(root, "project")
	if _, err := m.Create(t.Context(), folder); err == nil {
		t.Fatal("Git took a broken date")
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("the folder stayed: %v", err)
	}
}
