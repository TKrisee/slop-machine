package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWithoutADesktopTheAppStartsWithTheComputer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)
	t.Setenv("PATH", home+":"+os.Getenv("PATH"))
	before := desktops
	t.Cleanup(func() { desktops = before })
	desktops = []string{filepath.Join(home, "none")}
	loginctl := func(says string) {
		if err := os.WriteFile(filepath.Join(home, "loginctl"), []byte("#!/bin/sh\necho \"$1\" >>'"+home+"/asked'\n"+says), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	item := newLoginItem("app", []string{"/opt/my apps/100%/slop-machine", "--data-dir", `/a "b"`})
	service := filepath.Join(home, "systemd", "user", "app.service")
	wanted := filepath.Join(home, "systemd", "user", "default.target.wants", "app.service")

	loginctl("[ $1 = show-user ] && echo no\n[ $1 != enable-linger ]")
	if err := item.Enable(); err == nil || item.IsEnabled() {
		t.Errorf("a system that refuses it was not noticed: %v", err)
	}
	loginctl("[ $1 = show-user ] && echo yes\n[ $1 != enable-linger ]")
	if err := item.Enable(); err != nil {
		t.Errorf("the administrator has allowed it already: %v", err)
	}
	if text, err := os.ReadFile(wanted); err != nil || !strings.Contains(string(text), `ExecStart="/opt/my apps/100%%/slop-machine" "--data-dir" "/a \"b\""`+"\n") {
		t.Errorf("%s %v", text, err)
	}
	gone := func() {
		t.Helper()
		for _, path := range []string{service, wanted} {
			if _, err := os.Lstat(path); err == nil {
				t.Errorf("%s stays", path)
			}
		}
	}
	if err := item.Disable(); err != nil || item.IsEnabled() {
		t.Errorf("still there: %v", err)
	}
	gone()

	if err := item.Enable(); err != nil {
		t.Fatal(err)
	}
	desktops = []string{filepath.Dir(wanted)} // one is installed later: any folder with an entry
	t.Cleanup(func() { _ = item.Disable() })  // that entry goes in the account's own folder
	if err := item.Enable(); err != nil || !item.IsEnabled() {
		t.Errorf("not started by the desktop: %v", err)
	}
	gone()
}
