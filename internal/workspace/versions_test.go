package workspace

import (
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
)

// The app says which versions are online, what is new since the last one, and which
// finished work isn't there yet.
func TestTheVersionsOnline(t *testing.T) {
	t.Parallel()
	m, p, remotes := onlineProject(t)
	bare := remotes[""]
	gittest.Git(t, bare, "tag", "v0.9.0", "main")
	gittest.Git(t, bare, "tag", "very-latest", "main")
	gittest.Git(t, bare, "tag", "v0.10.0-rc.1", "main")
	gittest.Git(t, bare, "tag", "-a", "-m", "Ten", "v0.10.0", "main")
	addOnline(t, bare, gittest.Files{"menu.txt": "menu\n"})
	integratePart(t, m, p, gittest.Files{"scene.txt": "scene\n"})
	now, err := m.Versions(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(now.Tags, []string{"v0.10.0", "v0.10.0-rc.1", "v0.9.0"}) || len(now.News) != 1 || len(now.Left) != 1 || now.Main != gittest.Git(t, bare, "rev-parse", "main") {
		t.Fatalf("what is online: %+v", now)
	}
}

// Something else can fetch in the project's folder meanwhile, such as the operator's own Git.
func TestLookingOnlineBesideAnotherFetch(t *testing.T) {
	t.Parallel()
	m, p, remotes := onlineProject(t)
	bare := remotes[""]
	gittest.Git(t, bare, "branch", "other", "main")
	addOnline(t, bare, gittest.Files{"menu.txt": "menu\n"})
	main, done := gittest.Git(t, bare, "rev-parse", "main"), make(chan struct{})
	go func() {
		defer close(done)
		for range 40 {
			gittest.Git(t, p.Folder, "fetch", "--quiet", "origin", "other")
		}
	}()
	for range 10 {
		if now, err := m.Versions(t.Context(), p); err != nil || now.Main != main {
			t.Errorf("online is %s and not %s: %v", main, now.Main, err)
		}
	}
	<-done
}

// A version goes online as one tag with its notes and nothing else. The operator's own
// tags stay as they are, and one that is there already is never replaced.
func TestAVersionGoesOnlineByItsTag(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, p, remotes := onlineProject(t)
	bare := remotes[""]
	main := gittest.Git(t, bare, "rev-parse", "main")
	gittest.Git(t, p.Folder, "tag", "mine")
	tag, err := m.MakeTag(ctx, p, "v1.0.0", "Slots can be moved.\n\n- And deleted.", main)
	if err != nil {
		t.Fatal(err)
	}
	before := gittest.Git(t, bare, "for-each-ref")
	for range 2 { // again after a restart
		if pub, err := m.PushTag(ctx, p, "v1.0.0", tag); err != nil || pub.Commit != main {
			t.Fatalf("%+v %v", pub, err)
		}
	}
	if gittest.Git(t, bare, "rev-parse", "v1.0.0^{commit}") != main || gittest.Git(t, bare, "tag", "--list", "--format=%(contents)", "v1.0.0") != "Slots can be moved.\n\n- And deleted." {
		t.Fatal("the tag online isn't the version with its notes")
	}
	if after := gittest.Git(t, bare, "for-each-ref"); !strings.HasPrefix(after, before+"\n") || strings.Count(after, "\n") != strings.Count(before, "\n")+1 {
		t.Fatalf("something else changed online:\n%s\nbefore:\n%s", after, before)
	}
	if own := gittest.Git(t, p.Folder, "tag"); own != "mine" {
		t.Fatalf("the operator's tags: %s", own)
	}
	other, err := m.MakeTag(ctx, p, "v1.0.0", "Another", main)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PushTag(ctx, p, "v1.0.0", other); err == nil || gittest.Git(t, bare, "rev-parse", "v1.0.0") != tag {
		t.Fatalf("a version that is out was replaced: %v", err)
	}
	if _, err := m.MakeTag(ctx, p, "one two", "Notes", main); err == nil || !strings.Contains(err.Error(), "one two") {
		t.Fatalf("a name that Git doesn't take: %v", err)
	}
}
