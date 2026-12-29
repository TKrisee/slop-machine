package store

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// pathStart is where a whole path can begin in a message: at the start of a
// line, or after a space, a quote or a bracket.
var pathStart = regexp.MustCompile("(?:^|[\\s\"'`(\\[<“„«])(~?/|[A-Za-z]:[\\\\/]|\\\\\\\\)")

// longestPath is how far a path in a message can reach, in bytes.
const longestPath = 1024

// writtenFiles are the files whose whole path the operator wrote in a message.
// They come with it like those that were sent, however large, and stay where
// they are. The agents have a project's own files in their copies.
func (s *Store) writtenFiles(ctx context.Context, text string) (files []Attachment, err error) {
	var folders []string
	for line := range strings.Lines(text) {
		end := 0
		for _, at := range pathStart.FindAllStringSubmatchIndex(line, -1) {
			if at[2] < end || len(files) == MaxAttachments {
				continue
			}
			path, info, length := fileAt(line[at[2]:min(len(line), at[2]+longestPath)])
			if path == "" {
				continue
			}
			end = at[2] + length
			if folders == nil {
				if folders, err = queryAll(ctx, s.db, scanValue[string], "SELECT folder FROM projects UNION SELECT path FROM project_folders"); err != nil {
					return nil, err
				}
			}
			if slices.ContainsFunc(folders, func(folder string) bool { return platform.Inside(folder, path) }) {
				continue
			}
			// Reading its beginning at once also has the system ask for a protected
			// folder while the operator is there.
			head, err := beginning(path)
			if err != nil {
				continue // no agent could read it either
			}
			file := Attachment{Name: filepath.Base(path), Path: path, Size: int(info.Size())}
			file.MIME, file.Kind = AttachmentType(path, head)
			files = append(files, file)
		}
	}
	return files, nil
}

// fileAt is the file whose path a text begins with, and how long that is there.
// Names can have spaces, so what is there decides where a path ends, but never
// in the middle of a word or before an ending.
func fileAt(text string) (path string, info os.FileInfo, length int) {
	goesOn := func(rest string) bool {
		next, _ := utf8.DecodeRuneInString(strings.TrimPrefix(rest, "."))
		return unicode.IsLetter(next) || unicode.IsDigit(next)
	}
	for end := len(text); end > 0; {
		last, size := utf8.DecodeLastRuneInString(text[:end])
		if last != '.' && !unicode.IsSpace(last) && !(goesOn(string(last)) && goesOn(text[end:])) {
			if path, err := AbsoluteFolder(text[:end]); err == nil {
				if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
					return path, info, end
				}
			}
		}
		end -= size
	}
	return "", nil, 0
}

// beginning is what AttachmentType needs of a file.
func beginning(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, 512))
}

// WrittenPaths are the files that the operator wrote about in a project's chat.
func (s *Store) WrittenPaths(ctx context.Context, projectID string) ([]string, error) {
	return queryAll(ctx, s.db, scanValue[string], `
SELECT DISTINCT a.name FROM attachments a JOIN messages m ON m.id=a.message_id JOIN channels c ON c.id=a.channel_id
WHERE c.project_id=? AND NOT m.deleted AND (a.name LIKE '/%' OR a.name LIKE '_:%' OR a.name LIKE '\\%')`, projectID)
}
