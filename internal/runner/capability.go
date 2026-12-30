package runner

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// The floors are the first releases with every flag and stream field the
// runner uses.
const (
	MinimumCodexVersion  = "0.177.1"
	MinimumClaudeVersion = "2.1.353"
)

var (
	codexVersion  = regexp.MustCompile(`^codex-cli ([0-9]+\.[0-9]+\.[0-9]+)$`)
	claudeVersion = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+) \(Claude Code\)$`)
)

// ProviderVersionError is a CLI whose version is too old or can't be read.
type ProviderVersionError struct {
	Provider, Minimum, Version string
}

func (e *ProviderVersionError) Error() string {
	version, update := e.Version+" is too old", "claude update"
	if e.Version == "" {
		version = "doesn’t say its version"
	}
	if e.Provider == "Codex" {
		update = "codex update"
	}
	return fmt.Sprintf("%s %s. Slop Machine needs %s or newer. Update it with `%s`, or the way you installed it. %s", e.Provider, version, e.Minimum, update, Noticed)
}

// Noticed says how long a change to a CLI takes to be seen. The app only looks
// in the PATH that it was opened with.
const Noticed = "Slop Machine sees it within a minute. If it doesn’t, press Stop in Settings, under App & storage, and open Slop Machine again."

// HowToInstall is for an operator without the CLI: the way that its maker
// recommends, which needs neither npm nor an administrator.
func HowToInstall(name string) string {
	command, where := map[string]string{"codex": "curl -fsSL https://chatgpt.com/codex/install.sh | sh", "claude": "curl -fsSL https://claude.ai/install.sh | bash"}[name], "a terminal"
	if runtime.GOOS == "windows" {
		command, where = map[string]string{"codex": "irm https://chatgpt.com/codex/install.ps1 | iex", "claude": "irm https://claude.ai/install.ps1 | iex"}[name], "PowerShell"
	}
	return fmt.Sprintf("Install it with `%s` in %s, then sign in with `%s`. %s", command, where, SignIn[name], Noticed)
}

// SignIn is how to sign in to each CLI.
var SignIn = map[string]string{"codex": "codex login", "claude": "claude auth login"}

// SandboxLacks says which packages the sandbox of a CLI on Linux lacks, and how
// to install them. Claude Code's needs both; Codex uses bubblewrap.
func SandboxLacks(name string) string {
	has := func(program string) bool { _, err := exec.LookPath(program); return err == nil }
	var missing []string
	if !has("bwrap") {
		missing = append(missing, "bubblewrap")
	}
	if name == "claude" && !has("socat") {
		missing = append(missing, "socat")
	}
	if len(missing) == 0 {
		return ""
	}
	how := "Install that with your system’s package manager."
	switch packages := strings.Join(missing, " "); {
	case has("apt"):
		how = "Type `sudo apt install " + packages + "` in a terminal."
	case has("pacman"):
		how = "Type `sudo pacman -S --needed " + packages + "` in a terminal."
	}
	return "Its sandbox needs " + strings.Join(missing, " and ") + ", missing on this computer. " + how
}

// probeCLI fills in config's defaults, finds the CLI and checks the version
// it reports against minimum. It returns the CLI's absolute path, since
// turns may run in another folder, and the reported version.
func probeCLI(ctx context.Context, config *Config, provider, executable string, pattern *regexp.Regexp, minimum string) (string, string, error) {
	if config.Executable == "" {
		config.Executable = executable
	}
	if config.RequestTimeout <= 0 {
		config.RequestTimeout = 15 * time.Second
	}
	if config.StallTimeout <= 0 {
		config.StallTimeout = defaultStallTimeout
	}
	path, err := exec.LookPath(config.Executable)
	if err != nil {
		return "", "", err
	}
	// The path stays a symlink if it is one: the CLIs update themselves by
	// pointing it at the new version.
	if path, err = filepath.Abs(path); err != nil {
		return "", "", err
	}
	probe, cancel := context.WithTimeout(ctx, config.RequestTimeout)
	defer cancel()
	output, err := exec.CommandContext(probe, path, "--version").Output()
	if err != nil {
		return "", "", fmt.Errorf("read %s version: %w", provider, err)
	}
	reported := strings.TrimSpace(string(output))
	parts := pattern.FindStringSubmatch(reported)
	if len(parts) != 2 || semver.Compare("v"+parts[1], "v"+minimum) < 0 {
		version := ""
		if len(parts) == 2 && len(reported) <= 64 {
			version = parts[1]
		}
		return "", "", &ProviderVersionError{provider, minimum, version}
	}
	return path, reported, nil
}
