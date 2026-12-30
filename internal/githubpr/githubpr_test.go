package githubpr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/shell/shelltest"
)

// ghFolder holds the stand-in gh. It is written once, because macOS checks
// every new program at its first start.
var ghFolder string

func TestMain(m *testing.M) { os.Exit(run(m)) }

func run(m *testing.M) int {
	var err error
	if ghFolder, err = os.MkdirTemp("", "slop-machine-fake-gh-"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(ghFolder)
	if _, err := shelltest.Program(filepath.Join(ghFolder, "gh"), ghScript); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

// ghScript records its calls and answers from files in $FAKE_GH: view,
// feedback, checks, failed and comments. Like gh, it refuses a second pull request
// for a branch, and a merge while there is a file called refuse, with what that says.
// With a file called cut it can't show a pull request.
const ghScript = `cd "$FAKE_GH" || exit 1
printf '%s\n' "$*" >> calls
printf '%s' "$GH_TOKEN $GH_HOST" > env
case "$*" in
"pr create"*) cat > body; if [ -f created ]; then echo "a pull request for branch already exists" >&2; exit 1; fi; touch created ;;
"pr view"*reviews*) cat feedback ;;
"pr view"*) if [ -f cut ]; then cat cut >&2; exit 1; fi; cat view ;;
*annotations*) cat failed ;;
*statusCheckRollup*) cat checks ;;
"pr merge"*) if [ -f refuse ]; then cat refuse >&2; exit 1; fi ;;
"api repos/fixture/project/pulls/9/comments?per_page=100") cat comments ;;
*) exit 1 ;;
esac
`

// fakeGH puts the stand-in gh on PATH, with a folder of its own for this
// test's answers and calls.
func fakeGH(t *testing.T) (*Client, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", ghFolder+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_GH", dir)
	t.Setenv("GH_TOKEN", "the operator's own token")
	return New(func(context.Context) (string, error) { return "synthetic", nil }), dir
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func calls(t *testing.T, dir string) []string {
	data, _ := os.ReadFile(filepath.Join(dir, "calls"))
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

var (
	sha  = strings.Repeat("a", 40)
	repo = Repository{Owner: "fixture", Name: "project"}
	view = `{"number":9,"url":"https://github.com/fixture/project/pull/9","state":"OPEN"}`
	open = PullRequest{Number: 9, URL: "https://github.com/fixture/project/pull/9", State: "OPEN"}
)

func TestEnsureOpensThePullRequestOnceWithTheAppsToken(t *testing.T) {
	client, dir := fakeGH(t)
	write(t, dir, "view", view)
	request := Request{Repository: repo, Base: "main", Head: "milestone/one", Title: "Fixture", Body: "Synthetic milestone."}
	for range 2 {
		if pr, err := client.Ensure(t.Context(), request); err != nil || pr != open {
			t.Fatalf("ensure: %+v %v", pr, err)
		}
	}
	got := calls(t, dir)
	if strings.Contains(strings.Join(got, "\n"), "synthetic") {
		t.Fatal("the token is in gh's arguments")
	}
	if got[0] != "pr create --repo=fixture/project --head=milestone/one --base=main --title=Fixture --body-file=-" ||
		!strings.HasPrefix(got[1], "pr view milestone/one --repo=fixture/project ") {
		t.Fatalf("calls: %q", got)
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "body")); string(body) != "Synthetic milestone." {
		t.Fatalf("body: %q", body)
	}
	if env, _ := os.ReadFile(filepath.Join(dir, "env")); string(env) != "synthetic github.com" {
		t.Fatalf("gh ran with %q instead of the app's token", env)
	}
	// All GitHub has is the merged pull request of an earlier branch of that name.
	write(t, dir, "view", strings.Replace(view, "OPEN", "MERGED", 1))
	if pr, err := client.Ensure(t.Context(), request); !errors.Is(err, ErrRefused) {
		t.Fatalf("an old pull request was taken for a new one: %+v %v", pr, err)
	}
	// GitHub can't be reached while the app looks for the open one.
	write(t, dir, "cut", "dial tcp: i/o timeout")
	if _, err := client.Ensure(t.Context(), request); errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "i/o timeout") {
		t.Fatalf("the reason is lost: %v", err)
	}
	for _, said := range []string{
		"GraphQL: Could not resolve to a Repository with the name 'fixture/project'. (repository)",
		"GraphQL: fixture does not have the correct permissions to execute `CreatePullRequest` (createPullRequest)",
	} {
		write(t, dir, "cut", said)
		if _, err := client.Ensure(t.Context(), request); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("%s: %v", said, err)
		}
	}
}

func TestMergeOnlyAtTheCheckedCommit(t *testing.T) {
	client, dir := fakeGH(t)
	if err := client.Merge(t.Context(), repo, open, sha); err != nil || calls(t, dir)[0] != "pr merge 9 --repo=fixture/project --merge --match-head-commit="+sha+" --subject=Merge pull request #9 --body=" {
		t.Fatalf("merge: %v %q", err, calls(t, dir))
	}
	write(t, dir, "refuse", "Pull request is not mergeable")
	if err := client.Merge(t.Context(), repo, open, sha); !errors.Is(err, ErrRefused) || errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "not mergeable") {
		t.Fatalf("refused merge: %v", err)
	}
	write(t, dir, "refuse", "GraphQL: Resource not accessible by integration (mergePullRequest)")
	if err := client.Merge(t.Context(), repo, open, sha); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("a merge without the permission: %v", err)
	}
}

func TestChecksReadGitHubsSummary(t *testing.T) {
	client, dir := fakeGH(t)
	if _, err := client.Checks(t.Context(), repo, sha); !errors.Is(err, ErrRefused) {
		t.Fatalf("unreadable checks: %v", err)
	}
	for state, want := range map[string]Checks{"NONE": ChecksNone, "SUCCESS": ChecksPassed, "FAILURE": ChecksFailed, "ERROR": ChecksFailed,
		"PENDING": ChecksPending, "EXPECTED": ChecksPending, "": ChecksPending} {
		write(t, dir, "checks", state+"\n")
		if got, err := client.Checks(t.Context(), repo, sha); err != nil || got != want {
			t.Fatalf("%q: %s %v", state, got, err)
		}
	}
}

func TestFeedbackPassesReviewsCommentsAndFailedChecksAsText(t *testing.T) {
	client, dir := fakeGH(t)
	write(t, dir, "failed", `[
{"name":"build","conclusion":"FAILURE","annotations":{"nodes":[{"annotationLevel":"FAILURE","path":".github","message":"The package shop/cart\n could not be found."},{"annotationLevel":"WARNING","path":".github","message":"Old runner."},{"annotationLevel":"FAILURE","path":"go.mod","message":"`+strings.Repeat("long ", 100)+`end"}]}},
{"name":"build on Linux","conclusion":"FAILURE","annotations":{"nodes":[{"annotationLevel":"FAILURE","path":".github","message":"The package shop/cart\n could not be found."}]}},
{"name":"style","conclusion":"FAILURE","annotations":{"nodes":[{"annotationLevel":"FAILURE","path":"a.go","message":"Unused."},{"annotationLevel":"FAILURE","path":"b.go","message":"Unused."}]}},
{"name":"lint","conclusion":null,"annotations":{"nodes":[]}},
{"context":"preview","state":"ERROR","description":"The page didn't load"},
{"context":"coverage","state":"SUCCESS"}]`)
	write(t, dir, "feedback", `{"reviews":[{"author":{"login":"alice"},"state":"CHANGES_REQUESTED","body":"Please handle the empty wave."}],
"comments":[{"author":{"login":"ci-helper"},"body":"Coverage dropped by 2 %."}]}`)
	write(t, dir, "comments", `[{"user":{"login":"alice"},"body":"Off by one.","path":"Assets/Scripts/Wave.cs","line":42},{"user":{"login":"bob"},"body":"Outdated.","path":"old.cs","line":null}]`)
	summary, err := client.Feedback(t.Context(), repo, open, sha)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- check build: FAILURE \n  - .github: The package shop/cart could not be found.\n  - go.mod: " + strings.Repeat("long ", 60) + "\n- check build on Linux: FAILURE \n- check style: FAILURE \n  - a.go: Unused.\n  - b.go: Unused.\n- check preview: ERROR The page didn't load\n",
		"- review by alice (CHANGES_REQUESTED): Please handle the empty wave.",
		"- code comment by alice on Assets/Scripts/Wave.cs line 42: Off by one.",
		"- comment by ci-helper: Coverage dropped by 2 %.",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary lacks %q:\n%s", want, summary)
		}
	}
	if !strings.HasSuffix(summary, "The page didn't load\n") {
		t.Fatalf("the failed checks aren't last, so a long comment hides them:\n%s", summary)
	}
	if strings.Contains(summary, "lint") || strings.Contains(summary, "check coverage") {
		t.Fatalf("checks that didn't fail are in it:\n%s", summary)
	}
	if asked := strings.Join(calls(t, dir), "\n"); strings.Contains(asked, "=statusCheckRollup") || !strings.Contains(asked, "oid="+sha) {
		t.Fatalf("gh was asked for what the app may not read, or not about the commit:\n%s", asked)
	}
	// A version has no pull request.
	if alone, err := client.Feedback(t.Context(), repo, PullRequest{}, sha); err != nil || alone != summary[strings.Index(summary, "- check build"):] {
		t.Fatalf("the failed checks alone: %v\n%s", err, alone)
	}
}

func TestWithoutGHOrASignInItIsUnavailable(t *testing.T) {
	client, _ := fakeGH(t)
	client.token = func(context.Context) (string, error) { return "", nil }
	if err := client.Merge(t.Context(), repo, open, sha); !errors.Is(err, ErrSignedOut) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("signed out: %v", err)
	}
	offline := errors.New("no such host")
	client.token = func(context.Context) (string, error) { return "", offline }
	if err := client.Merge(t.Context(), repo, open, sha); !errors.Is(err, offline) || errors.Is(err, ErrSignedOut) {
		t.Fatalf("the sign-in couldn't be renewed without a network: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	client = New(func(context.Context) (string, error) { return "synthetic", nil })
	if err := client.Merge(t.Context(), repo, open, sha); !errors.Is(err, ErrNoProgram) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing gh: %v", err)
	}
}
