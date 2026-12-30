package githubpr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// gitHub answers as GitHub's MCP server and its API do, about one repository.
// It records the calls, without the repository when that is the right one.
type gitHub struct {
	mu     sync.Mutex
	calls  []string
	says   map[string]string // the answer of a tool or a pull_request_read method, or "checks" and "failed"
	refuse map[string]string // what it refuses, and with which words
}

func fakeGitHub(t *testing.T) (*Client, *gitHub) {
	t.Helper()
	g := &gitHub{refuse: map[string]string{}, says: map[string]string{
		"list_pull_requests": `[]`,
		"merge_pull_request": `{"sha":"abc","merged":true,"message":"Pull Request successfully merged"}`,
	}}
	server := mcp.NewServer(&mcp.Implementation{Name: "github-mcp-server", Version: "1"}, nil)
	for _, tool := range []string{"list_pull_requests", "create_pull_request", "merge_pull_request", "pull_request_read"} {
		server.AddTool(&mcp.Tool{Name: tool, InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			if err := json.Unmarshal(r.Params.Arguments, &args); err != nil {
				return nil, err
			}
			asked := tool
			if method, ok := args["method"].(string); ok {
				asked = method
			}
			said, ok := g.answer(asked, args)
			return &mcp.CallToolResult{IsError: !ok, Content: []mcp.Content{&mcp.TextContent{Text: said}}}, nil
		})
	}
	streamed := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Errorf("%s %s without the app's token", r.Method, r.URL)
		}
		if r.URL.Path != "/graphql" {
			streamed.ServeHTTP(w, r)
			return
		}
		var query struct {
			Query     string
			Variables map[string]any
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &query); err != nil {
			t.Error(err)
		}
		asked := "checks"
		if strings.Contains(query.Query, "annotations") {
			asked = "failed"
		}
		if strings.Contains(query.Query, "checkSuite") {
			t.Error("GitHub was asked for what the app may not read")
		}
		query.Variables["repo"] = query.Variables["name"]
		delete(query.Variables, "name")
		if said, ok := g.answer(asked, query.Variables); ok {
			fmt.Fprintf(w, `{"data":{"repository":%s}}`, said)
		} else {
			fmt.Fprintf(w, `{"data":{"repository":null},"errors":[{"type":"X","path":["repository"],"message":%q}]}`, said)
		}
	}))
	t.Cleanup(web.Close)
	client := New(web.URL+"/mcp/", func(context.Context) (string, error) { return "synthetic", nil })
	client.graphql = web.URL + "/graphql"
	return client, g
}

func (g *gitHub) answer(asked string, args map[string]any) (said string, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if args["owner"] == "fixture" && args["repo"] == "project" {
		delete(args, "owner")
		delete(args, "repo")
	}
	delete(args, "method")
	call := asked
	for _, name := range slices.Sorted(maps.Keys(args)) {
		call += fmt.Sprintf(" %s=%v", name, args[name])
	}
	g.calls = append(g.calls, call)
	if said, refused := g.refuse[asked]; refused {
		return said, false
	}
	return g.says[asked], true
}

func (g *gitHub) called(t *testing.T, want ...string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if !reflect.DeepEqual(g.calls, want) {
		t.Errorf("GitHub was asked\n%s\nwant\n%s", strings.Join(g.calls, "\n"), strings.Join(want, "\n"))
	}
	g.calls = nil
}

var (
	sha  = strings.Repeat("a", 40)
	repo = Repository{Owner: "fixture", Name: "project"}
	open = PullRequest{Number: 9, URL: "https://github.com/fixture/project/pull/9"}
)

func TestAtKnowsOnlyRepositoriesOnGitHub(t *testing.T) {
	for address, want := range map[string]bool{"github.com/fixture/project": true, "ssh.github.com/fixture/project": true, "git.example.com/fixture/project": false, "github.com/fixture": false, "github.com/a/b/c": false, "": false} {
		if at, ok := At(address); ok != want || ok && at != repo {
			t.Errorf("%s: %+v %t", address, at, ok)
		}
	}
}

func TestFindAndOpenAPullRequest(t *testing.T) {
	client, github := fakeGitHub(t)
	find := func(want PullRequest) {
		t.Helper()
		if pr, err := client.Find(t.Context(), repo, "main", "milestone/one"); err != nil || pr != want {
			t.Fatalf("found: %+v %v", pr, err)
		}
		github.called(t, "list_pull_requests base=main head=fixture:milestone/one state=open")
	}
	find(PullRequest{})
	for _, said := range []string{`{"html_url":"` + open.URL + `","id":"4711"}`, `{"id":"4711","url":"` + open.URL + `"}`} {
		github.says["create_pull_request"] = said
		if pr, err := client.Open(t.Context(), Request{Repository: repo, Base: "main", Head: "milestone/one", Title: "Fixture", Body: "Synthetic."}); err != nil || pr != open {
			t.Fatalf("opened: %+v %v", pr, err)
		}
		github.called(t, "create_pull_request base=main body=Synthetic. head=milestone/one title=Fixture")
	}
	github.says["list_pull_requests"] = `[{"number":9,"title":"Fixture","state":"open","html_url":"` + open.URL + `","user":{"login":"alice"}}]`
	find(open)
}

func TestWhyGitHubRefused(t *testing.T) {
	client, github := fakeGitHub(t)
	for said, barred := range map[string]bool{
		"failed to list pull requests: GET https://api.github.com/repos/fixture/project/pulls?state=open: 404 Not Found []":                  true,
		"failed to create pull request: POST https://api.github.com/repos/fixture/project/pulls: 403 Resource not accessible by integration": true,
		"failed to list pull requests: GitHub API rate limit exceeded. Retry after 4m0s.":                                                    false,
	} {
		github.refuse["list_pull_requests"] = said
		_, err := client.Find(t.Context(), repo, "main", "one")
		if !errors.Is(err, ErrRefused) || errors.Is(err, ErrNotAllowed) != barred || !strings.Contains(err.Error(), said) {
			t.Errorf("%s: %v", said, err)
		}
	}
	for said, barred := range map[string]bool{
		"Resource not accessible by integration":                                         true,
		"Could not resolve to a Repository with the name 'fixture/project'.":             true,
		"Something went wrong while executing your query on 2026-01-01T00:00:00Z. Sorry": false,
	} {
		github.refuse["checks"] = said
		if _, err := client.Checks(t.Context(), repo, sha); !errors.Is(err, ErrRefused) || errors.Is(err, ErrNotAllowed) != barred || !strings.Contains(err.Error(), said) {
			t.Errorf("%s: %v", said, err)
		}
	}
}

func TestMergeOnlyAtTheCheckedCommit(t *testing.T) {
	client, github := fakeGitHub(t)
	if err := client.Merge(t.Context(), repo, open, sha); err != nil {
		t.Fatal(err)
	}
	github.called(t, "merge_pull_request commit_message=Merged by Slop Machine. commit_title=Merge pull request #9 expectedHeadSha="+sha+" merge_method=merge pullNumber=9")
	github.refuse["merge_pull_request"] = `failed to merge pull request: PUT https://api.github.com/repos/fixture/project/pulls/9/merge: 405 Required status check "build" is expected. []`
	if err := client.Merge(t.Context(), repo, open, sha); !errors.Is(err, ErrRefused) || errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), `"build" is expected`) {
		t.Fatalf("refused merge: %v", err)
	}
}

func TestChecksReadGitHubsSummary(t *testing.T) {
	client, github := fakeGitHub(t)
	for said, want := range map[string]Checks{
		`{"object":null}`:                                       ChecksPending, // GitHub doesn't have the commit yet
		`{"object":{"statusCheckRollup":null}}`:                 ChecksNone,
		`{"object":{"statusCheckRollup":{"state":"SUCCESS"}}}`:  ChecksPassed,
		`{"object":{"statusCheckRollup":{"state":"FAILURE"}}}`:  ChecksFailed,
		`{"object":{"statusCheckRollup":{"state":"ERROR"}}}`:    ChecksFailed,
		`{"object":{"statusCheckRollup":{"state":"PENDING"}}}`:  ChecksPending,
		`{"object":{"statusCheckRollup":{"state":"EXPECTED"}}}`: ChecksPending, // a required one hasn't begun
	} {
		github.says["checks"] = said
		if got, err := client.Checks(t.Context(), repo, sha); err != nil || got != want {
			t.Errorf("%s: %s %v", said, got, err)
		}
		github.called(t, "checks oid="+sha)
	}
}

func TestFeedbackPassesReviewsCommentsAndFailedChecksAsText(t *testing.T) {
	client, github := fakeGitHub(t)
	github.says["failed"] = `{"object":{"statusCheckRollup":{"contexts":{"nodes":[
{"name":"build","conclusion":"FAILURE","annotations":{"nodes":[{"annotationLevel":"FAILURE","path":".github","message":"The package shop/cart\n could not be found."},{"annotationLevel":"WARNING","path":".github","message":"Old runner."},{"annotationLevel":"FAILURE","path":"go.mod","message":"` + strings.Repeat("long ", 100) + `end"}]}},
{"name":"build on Linux","conclusion":"FAILURE","annotations":{"nodes":[{"annotationLevel":"FAILURE","path":".github","message":"The package shop/cart\n could not be found."}]}},
{"name":"style","conclusion":"FAILURE","annotations":{"nodes":[{"annotationLevel":"FAILURE","path":"a.go","message":"Unused."},{"annotationLevel":"FAILURE","path":"b.go","message":"Unused."}]}},
{"name":"lint","conclusion":null,"annotations":{"nodes":[]}},
{"context":"preview","state":"ERROR","description":"The page didn't load"},
{"context":"coverage","state":"SUCCESS"}]}}}}`
	github.says["get_reviews"] = `[{"id":1,"state":"CHANGES_REQUESTED","body":"Please handle the empty wave.","html_url":"u","user":{"login":"alice"}}]`
	github.says["get_review_comments"] = `{"review_threads":[{"id":"T","is_resolved":false,"comments":[{"body":"Off by one.","path":"Assets/Scripts/Wave.cs","line":42,"author":"alice","html_url":"u"},{"body":"Outdated.","path":"old.cs","original_line":3,"author":"bob","html_url":"u"}],"total_count":2}],"totalCount":1,"pageInfo":{}}`
	github.says["get_comments"] = `[{"id":2,"body":"Coverage dropped by 2 %.","html_url":"u","user":{"login":"ci-helper"}}]`
	checks := "- check build: FAILURE \n  - .github: The package shop/cart could not be found.\n  - go.mod: " + strings.Repeat("long ", 60) +
		"\n- check build on Linux: FAILURE \n- check style: FAILURE \n  - a.go: Unused.\n  - b.go: Unused.\n- check preview: ERROR The page didn't load\n"
	want := `- review by alice (CHANGES_REQUESTED): Please handle the empty wave.
- code comment by alice on Assets/Scripts/Wave.cs line 42: Off by one.
- code comment by bob on old.cs line 0: Outdated.
- comment by ci-helper: Coverage dropped by 2 %.
` + checks // last, so that a long comment doesn't hide them
	if said, err := client.Feedback(t.Context(), repo, open, sha); err != nil || said != want {
		t.Fatalf("%v\n%s\nwant\n%s", err, said, want)
	}
	github.calls = nil
	if said, err := client.Feedback(t.Context(), repo, PullRequest{}, sha); err != nil || said != checks {
		t.Fatalf("without a pull request: %v\n%s", err, said)
	}
	github.called(t, "failed oid="+sha)
	github.says["failed"] = `{"object":{"statusCheckRollup":null}}`
	if said, err := client.Feedback(t.Context(), repo, PullRequest{}, sha); err != nil || said != "" {
		t.Fatalf("without checks: %v %q", err, said)
	}
}

func TestWithoutASignInNothingIsAsked(t *testing.T) {
	client, github := fakeGitHub(t)
	client.token = func(context.Context) (string, error) { return "", nil }
	if err := client.Merge(t.Context(), repo, open, sha); !errors.Is(err, ErrSignedOut) {
		t.Errorf("signed out: %v", err)
	}
	offline := errors.New("no such host")
	client.token = func(context.Context) (string, error) { return "", offline }
	if _, err := client.Checks(t.Context(), repo, sha); !errors.Is(err, offline) || errors.Is(err, ErrSignedOut) {
		t.Errorf("the sign-in couldn't be renewed without a network: %v", err)
	}
	github.called(t)
}
