// Package secret hides passwords and keys in what the app writes down.
package secret

import (
	"regexp"
	"strings"
)

var (
	value = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)|(\\[nrt]|\b)(?:(?:gh[pousr]_|github_pat_|sk-|glpat-|xox[baprs]-)[A-Za-z0-9_-]{16,}|(?:AKIA|ASIA)[A-Z0-9]{16}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`)
	given = regexp.MustCompile(`(?i)((?:(?:api|access|private|secret|encryption)[ _-]?key|token|secret|password|passphrase|passcode|(?:access|verification|one-time|login|recovery) code)["']?\s*(?:[:=]|\bis\b|\bwas\b)\s*|\bBearer\s+)(\S*[0-9]\S*)`)
	inURL = regexp.MustCompile(`(://[^/\s:@"]*:)[^/\s@"]+@`)
)

// Keys hides what can only be a key or a password by its own form, also in
// JSON, where a line break before it is written as \n.
func Keys(text []byte) []byte {
	return inURL.ReplaceAll(value.ReplaceAll(text, []byte("${1}[hidden]")), []byte("${1}[hidden]@"))
}

// Hide also hides what a person's words call a password or a key. The rest of
// the text stays as written.
func Hide(text string) string {
	return given.ReplaceAllStringFunc(string(Keys([]byte(text))), func(match string) string {
		parts := given.FindStringSubmatch(match)
		value := strings.TrimRight(parts[2], `.,;:!?)"'`)
		if len(value) < 6 {
			return match
		}
		return parts[1] + "[hidden]" + strings.TrimPrefix(parts[2], value)
	})
}
