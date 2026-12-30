package project

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/githubpr"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/release"
	"github.com/TKrisee/slop-machine/internal/store"
)

// releasing is a project whose finished work is online, with a desk that publishes it.
type releasing struct {
	*onlineProject
	ctx context.Context
}

func newReleasing(t *testing.T, url string) *releasing {
	t.Helper()
	p := &releasing{onlineProject: newOnlineProject(t, url, "p-one")}
	p.engine.cfg.Release = p.desk()
	p.run(t)
	return p
}

func (p *releasing) desk() *release.Desk {
	desk := release.New(p.db, p.engine.cfg.Workspaces, p.engine.cfg.PullRequests)
	desk.Soon = 10 * time.Millisecond
	return desk
}

// publish is the Lead calling its tool.
func (p *releasing) publish(t *testing.T, version, notes, folder string) string {
	t.Helper()
	tools := p.engine.leadTools(t.Context(), p.state)
	args, err := json.Marshal(map[string]string{"version": version, "notes": notes, "folder": folder})
	if err != nil {
		t.Fatal(err)
	}
	said, err := tools[slices.IndexFunc(tools, func(tool mcpproxy.Internal) bool { return tool.Name == "publish_version" })].Handle(t.Context(), args)
	if err != nil {
		return err.Error()
	}
	return said
}

// press answers the open card.
func (p *releasing) press(t *testing.T, option string) {
	t.Helper()
	open, err := p.db.OpenQuestions(t.Context(), p.state.ChannelID)
	if err != nil || len(open) != 1 {
		t.Fatalf("the open cards: %+v %v", open, err)
	}
	if _, err := p.db.QueueAnswer(t.Context(), open[0].ID, "press "+open[0].ID, "", option); err != nil {
		t.Fatal(err)
	}
	p.engine.Wake()
}

// awaits is the app's message about it.
func (p *releasing) awaits(t *testing.T, text string) store.Message {
	t.Helper()
	for ; p.ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
		if said := p.said(t, text); len(said) != 0 {
			return said[0]
		}
	}
	t.Fatalf("the chat doesn't say %q:\n%s", text, p.chat(t))
	return store.Message{}
}

// The Lead names a version, and nothing goes online before the customer's yes. Then the
// app puts its tag on what is merged, waits for what GitHub runs for it, and the Lead
// tells the customer how it went.
func TestAVersionGoesOnlineAfterTheCustomersYes(t *testing.T) {
	t.Parallel()
	p := newReleasing(t, onGitHub)
	gittest.Git(t, p.online, "tag", "v0.9.0", "main^")
	if said := p.publish(t, "", "", ""); !strings.Contains(said, "The latest versions online: v0.9.0.") || !strings.Contains(said, "- Write p-one") {
		t.Fatalf("the Lead asks which versions there are: %s", said)
	}
	for version, why := range map[string]string{"v0.9.0": "is online already", "1.0.0": "is called like 1.0.0", "v1.0.0": "what is new in it"} {
		if said := p.publish(t, version, "", ""); !strings.Contains(said, why) || !strings.Contains(said, "v0.9.0") {
			t.Fatalf("%s: %s", version, said)
		}
	}
	if said := p.publish(t, "v1.0.0", "- You can move a slot.", ""); !strings.Contains(said, "A card asks the customer") {
		t.Fatal(said)
	}
	main := gittest.Git(t, p.online, "rev-parse", "main")
	p.addOnline(t, "later.txt", "not in it\n")
	p.github.mu.Lock()
	p.github.checks = githubpr.ChecksPending
	p.github.mu.Unlock()
	p.ctx = runEngine(t, p.engine)
	if tags := gittest.Git(t, p.online, "tag"); tags != "v0.9.0" {
		t.Fatalf("online before the yes: %s", tags)
	}
	p.press(t, "allow_permission")
	for looked := 0; looked < 3 && p.ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
		p.github.mu.Lock()
		looked = p.github.looked
		p.github.mu.Unlock()
	}
	if at := gittest.Git(t, p.online, "rev-parse", "v1.0.0^{commit}"); at != main || len(p.said(t, "v1.0.0](")) != 0 {
		t.Fatalf("the version is of %s and not of %s, or the chat says how it went before it is known:\n%s", at, main, p.chat(t))
	}
	p.github.mu.Lock()
	p.github.checks = githubpr.ChecksPassed
	p.github.mu.Unlock()
	if said := p.awaits(t, "is published"); !strings.Contains(said.Text, "https://github.com/example/app/releases/tag/v1.0.0") || said.TargetMemberID != leadID(p.state.ProjectID) {
		t.Fatalf("the chat says %+v", said)
	}
	p.awaits(t, "GitHub couldn't load a package.") // the Lead has to say something to the customer
	if len(p.said(t, "is published")) != 1 {
		t.Fatalf("said more than once:\n%s", p.chat(t))
	}
}

// What didn't go well is the Lead's to look at: a release process that failed, with what
// GitHub said, and a version that somebody else was quicker with.
func TestTheLeadHearsWhyAVersionDidNotGoOut(t *testing.T) {
	t.Parallel()
	p := newReleasing(t, onGitHub)
	p.ctx = runEngine(t, p.engine)
	p.publish(t, "v1.0.0", "- New.", "")
	p.github.mu.Lock()
	p.github.checks = githubpr.ChecksFailed
	p.github.mu.Unlock()
	p.press(t, "allow_permission")
	if said := p.awaits(t, "ran for it failed"); !strings.Contains(said.Detail, "check build: FAILURE") {
		t.Fatalf("without what failed: %+v", said)
	}
	p.publish(t, "v1.0.1", "- Repaired.", "")
	gittest.Git(t, p.online, "tag", "v1.0.1", "main^")
	p.press(t, "allow_permission")
	if said := p.awaits(t, "v1.0.1 isn't published"); said.Detail == "" {
		t.Fatalf("without what Git said: %+v", said)
	}
	p.publish(t, "v1.0.2", "- Repaired.", "")
	p.github.mu.Lock()
	p.github.checks = githubpr.ChecksPending
	p.github.mu.Unlock()
	p.press(t, "allow_permission")
	p.awaits(t, "hasn't ended after two hours")
}

// On another host the version goes out the same way. A press that the app didn't get to
// counts after a restart.
func TestAVersionGoesToAnyGitHost(t *testing.T) {
	t.Parallel()
	p := newReleasing(t, "ssh://git@gitlab.example/team/app.git")
	if said := p.publish(t, "v1.0.0", "- New.", ""); !strings.Contains(said, "finished work is still missing online") || !strings.Contains(said, "- Write p-one") {
		t.Fatalf("work that nobody has merged yet: %s", said)
	}
	branch := gittest.Git(t, p.online, "for-each-ref", "--format=%(refname)", "refs/heads/slop-machine")
	gittest.Git(t, p.online, "update-ref", "refs/heads/main", branch)
	p.publish(t, "v1.0.0", "- New.", "")
	p.publish(t, "v1.0.0", "- Newer.", p.state.Members[0].Name) // one card for one folder
	p.press(t, "allow_permission")
	p.ctx = runEngine(t, p.engine)
	p.awaits(t, "v1.0.0 is online in gitlab.example/team/app.")
	if gittest.Git(t, p.online, "rev-parse", "v1.0.0^{commit}") != gittest.Git(t, p.online, "rev-parse", "main") {
		t.Fatal("the version isn't of what is online")
	}
	p.publish(t, "v1.1.0", "- New.", "")
	p.press(t, "decline_permission")
	if log, err := p.engine.leadChat(t.Context(), p.state, nil); err != nil || !strings.Contains(log, "[card closed: Not now]") {
		t.Fatalf("the Lead doesn't see the no: %s %v", log, err)
	}
	off := false
	if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{AllowPush: &off}, nil); err != nil {
		t.Fatal(err)
	}
	if said := p.publish(t, "v1.1.0", "- New.", ""); !strings.Contains(said, "hasn't allowed the app") {
		t.Fatalf("with uploading off: %s", said)
	}
}
