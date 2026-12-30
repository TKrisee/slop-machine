package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Finished work goes into the branch the operator's branch follows on the
// remote, its upstream, while the milestone is still being built. The app
// pushes the project's private branch, whose commits then stay as they are,
// and brings in what others put on the upstream. Git is the only record of
// what is there already.

const gitAccessHint = "Check your connection and access through your SSH agent or configured Git credential helper."

// Publication is one repository's finished work on its way into its upstream:
// the project's, or that of the submodule at Path.
type Publication struct {
	Path, Remote string
	Address      string   // of the remote, as people write it; "" when it is a folder
	Branch       string   // the app's own branch there
	Upstream     string   // the remote branch it goes into
	Commit       string   // the finished work
	Main         string   // where the upstream is now
	Pushed       string   // the part of the work that is on the app's branch there, and not in the upstream yet
	Others       []string // what others put online: the upstream, and what they added to the app's branch
	New          []Commit // what the upstream doesn't have of the work
	In           bool     // it has all of it
	repo         Project
}

// plainAddress is a remote's host and path, without the sign-in that its address
// can have. A folder has none.
func plainAddress(raw string) string {
	if host, path, ok := strings.Cut(raw, ":"); ok && !strings.ContainsAny(host, "/\\") && !strings.HasPrefix(path, "//") {
		raw = "ssh://" + host + "/" + path // scp-like user@host:path
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return strings.ToLower(u.Hostname()) + "/" + strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
}

// upstream is the remote branch the checked-out branch follows, as
// `git push` and `git status` read it.
func (m *Manager) upstream(ctx context.Context, p Project) (Publication, error) {
	out, err := m.line(ctx, p.Folder, "for-each-ref", "--format=%(upstream:remotename)%00%(upstream:remoteref)", p.TargetRef)
	remote, ref, _ := strings.Cut(out, "\x00")
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	if err != nil || !ok || remote == "" || remote == "." {
		return Publication{}, fmt.Errorf("%w: the checked-out branch has no upstream branch on a remote", ErrPending)
	}
	pub := Publication{Remote: remote, Upstream: name, repo: p}
	address, err := m.line(ctx, p.Folder, "remote", "get-url", remote)
	pub.Address = plainAddress(address)
	return pub, err
}

// HasUpstream reports whether the checked-out branch is on a remote.
func (m *Manager) HasUpstream(ctx context.Context, p Project) bool {
	_, err := m.upstream(ctx, p)
	return err == nil
}

// remote runs a Git command that uses the network. One that hangs, as on a
// connection that has gone dead, ends in an error. A large upload that needs
// longer goes on where it was the next time.
func (m *Manager) remote(ctx context.Context, folder string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	return m.line(ctx, folder, args...)
}

// fetchUpstream reads where the upstream is now, with its commits. The
// operator's own refs stay as they are.
func (m *Manager) fetchUpstream(ctx context.Context, p Project) (Publication, error) {
	pub, err := m.upstream(ctx, p)
	if err != nil {
		return pub, err
	}
	pub.Main, err = m.fetch(ctx, pub, pub.Upstream)
	return pub, err
}

// fetch asks where the branch is and then gets what is missing here. Git's FETCH_HEAD
// can't say it: the operator's own fetch, or another of the app's, writes it too.
func (m *Manager) fetch(ctx context.Context, pub Publication, branch string) (string, error) {
	tip, err := m.online(ctx, pub, branch)
	if _, missing := m.resolve(ctx, pub.repo.Folder, tip); err == nil && missing != nil {
		_, err = m.remote(ctx, pub.repo.Folder, "fetch", "--quiet", "--no-write-fetch-head", "--no-tags", "--no-recurse-submodules", "--no-auto-maintenance", "--refmap=", pub.Remote, "refs/heads/"+branch)
	}
	if err != nil {
		return "", fmt.Errorf("%w: cannot read the branch %s on the remote. %s", ErrPending, branch, gitAccessHint)
	}
	return m.resolve(ctx, pub.repo.Folder, tip)
}

// seenRef holds where the upstream was when the app last told about it. It
// also lets the app say without the network what is in there.
func (p Project) seenRef() string { return "refs/agentchat/upstream/" + p.AttachmentID }

// Seen is where the upstream was when See was last called, "" before that.
func (m *Manager) Seen(ctx context.Context, p Project) string {
	commit, _ := m.resolve(ctx, p.Folder, p.seenRef())
	return commit
}

func (m *Manager) See(ctx context.Context, p Project, commit string) error {
	_, err := m.line(ctx, p.Folder, "update-ref", "--no-deref", p.seenRef(), commit)
	return err
}

// Upstream is where the project's upstream is now. Commits it records for
// submodules are fetched from each submodule's own upstream when missing.
func (m *Manager) Upstream(ctx context.Context, p Project) (Publication, error) {
	pub, err := m.fetchUpstream(ctx, p)
	if err == nil {
		err = m.fetchLinks(ctx, p, pub.Main)
	}
	return pub, err
}

func (m *Manager) fetchLinks(ctx context.Context, p Project, commit string) error {
	links, err := m.Links(ctx, p, commit)
	if err != nil {
		return err
	}
	for _, s := range p.Submodules {
		if _, err := m.resolve(ctx, s.Repository.Folder, links[s.Path]); err == nil {
			continue
		}
		if _, err := m.fetchUpstream(ctx, s.Repository); err != nil {
			return branchError(s.Path, err)
		}
	}
	return nil
}

// Publications says for the project, and before it for each submodule whose
// recorded commit its upstream doesn't record, how the work at tip compares
// with the upstream and the app's own branch online now: branch in the project,
// inModules in a submodule.
func (m *Manager) Publications(ctx context.Context, p Project, tip, branch, inModules string) ([]Publication, error) {
	own, err := m.Upstream(ctx, p)
	if err == nil {
		own.Branch = branch
		err = m.compare(ctx, p, &own, tip)
	}
	if err != nil || own.In || len(p.Submodules) == 0 {
		return []Publication{own}, err
	}
	links, there, err := m.LinkPair(ctx, p, tip, own.Main)
	if err != nil {
		return nil, err
	}
	var out []Publication
	for _, s := range p.Submodules {
		if links[s.Path] == there[s.Path] {
			continue
		}
		child, err := m.fetchUpstream(ctx, s.Repository)
		if err == nil {
			child.Branch = inModules
			err = m.compare(ctx, s.Repository, &child, links[s.Path])
		}
		if err != nil {
			return nil, branchError(s.Path, err)
		}
		child.Path = s.Path
		out = append(out, child)
	}
	return append(out, own), nil
}

func (m *Manager) compare(ctx context.Context, p Project, pub *Publication, work string) error {
	has := func(tip, commit string) bool { return m.isAncestor(ctx, pub.repo.Folder, commit, tip) }
	pub.Commit, pub.Others, pub.In = work, []string{pub.Main}, has(pub.Main, work)
	if pub.In {
		return nil
	}
	var err error
	if pub.New, err = m.Missing(ctx, p, work, pub.Main); err != nil {
		return err
	}
	there, err := m.online(ctx, *pub, pub.Branch)
	if err != nil || there == "" || there == work || has(pub.Main, there) {
		return err
	}
	if has(work, there) {
		pub.Pushed = there
		return nil
	}
	added, err := m.fetch(ctx, *pub, pub.Branch)
	if err == nil {
		err = m.fetchLinks(ctx, p, added)
	}
	if err != nil {
		return err
	}
	// GitHub runs no checks for a commit that one of its jobs made. It does
	// for a commit of the app's on top. That is also what lets the work go
	// there when it has the same changes already.
	if joined, err := m.Join(ctx, p, work, added); err == nil && (joined == work || joined == added) {
		if added, err = m.mergeCommit(ctx, pub.repo.Folder, joined+"^{tree}", work, added); err != nil {
			return err
		}
	}
	pub.Others = append(pub.Others, added)
	return nil
}

// online is where a branch on the remote is now, "" when there is none.
func (m *Manager) online(ctx context.Context, pub Publication, branch string) (string, error) {
	out, err := m.remote(ctx, pub.repo.Folder, "ls-remote", pub.Remote, "refs/heads/"+branch)
	there, _, _ := strings.Cut(out, "\t")
	return there, err
}

// ErrOvertaken: somebody else put more into the upstream meanwhile.
var ErrOvertaken = errors.New("the branch online has moved")

// Merge moves the upstream itself forward to the work. In a submodule others may
// have put something there that isn't in the work, so it is joined first.
func (m *Manager) Merge(ctx context.Context, pub Publication) error {
	joined, err := m.Join(ctx, pub.repo, pub.Commit, pub.Main)
	if err == nil && !m.isAncestor(ctx, pub.repo.Folder, pub.Main, joined) {
		// Only the merge itself is missing, such as the operator's own of what was finished before.
		joined, err = m.mergeCommit(ctx, pub.repo.Folder, joined+"^{tree}", joined, pub.Main)
	}
	if err != nil {
		return branchError(pub.Path, err)
	}
	moved, refused := m.push(ctx, pub, joined+":refs/heads/"+pub.Upstream)
	if refused == nil && !moved {
		return fmt.Errorf("%w: the branch %s doesn't show yet what is in it", ErrPending, pub.Upstream)
	}
	if refused != nil {
		if now, err := m.online(ctx, pub, pub.Upstream); err == nil && now != pub.Main {
			return ErrOvertaken
		}
	}
	return refused
}

// Push moves the branch on the remote forward to the work, and reports
// whether it wasn't there yet. Git refuses a branch of that name that has
// other commits.
func (m *Manager) Push(ctx context.Context, pub Publication) (bool, error) {
	return m.push(ctx, pub, pub.Commit+":refs/heads/"+pub.Branch)
}

func (m *Manager) push(ctx context.Context, pub Publication, ref string) (moved bool, err error) {
	out, err := m.remote(ctx, pub.repo.Folder, "push", "--porcelain", "--no-follow-tags", "--recurse-submodules=no", pub.Remote, ref)
	return !strings.Contains(out, "\n=\t"), branchError(pub.Path, err)
}

// Join brings what is on other, such as the upstream, into tip: nothing when
// tip has all of its files, other itself when that has all of tip, and
// otherwise a merge of the two. After a conflict, PrepareConflict and Resolve
// make the merged files, and JoinResolved the merge.
func (m *Manager) Join(ctx context.Context, p Project, tip, other string) (string, error) {
	switch {
	case m.isAncestor(ctx, p.Folder, other, tip):
		return tip, nil
	case m.isAncestor(ctx, p.Folder, tip, other):
		return other, nil
	}
	base, err := m.line(ctx, p.Folder, "merge-base", tip, other)
	if err != nil {
		return "", err
	}
	merged, err := m.Combine(ctx, p, tip, base, other, joinSubject)
	if err != nil || merged.Commit == tip {
		return tip, err
	}
	return m.JoinResolved(ctx, p, tip, other, merged.Commit)
}

const joinSubject = "Merge the newest work of others into this branch" // as Git words it, which linters of commit titles let pass

// JoinResolved makes merged, a commit on tip with the files of both, a merge
// of tip and other, in each submodule it changed as well, so that Git knows
// that other is in it.
func (m *Manager) JoinResolved(ctx context.Context, p Project, tip, other, merged string) (string, error) {
	files, err := m.line(ctx, p.Folder, "rev-parse", "--verify", merged+"^{tree}")
	if err != nil {
		return "", err
	}
	if len(p.Submodules) != 0 {
		var links [3]map[string]string
		for i, commit := range []string{tip, other, merged} {
			if links[i], err = m.Links(ctx, p, commit); err != nil {
				return "", err
			}
		}
		joined := map[string]string{}
		for _, s := range p.Submodules {
			ours, theirs, now := links[0][s.Path], links[1][s.Path], links[2][s.Path]
			if now == ours {
				continue
			}
			joined[s.Path] = theirs
			if !m.isAncestor(ctx, s.Repository.Folder, ours, theirs) {
				if joined[s.Path], err = m.mergeCommit(ctx, s.Repository.Folder, now+"^{tree}", ours, theirs); err != nil {
					return "", branchError(s.Path, err)
				}
			}
		}
		if files, err = m.treeWithLinks(ctx, p.Folder, merged, joined); err != nil {
			return "", err
		}
	}
	return m.mergeCommit(ctx, p.Folder, files, tip, other)
}

func (m *Manager) mergeCommit(ctx context.Context, folder, files, one, two string) (string, error) {
	return m.line(ctx, folder, "commit-tree", files, "-p", one, "-p", two, "-m", joinSubject)
}

// SameFiles reports whether two commits have the same files.
func (m *Manager) SameFiles(ctx context.Context, p Project, one, other string) bool {
	files, err := m.line(ctx, p.Folder, "rev-parse", "--verify", "--end-of-options", one+"^{tree}")
	same, sameErr := m.line(ctx, p.Folder, "rev-parse", "--verify", "--end-of-options", other+"^{tree}")
	return err == nil && sameErr == nil && files == same
}

// Contains reports whether the work on tip has the commit.
func (m *Manager) Contains(ctx context.Context, p Project, tip, commit string) bool {
	return m.isAncestor(ctx, p.Folder, commit, tip)
}

// Commit names one commit and its subject.
type Commit struct{ ID, Subject string }

// Titles are the first lines of commits. Of a part whose repository has no
// form for them, that is the part's title.
func Titles(commits []Commit) []string {
	titles := make([]string, len(commits))
	for i, commit := range commits {
		titles[i] = commit.Subject
		if rest, part := strings.CutPrefix(commit.Subject, "Part p-"); part {
			_, titles[i], _ = strings.Cut(rest, ": ")
		}
	}
	return titles
}

const listedAtMost = 20

// Listed is one line for each of the first commits, and how many more there are.
func Listed(commits []Commit) string {
	titles, more := Titles(commits), ""
	if len(titles) > listedAtMost {
		more = fmt.Sprintf("\n- and %d more", len(titles)-listedAtMost)
		titles = titles[:listedAtMost]
	}
	return "- " + strings.Join(titles, "\n- ") + more
}

// Missing lists the commits that lead to from and to none of have, oldest
// first, without merges.
func (m *Manager) Missing(ctx context.Context, p Project, from string, have ...string) ([]Commit, error) {
	out, err := m.git(ctx, p.Folder, nil, append(append([]string{"log", "-z", "--reverse", "--no-merges", "--format=%H %s", from, "--not"}, have...), "--")...)
	if err != nil {
		return nil, err
	}
	var commits []Commit
	for _, entry := range splitNUL(out) {
		id, subject, _ := strings.Cut(entry, " ")
		commits = append(commits, Commit{ID: id, Subject: subject})
	}
	return commits, nil
}

func branchError(path string, err error) error {
	if err == nil || path == "" || errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("submodule %q: %w", path, err)
}
