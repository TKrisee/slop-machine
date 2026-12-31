package workspace

import (
	"context"
	"fmt"
	"strings"
)

// A version of the project is a tag on its remote, as people set one by hand. A
// release process that a repository has can start with it, on any host.

// Versions is what is online of a project, and what a new version would have.
type Versions struct {
	Publication
	Tags []string // the highest version first, and v1.2.0 before v1.2.0-rc.1
	News []Commit // online since that one
	Left []Commit // finished work that isn't online yet
}

// Versions looks at the remote now.
func (m *Manager) Versions(ctx context.Context, p Project) (Versions, error) {
	pub, err := m.fetchUpstream(ctx, p)
	if err != nil {
		return Versions{}, err
	}
	now, at := Versions{Publication: pub}, map[string]string{}
	out, err := m.remote(ctx, p.Folder, "-c", "versionsort.suffix=-", "ls-remote", "--tags", "--sort=-version:refname", pub.Remote)
	if err != nil {
		return now, fmt.Errorf("%w: cannot read the versions on the remote. %s", ErrPending, gitAccessHint)
	}
	for line := range strings.Lines(out) {
		object, ref, _ := strings.Cut(strings.TrimSpace(line), "\trefs/tags/")
		tag, commit := strings.CutSuffix(ref, "^{}") // of a tag with notes, on a line of its own
		if !strings.ContainsAny(tag, "0123456789") {
			continue // such as "latest"
		} else if !commit {
			now.Tags = append(now.Tags, tag)
		}
		if commit || at[tag] == "" {
			at[tag] = object
		}
	}
	if len(now.Tags) != 0 {
		now.News, _ = m.Missing(ctx, p, pub.Main, at[now.Tags[0]]) // it can be of another branch
	}
	tip, err := m.InternalTip(ctx, p)
	if err == nil {
		now.Left, err = m.Missing(ctx, p, tip, pub.Main)
	}
	return now, err
}

// MakeTag writes the tag of a version, with its notes, for a commit. No ref names it,
// so the operator's own tags stay as they are.
func (m *Manager) MakeTag(ctx context.Context, p Project, version, notes, commit string) (string, error) {
	who, err := m.line(ctx, p.Folder, "var", "GIT_COMMITTER_IDENT")
	if err != nil {
		return "", err
	}
	out, err := m.git(ctx, p.Folder, fmt.Appendf(nil, "object %s\ntype commit\ntag %s\ntagger %s\n\n%s\n", commit, version, who, strings.TrimSpace(notes)), "mktag")
	if err != nil {
		return "", fmt.Errorf("Git doesn't take %q as the name of a version: %w", version, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// PushTag puts a tag from MakeTag online, and only that. Commit is the version's then.
// Git refuses it when the remote has another one of that name.
func (m *Manager) PushTag(ctx context.Context, p Project, version, tag string) (Publication, error) {
	pub, err := m.upstream(ctx, p)
	if err != nil {
		return pub, err
	}
	if pub.Commit, err = m.resolve(ctx, p.Folder, tag); err == nil {
		_, err = m.push(ctx, pub, tag+":refs/tags/"+version)
	}
	return pub, err
}
