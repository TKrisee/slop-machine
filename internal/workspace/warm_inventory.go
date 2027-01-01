package workspace

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// WarmDirectoryCandidates lists the folders Git ignores in the project, so
// the Lead can pick build caches to copy into worker copies. The ones nearest to
// the top come first: many small ones deep in one folder mustn't push a
// program's whole cache off the list. It ends with how many more there are.
func (m *Manager) WarmDirectoryCandidates(ctx context.Context, project Project) []string {
	if m == nil || project.Folder == "" {
		return nil
	}
	out, err := m.git(ctx, project.Folder, nil, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil
	}
	var paths []string
	for _, entry := range splitNUL(out) {
		if dir, ok := strings.CutSuffix(entry, "/"); ok && dir != FinishedFolder {
			paths = append(paths, dir)
		}
	}
	slices.SortStableFunc(paths, func(a, b string) int { return strings.Count(a, "/") - strings.Count(b, "/") })
	if more := len(paths) - 10; more > 0 {
		paths = append(paths[:10], fmt.Sprintf("(%d more ignored folders, deeper in the project)", more))
	}
	return paths
}
