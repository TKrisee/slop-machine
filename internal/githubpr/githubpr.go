// Package githubpr opens, reads and merges the app's pull requests with the
// gh CLI, and reads the checks of a commit. gh runs with GH_TOKEN set to the
// app's GitHub App token, which no agent ever sees.
package githubpr

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/debug"
)

var (
	// ErrUnavailable: there is no gh or no GitHub sign-in.
	ErrUnavailable = errors.New("GitHub pull requests are unavailable")
	ErrNoProgram   = fmt.Errorf("%w: GitHub's program gh isn't installed", ErrUnavailable)
	ErrSignedOut   = fmt.Errorf("%w: the app isn't signed in to GitHub", ErrUnavailable)
	// ErrRefused: gh ran and failed.
	ErrRefused = errors.New("GitHub could not perform the pull request operation")
	// ErrNotAllowed: the sign-in lacks a permission, or can't reach the repository.
	ErrNotAllowed = fmt.Errorf("%w: a permission is missing", ErrRefused)
)

type Repository struct{ Owner, Name string }

type Request struct {
	Repository              Repository
	Base, Head, Title, Body string
}

type PullRequest struct {
	Number int
	URL    string
	// State is GitHub's: OPEN, CLOSED or MERGED.
	State string
}

type Service interface {
	// Ensure opens a pull request, or finds the open one the head branch has.
	Ensure(context.Context, Request) (PullRequest, error)
	// Checks is GitHub's own summary of the checks on one commit.
	Checks(ctx context.Context, repo Repository, commit string) (Checks, error)
	// Merge merges the pull request at exactly head, or says why GitHub's
	// rules don't allow it yet.
	Merge(ctx context.Context, repo Repository, pr PullRequest, head string) error
	// Feedback is what reviewers said about the pull request, and the failed
	// checks of its commit. Without a pull request it is only those.
	Feedback(ctx context.Context, repo Repository, pr PullRequest, commit string) (string, error)
}

type Checks string

const (
	// ChecksNone: GitHub shows no checks. Its branch rules still decide
	// whether a merge is allowed.
	ChecksNone    Checks = "none"
	ChecksPassed  Checks = "passed"
	ChecksFailed  Checks = "failed"
	ChecksPending Checks = "pending"
)

type Client struct {
	gh    string
	token func(context.Context) (string, error)
}

// New finds gh on PATH. Without it every call returns ErrUnavailable. token
// gives "" when the operator has to sign in, and an error when it can't tell.
func New(token func(context.Context) (string, error)) *Client {
	gh, _ := exec.LookPath("gh")
	return &Client{gh: gh, token: token}
}

// run runs gh with the app's token.
func (c *Client) run(ctx context.Context, stdin string, args ...string) (out []byte, err error) {
	defer debug.Took("gh", "args", args)(&err)
	if c.gh == "" {
		return nil, ErrNoProgram
	}
	token, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, ErrSignedOut
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.gh, args...)
	// Later entries win, so the app's token and github.com replace any of the
	// operator's own.
	cmd.Env = append(os.Environ(), "GH_TOKEN="+token, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1")
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err = cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		refused := ErrRefused
		for _, said := range []string{"not accessible by integration", "does not have the correct permissions", "Could not resolve to a Repository"} {
			if strings.Contains(stderr.String(), said) {
				refused = ErrNotAllowed
			}
		}
		return nil, fmt.Errorf("%w: %s", refused, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// Version is the page of a version there, with what was released for it.
func (r Repository) Version(tag string) string {
	return "https://github.com/" + r.Owner + "/" + r.Name + "/releases/tag/" + url.PathEscape(tag)
}

func (r Repository) flag() string { return "--repo=" + r.Owner + "/" + r.Name }

// view reads fields of the pull request with that number or head branch.
func (c *Client) view(ctx context.Context, repo Repository, pr, fields string, out any) error {
	raw, err := c.run(ctx, "", "pr", "view", pr, repo.flag(), "--json="+fields)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (c *Client) Ensure(ctx context.Context, request Request) (PullRequest, error) {
	// gh refuses a second open pull request for a branch, so the first one is
	// found. A closed one is of earlier work on that branch.
	_, refused := c.run(ctx, request.Body, "pr", "create", request.Repository.flag(), "--head="+request.Head, "--base="+request.Base,
		"--title="+request.Title, "--body-file=-")
	var pr PullRequest
	err := c.view(ctx, request.Repository, request.Head, "number,url,state", &pr)
	if err != nil || refused != nil && pr.State != "OPEN" {
		return PullRequest{}, errors.Join(refused, err)
	}
	return pr, nil
}

// Merge writes the merge commit's text itself. GitHub would repeat the pull
// request's title there, which release tools read as one more change.
func (c *Client) Merge(ctx context.Context, repo Repository, pr PullRequest, head string) error {
	number := strconv.Itoa(pr.Number)
	_, err := c.run(ctx, "", "pr", "merge", number, repo.flag(), "--merge", "--match-head-commit="+head,
		"--subject=Merge pull request #"+number, "--body=")
	return err
}

const checksState = `query($owner:String!,$name:String!,$oid:GitObjectID!){repository(owner:$owner,name:$name){object(oid:$oid){...on Commit{statusCheckRollup{state}}}}}`

// query asks GitHub about one commit. pick is the part of the answer to return.
func (c *Client) query(ctx context.Context, query string, repo Repository, commit, pick string) ([]byte, error) {
	return c.run(ctx, "", "api", "graphql", "-f", "query="+query, "-f", "owner="+repo.Owner, "-f", "name="+repo.Name, "-f", "oid="+commit, "--jq", pick)
}

func (c *Client) Checks(ctx context.Context, repo Repository, commit string) (Checks, error) {
	out, err := c.query(ctx, checksState, repo, commit, `.data.repository.object | select(.) | .statusCheckRollup.state // "NONE"`)
	if err != nil {
		return "", err
	}
	switch strings.TrimSpace(string(out)) {
	case "NONE":
		return ChecksNone, nil
	case "SUCCESS":
		return ChecksPassed, nil
	case "FAILURE", "ERROR":
		return ChecksFailed, nil
	}
	return ChecksPending, nil
}

// failedChecks asks for what gh pr view has too. That also asks which workflow
// ran a check, which the app's sign-in may not read, and then gives nothing.
const failedChecks = `query($owner:String!,$name:String!,$oid:GitObjectID!){repository(owner:$owner,name:$name){object(oid:$oid){...on Commit{statusCheckRollup{contexts(first:100){nodes{` +
	`...on CheckRun{name conclusion annotations(first:50){nodes{annotationLevel path message}}} ...on StatusContext{context state description}}}}}}}}`

// Feedback returns GitHub's own reviews, comments and failed checks as plain
// text, the same as long as nobody adds any. Agents can't run gh, so this is
// how the Lead reads them. The checks are last, because a long text loses its start.
func (c *Client) Feedback(ctx context.Context, repo Repository, pr PullRequest, commit string) (string, error) {
	type author struct{ Login string }
	var view struct {
		Reviews []struct {
			Author      author
			State, Body string
		}
		Comments []struct {
			Author author
			Body   string
		}
	}
	var code []struct {
		User       author
		Path, Body string
		Line       int
	}
	if number := strconv.Itoa(pr.Number); pr.Number != 0 {
		if err := c.view(ctx, repo, number, "reviews,comments", &view); err != nil {
			return "", err
		}
		// gh pr view has no comments on code.
		raw, err := c.run(ctx, "", "api", "repos/"+repo.Owner+"/"+repo.Name+"/pulls/"+number+"/comments?per_page=100")
		if err != nil {
			return "", err
		}
		if err := json.Unmarshal(raw, &code); err != nil {
			return "", err
		}
	}
	raw, err := c.query(ctx, failedChecks, repo, commit, ".data.repository.object.statusCheckRollup.contexts.nodes // []")
	if err != nil {
		return "", err
	}
	// A check run, or a commit status with a context and a state instead.
	var checks []struct {
		Name, Conclusion, Context, State, Description string
		Annotations                                   struct {
			Nodes []struct{ AnnotationLevel, Path, Message string }
		}
	}
	if err := json.Unmarshal(raw, &checks); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, review := range view.Reviews {
		fmt.Fprintf(&b, "- review by %s (%s): %s\n", review.Author.Login, review.State, review.Body)
	}
	for _, comment := range code {
		fmt.Fprintf(&b, "- code comment by %s on %s line %d: %s\n", comment.User.Login, comment.Path, comment.Line, comment.Body)
	}
	for _, comment := range view.Comments {
		fmt.Fprintf(&b, "- comment by %s: %s\n", comment.Author.Login, comment.Body)
	}
	said := map[string]bool{} // several checks often fail for one reason
	for _, check := range checks {
		how := cmp.Or(check.Conclusion, check.State)
		if !slices.Contains([]string{"FAILURE", "ERROR", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE"}, how) {
			continue
		}
		fmt.Fprintf(&b, "- check %s: %s %s\n", cmp.Or(check.Name, check.Context), how, check.Description)
		left := 5 // of a linter's hundreds, the first show what is wrong
		for _, note := range check.Annotations.Nodes {
			if where := note.Path + note.Message; note.AnnotationLevel == "FAILURE" && !said[where] && left > 0 {
				said[where] = true
				left--
				text := []rune(strings.Join(strings.Fields(note.Message), " "))
				fmt.Fprintf(&b, "  - %s: %s\n", note.Path, string(text[:min(len(text), 300)]))
			}
		}
	}
	return b.String(), nil
}
