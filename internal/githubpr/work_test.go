package githubpr

import (
	"errors"
	"strings"
	"testing"
)

// Work that waits on its branch already gets its pull request after the operator
// signs in. Checks that start with that show only a moment later.
func TestANewPullRequestGetsTimeToStartItsChecks(t *testing.T) {
	client, github := fakeGitHub(t)
	github.says["create_pull_request"] = `{"id":"4711","html_url":"` + open.URL + `"}`
	github.says["checks"] = `{"object":{"statusCheckRollup":null}}`
	waited := false
	link, err := Bring(t.Context(), client, Work{Repository: repo, Base: "main", Head: "work", Commit: sha, Pushed: sha,
		Upload: func(string) (bool, error) { return false, nil },
		Text:   func() (string, string, error) { return "Fixture", "", nil },
		Settle: func() error {
			waited = true
			github.says["checks"] = `{"object":{"statusCheckRollup":{"state":"PENDING"}}}`
			return nil
		}})
	if held := (*Held)(nil); link != "" || !waited || !errors.As(err, &held) || held.Wait == 0 {
		t.Fatalf("waited: %t, then %q %v", waited, link, err)
	}
}

// The operator can turn uploads off while GitHub is asked for the checks.
func TestNothingIsMergedOnceUploadsAreOff(t *testing.T) {
	client, github := fakeGitHub(t)
	github.says["create_pull_request"] = `{"id":"4711","html_url":"` + open.URL + `"}`
	github.says["checks"] = `{"object":{"statusCheckRollup":{"state":"SUCCESS"}}}`
	off := errors.New("uploads are off")
	link, err := Bring(t.Context(), client, Work{Repository: repo, Base: "main", Head: "work", Commit: sha,
		Upload:  func(string) (bool, error) { return false, nil },
		Text:    func() (string, string, error) { return "Fixture", "", nil },
		Settle:  func() error { return nil },
		Allowed: func() error { github.answer("allowed", nil); return off },
	})
	calls := github.calls[max(0, len(github.calls)-2):]
	if link != "" || !errors.Is(err, off) || !strings.HasPrefix(calls[0], "checks") || calls[1] != "allowed" {
		t.Fatalf("merged %q %v after %q", link, err, calls)
	}
}
