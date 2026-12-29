package workspace

import "strings"

// Reason is what Git said about a command that failed, in one sentence.
func Reason(err error) string {
	text := err.Error()
	if _, detail, ok := strings.Cut(text, ": exit status "); ok {
		if _, rest, ok := strings.Cut(detail, ": "); ok && strings.TrimSpace(rest) != "" {
			text = rest
		}
	}
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.TrimSuffix(line, ".") + "."
}
