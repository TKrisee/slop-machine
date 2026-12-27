//go:build !windows

package shell

// LimitedTools is empty here: the system has the Unix tools.
func LimitedTools(string) (string, error) { return "", nil }
