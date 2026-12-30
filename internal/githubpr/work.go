package githubpr

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Work is finished work on its way into a branch of a repository on GitHub.
type Work struct {
	Repository Repository
	Base, Head string // the branch it goes into, and the app's own
	Commit     string
	Pushed     string // the part of it that is on the app's branch already
	// Upload puts a commit on the app's branch, and reports whether it wasn't there yet.
	Upload func(commit string) (moved bool, err error)
	// Text is the title and the description of the pull request.
	Text func() (title, body string, err error)
	// Settle gives GitHub time to start the checks of what is new there. Its
	// error ends the work there, and so does that of Allowed, which the
	// operator can take back until the merge.
	Settle  func() error
	Allowed func() error
}

// Held is why the work isn't in its branch yet, in words for the chat.
type Held struct {
	Text string
	// Unreachable: the app's sign-in has no pull requests there. The
	// operator's Git may still reach it.
	Unreachable bool
	ForLead     bool          // an agent can fix it
	Passing     bool          // it may pass by itself
	Wait        time.Duration // nothing failed, look again after this
	Cause       error
}

func (h *Held) Error() string { return fmt.Sprintf("%s %v", h.Text, h.Cause) }
func (h *Held) Unwrap() error { return h.Cause }

const (
	checksLook  = time.Minute // while GitHub's checks still run
	settings    = "open the app's settings with the gear at the bottom left, then MCP servers, and "
	chooseRepos = "press Choose repos next to GitHub. There, add this project's repository, and accept new permissions if GitHub shows any."
	allow       = "To let it, " + settings + chooseRepos + " The app tries again when you come back to this page, and every ten minutes."
	noPulls     = " So it can't wait for GitHub's checks either. If you want both, " + settings
)

// unreachable tells apart the sign-in that can't open pull requests from GitHub
// that doesn't answer now.
func unreachable(repo Repository, err error) error {
	switch {
	case errors.Is(err, ErrSignedOut):
		return &Held{Text: "The app opens no pull requests on GitHub, because it isn't signed in there." + noPulls + "sign in to GitHub.", Unreachable: true, Cause: err}
	case errors.Is(err, ErrNotAllowed):
		return &Held{Text: fmt.Sprintf("GitHub doesn't let the app open pull requests in %s/%s.", repo.Owner, repo.Name) + noPulls + chooseRepos, Unreachable: true, Cause: err}
	}
	return &Held{Text: "The app couldn't open a pull request for the finished tasks on GitHub. It tries again by itself.", Passing: true, Cause: err}
}

// Bring merges the work, or the part of it that was uploaded before, through a
// pull request once GitHub's checks have passed, and returns the pull request's
// link. What keeps it from that is a Held.
func Bring(ctx context.Context, github Service, w Work) (link string, err error) {
	pr, err := github.Find(ctx, w.Repository, w.Base, w.Head)
	if err != nil {
		return "", unreachable(w.Repository, err)
	}
	// What was uploaded before is merged first, once its checks have passed:
	// work on top of it would start them again each time.
	checks := ChecksNone
	if w.Pushed != "" { // when they can't be read, the look below says why
		checks, _ = github.Checks(ctx, w.Repository, w.Pushed)
	}
	if checks == ChecksPending || checks == ChecksPassed {
		link, err := bring(ctx, github, w, &pr, w.Pushed)
		if held := (*Held)(nil); !errors.As(err, &held) || !held.ForLead {
			return link, err
		}
		// It doesn't go in as it is, such as when others changed the same.
		// The newest work has theirs in it.
	}
	return bring(ctx, github, w, &pr, w.Commit)
}

func bring(ctx context.Context, github Service, w Work, pr *PullRequest, commit string) (link string, err error) {
	moved, err := w.Upload(commit)
	if err != nil {
		return "", err
	}
	if pr.Number == 0 {
		title, body, err := w.Text()
		if err != nil {
			return "", err
		}
		if *pr, err = github.Open(ctx, Request{Repository: w.Repository, Base: w.Base, Head: w.Head, Title: title, Body: body}); err != nil {
			return "", unreachable(w.Repository, err)
		}
		moved = true // some checks start with the pull request
	}
	if moved {
		if err := w.Settle(); err != nil {
			return "", err
		}
	}
	at := fmt.Sprintf("[#%d](%s)", pr.Number, pr.URL)
	checks, err := github.Checks(ctx, w.Repository, commit)
	if errors.Is(err, ErrNotAllowed) {
		return "", &Held{Text: "GitHub doesn't let the app read the checks of pull request " + at + ", so it isn't merged yet. " + allow, Cause: err}
	} else if err != nil {
		return "", &Held{Text: "The app couldn't read GitHub's checks of pull request " + at + ", so it isn't merged yet. The app tries again by itself.", Passing: true, Cause: err}
	}
	switch checks {
	case ChecksPending:
		return "", &Held{Text: "GitHub still runs its checks on pull request " + at + ". The app merges it once they pass.", Wait: checksLook}
	case ChecksFailed:
		return "", refusal(ctx, github, w, pr, commit, "GitHub's checks failed on pull request "+at+", so the finished tasks in it aren't merged yet. The Lead looks at it.",
			fmt.Errorf("commit %.8s", commit)) // said again when a repair fails the same way
	}
	if err := w.Allowed(); err != nil {
		return "", err
	}
	if err := github.Merge(ctx, w.Repository, *pr, commit); errors.Is(err, ErrNotAllowed) {
		return "", &Held{Text: "GitHub doesn't let the app merge pull request " + at + ". " + allow, Cause: err}
	} else if err != nil {
		return "", refusal(ctx, github, w, pr, commit, "GitHub didn't merge pull request "+at+" yet. The app tries again by itself.", err)
	}
	return at, nil
}

// refusal gives the Lead what reviewers and checks said on GitHub.
func refusal(ctx context.Context, github Service, w Work, pr *PullRequest, commit, text string, cause error) error {
	if said, err := github.Feedback(ctx, w.Repository, *pr, commit); err == nil && said != "" {
		cause = errors.Join(errors.New(strings.TrimSpace(said)), cause) // a long text loses its start
	}
	return &Held{Text: text, ForLead: true, Cause: cause}
}
