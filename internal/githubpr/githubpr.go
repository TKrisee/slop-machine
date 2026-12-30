// Package githubpr brings finished work into a repository on GitHub through
// pull requests. It uses GitHub's MCP server with the app's own sign-in there,
// whose token no agent ever sees. That server can't sum up all checks of a
// commit, nor say what a failed one found, so for these it asks GitHub's API.
package githubpr

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	ErrSignedOut = errors.New("the app isn't signed in to GitHub")
	// ErrRefused: GitHub answered and said no.
	ErrRefused = errors.New("GitHub could not perform the pull request operation")
	// ErrNotAllowed: the sign-in lacks a permission, or can't reach the repository.
	ErrNotAllowed = fmt.Errorf("%w: a permission is missing", ErrRefused)
)

type Repository struct{ Owner, Name string }

var name = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,100}$`)

// At is the repository at a remote's address, such as github.com/owner/name,
// or false when that is on another host. SSH through the web's port has an
// address of its own there.
func At(address string) (Repository, bool) {
	place, here := strings.CutPrefix(strings.TrimPrefix(address, "ssh."), "github.com/")
	owner, repo, _ := strings.Cut(place, "/")
	return Repository{Owner: owner, Name: repo}, here && name.MatchString(owner) && name.MatchString(repo)
}

// Version is the page of a version there, with what was released for it.
func (r Repository) Version(tag string) string {
	return "https://github.com/" + r.Owner + "/" + r.Name + "/releases/tag/" + url.PathEscape(tag)
}

type Request struct {
	Repository              Repository
	Base, Head, Title, Body string
}

type PullRequest struct {
	Number int
	URL    string
}

type Service interface {
	// Find is the open pull request of the head branch, with number 0 when it has none.
	Find(ctx context.Context, repo Repository, base, head string) (PullRequest, error)
	Open(context.Context, Request) (PullRequest, error)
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
	server, graphql string
	token           func(context.Context) (string, error)
}

// New uses the MCP server at that address. token gives "" when the operator
// has to sign in, and an error when it can't tell.
func New(server string, token func(context.Context) (string, error)) *Client {
	return &Client{server: server, graphql: "https://api.github.com/graphql", token: token}
}

// bearer sends the app's token along.
type bearer string

func (token bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(token))
	return http.DefaultTransport.RoundTrip(r)
}

func (c *Client) signedIn(ctx context.Context) (*http.Client, error) {
	token, err := c.token(ctx)
	if err == nil && token == "" {
		err = ErrSignedOut
	}
	// The token goes nowhere else.
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &http.Client{Transport: bearer(token), CheckRedirect: stay}, err
}

// call has GitHub's MCP server run one of its tools.
func (c *Client) call(ctx context.Context, tool string, repo Repository, args map[string]any, out any) (err error) {
	defer debug.Took("github", "tool", tool, "repository", repo)(&err)
	web, err := c.signedIn(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "slop-machine", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: c.server, HTTPClient: web, DisableStandaloneSSE: true}, nil)
	if err != nil {
		return err
	}
	defer session.Close()
	args["owner"], args["repo"] = repo.Owner, repo.Name
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err
	}
	var said string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			said += text.Text
		}
	}
	if result.IsError {
		return refused(said)
	}
	return json.Unmarshal([]byte(said), out)
}

// barred is how GitHub answers about what the sign-in may not do, or a private
// repository that it can't see: the status of its API, or the words of its query.
var barred = regexp.MustCompile(`: 40[34] |not accessible by integration|Could not resolve to a Repository`)

func refused(said string) error {
	if barred.MatchString(said) {
		return fmt.Errorf("%w: %s", ErrNotAllowed, said)
	}
	return fmt.Errorf("%w: %s", ErrRefused, said)
}

func (c *Client) Find(ctx context.Context, repo Repository, base, head string) (PullRequest, error) {
	var open []struct {
		Number int
		URL    string `json:"html_url"`
	}
	// A closed one is of earlier work on that branch.
	err := c.call(ctx, "list_pull_requests", repo, map[string]any{"state": "open", "head": repo.Owner + ":" + head, "base": base}, &open)
	if err != nil || len(open) == 0 {
		return PullRequest{}, err
	}
	return PullRequest(open[0]), nil
}

func (c *Client) Open(ctx context.Context, request Request) (PullRequest, error) {
	var made struct { // the server's versions name it differently
		URL  string
		Page string `json:"html_url"`
	}
	if err := c.call(ctx, "create_pull_request", request.Repository, map[string]any{"head": request.Head, "base": request.Base,
		"title": request.Title, "body": request.Body}, &made); err != nil {
		return PullRequest{}, err
	}
	address := cmp.Or(made.Page, made.URL)
	number, err := strconv.Atoi(path.Base(address))
	return PullRequest{Number: number, URL: address}, err
}

// Merge writes the merge commit's text itself. GitHub would repeat the pull
// request's title there, which release tools read as one more change.
func (c *Client) Merge(ctx context.Context, repo Repository, pr PullRequest, head string) error {
	return c.call(ctx, "merge_pull_request", repo, map[string]any{"pullNumber": pr.Number, "merge_method": "merge", "expectedHeadSha": head,
		"commit_title": fmt.Sprintf("Merge pull request #%d", pr.Number), "commit_message": "Merged by Slop Machine."}, new(any))
}

const checksState = `query($owner:String!,$name:String!,$oid:GitObjectID!){repository(owner:$owner,name:$name){object(oid:$oid){...on Commit{statusCheckRollup{state}}}}}`

// failedChecks doesn't ask which workflow ran a check. The app's sign-in may
// not read that, and then gets nothing.
const failedChecks = `query($owner:String!,$name:String!,$oid:GitObjectID!){repository(owner:$owner,name:$name){object(oid:$oid){...on Commit{statusCheckRollup{contexts(first:100){nodes{` +
	`...on CheckRun{name conclusion annotations(first:50){nodes{annotationLevel path message}}} ...on StatusContext{context state description}}}}}}}}`

// commitChecks is GitHub's summary of the checks of a commit, nil when it has none.
type commitChecks struct {
	State    string
	Contexts struct {
		// A check run, or a commit status with a context and a state instead.
		Nodes []struct {
			Name, Conclusion, Context, State, Description string
			Annotations                                   struct {
				Nodes []struct{ AnnotationLevel, Path, Message string }
			}
		}
	}
}

// query asks GitHub about the checks of one commit. known says whether it has the commit.
func (c *Client) query(ctx context.Context, query string, repo Repository, commit string) (checks *commitChecks, known bool, err error) {
	defer debug.Took("github", "checks", commit, "repository", repo)(&err)
	web, err := c.signedIn(ctx)
	if err != nil {
		return nil, false, err
	}
	body, err := json.Marshal(map[string]any{"query": query, "variables": map[string]string{"owner": repo.Owner, "name": repo.Name, "oid": commit}})
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.graphql, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	response, err := web.Do(request)
	if err != nil {
		return nil, false, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, false, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, false, refused(response.Status + " " + string(raw))
	}
	var answer struct {
		Data struct {
			Repository struct {
				Object *struct{ StatusCheckRollup *commitChecks }
			}
		}
		Errors []struct{ Message string }
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, false, err
	}
	if len(answer.Errors) != 0 {
		return nil, false, refused(answer.Errors[0].Message)
	}
	if answer.Data.Repository.Object == nil {
		return nil, false, nil
	}
	return answer.Data.Repository.Object.StatusCheckRollup, true, nil
}

func (c *Client) Checks(ctx context.Context, repo Repository, commit string) (Checks, error) {
	checks, known, err := c.query(ctx, checksState, repo, commit)
	switch {
	case err != nil:
		return "", err
	case !known:
		return ChecksPending, nil
	case checks == nil:
		return ChecksNone, nil
	case checks.State == "SUCCESS":
		return ChecksPassed, nil
	case checks.State == "FAILURE" || checks.State == "ERROR":
		return ChecksFailed, nil
	}
	return ChecksPending, nil // also a required one that hasn't begun
}

// Feedback returns GitHub's own reviews, comments and failed checks as plain
// text, the same as long as nobody adds any. This is how the Lead reads them.
// The checks are last, because a long text loses its start.
func (c *Client) Feedback(ctx context.Context, repo Repository, pr PullRequest, commit string) (string, error) {
	type user struct{ Login string }
	var reviews []struct {
		User        user
		State, Body string
	}
	var code struct {
		Threads []struct {
			Comments []struct {
				Author, Path, Body string
				Line               int
			}
		} `json:"review_threads"`
	}
	var comments []struct {
		User user
		Body string
	}
	if pr.Number != 0 {
		for method, out := range map[string]any{"get_reviews": &reviews, "get_review_comments": &code, "get_comments": &comments} {
			if err := c.call(ctx, "pull_request_read", repo, map[string]any{"method": method, "pullNumber": pr.Number, "perPage": 100}, out); err != nil {
				return "", err
			}
		}
	}
	checks, _, err := c.query(ctx, failedChecks, repo, commit)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, review := range reviews {
		fmt.Fprintf(&b, "- review by %s (%s): %s\n", review.User.Login, review.State, review.Body)
	}
	for _, thread := range code.Threads {
		for _, comment := range thread.Comments {
			fmt.Fprintf(&b, "- code comment by %s on %s line %d: %s\n", comment.Author, comment.Path, comment.Line, comment.Body)
		}
	}
	for _, comment := range comments {
		fmt.Fprintf(&b, "- comment by %s: %s\n", comment.User.Login, comment.Body)
	}
	if checks == nil {
		return b.String(), nil
	}
	said := map[string]bool{} // several checks often fail for one reason
	for _, check := range checks.Contexts.Nodes {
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
