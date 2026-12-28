//go:build !windows

package shell

// CopyGitTools does nothing here: the system has the Unix tools.
func CopyGitTools(string) (string, error) { return "", nil }
