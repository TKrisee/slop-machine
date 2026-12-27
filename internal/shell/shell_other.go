//go:build !windows

package shell

// CopyGitTools does nothing here: the system has the Unix tools.
func CopyGitTools(string) (from, to string, err error) { return "", "", nil }
