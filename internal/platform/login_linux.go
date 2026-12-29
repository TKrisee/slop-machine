package platform

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/emersion/go-autostart"
)

// desktops are where a desktop that somebody can log in to has its entry.
var desktops = []string{"/usr/share/xsessions", "/usr/share/wayland-sessions"}

func newLoginItem(name string, argv []string) loginItem {
	return linuxLogin{&autostart.App{Name: name, DisplayName: "Slop Machine", Exec: argv}}
}

// linuxLogin is the desktop's autostart entry, or where there is no desktop a
// service of the account's own systemd, which then runs from the computer's
// start on ("lingering") and not only while somebody is logged in.
type linuxLogin struct{ *autostart.App }

// unit is the service's file, and the link by which it starts.
func (l linuxLogin) unit() (file, link string) {
	config, _ := os.UserConfigDir()
	folder := filepath.Join(config, "systemd", "user")
	return filepath.Join(folder, l.Name+".service"), filepath.Join(folder, "default.target.wants", l.Name+".service")
}

func (l linuxLogin) IsEnabled() bool {
	file, _ := l.unit()
	_, err := os.Stat(file)
	return err == nil || l.App.IsEnabled()
}

func (l linuxLogin) Enable() error {
	for _, folder := range desktops {
		if entries, _ := os.ReadDir(folder); len(entries) != 0 {
			return errors.Join(l.Disable(), l.App.Enable()) // no service from before the desktop
		}
	}
	on, _ := exec.Command("loginctl", "show-user", strconv.Itoa(os.Getuid()), "--property=Linger", "--value").Output()
	if strings.TrimSpace(string(on)) != "yes" {
		if out, err := exec.Command("loginctl", "enable-linger", "--no-ask-password").CombinedOutput(); err != nil {
			return fmt.Errorf("start with the computer: %w: %s", err, out)
		}
	}
	file, link := l.unit()
	var command strings.Builder
	for _, argument := range l.Exec {
		command.WriteString(" " + strings.ReplaceAll(strconv.Quote(argument), "%", "%%"))
	}
	home, _ := os.UserHomeDir()
	logs := cmp.Or(os.Getenv("XDG_STATE_HOME"), filepath.Join(home, ".local", "state")) // as in packaging/linux/open
	if err := errors.Join(os.MkdirAll(logs, 0o700), os.MkdirAll(filepath.Dir(link), 0o700)); err != nil {
		return err
	}
	// KillMode, because after an update the new version, which the old one has
	// started, goes on without it.
	service := "[Unit]\nDescription=Slop Machine\n\n[Service]\nExecStart=" + command.String()[1:] + "\nStandardOutput=append:" + logs + "/slop-machine.log\nStandardError=inherit\nKillMode=process\n\n[Install]\nWantedBy=default.target\n"
	if err := os.WriteFile(file, []byte(service), 0o600); err != nil {
		return err
	}
	if err := os.Symlink(file, link); !os.IsExist(err) {
		return err
	}
	return nil
}

// Disable leaves the lingering on: without it the app would end with the
// operator's last SSH session, when systemd has started it.
func (l linuxLogin) Disable() error {
	file, link := l.unit()
	for _, path := range []string{link, file} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if l.App.IsEnabled() {
		return l.App.Disable()
	}
	return nil
}
