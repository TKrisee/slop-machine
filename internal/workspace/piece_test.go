package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/store"
)

// A tool from the finished work gets a repository of its own, with its folder on top and
// the large files as they are, although the rule for them is elsewhere. The project it is
// from stays as it was.
func TestAPieceOfAProjectGetsARepositoryOfItsOwn(t *testing.T) {
	t.Parallel()
	requireGitLFS(t)
	m, root := testManager(t)
	game := filepath.Join(root, "game")
	gittest.Repo(t, game, gittest.Files{".gitattributes": "*.wav filter=lfs diff=lfs merge=lfs -text\n/docs export-ignore\n", "main.txt": "the game\n",
		"docs/sounds/index.html": "<p>old\n", "docs/sounds/wav/door.wav": "a door", "docs/sounds/notes.md": "how it was made\n"})
	p := attach(t, m, game)
	integratePart(t, m, p, gittest.Files{"docs/sounds/index.html": "<p>new\n"})
	before := gittest.Git(t, game, "for-each-ref") + gittest.Git(t, game, "status", "--porcelain")

	whole := filepath.Join(root, "sounds")
	made, err := m.CreateFrom(t.Context(), whole, p, store.Piece{Top: "docs/sounds"}, "Copy of Sounds")
	if err != nil {
		t.Fatal(err)
	}
	expectFile(t, whole, "index.html", "<p>new\n") // what is finished, also when the project's folder doesn't have it yet
	expectFile(t, whole, "wav/door.wav", "a door")
	if files := gittest.Git(t, whole, "ls-files"); files != "index.html\nnotes.md\nwav/door.wav" || gittest.Git(t, whole, "status", "--porcelain") != "" {
		t.Fatalf("the new repository has %s", files)
	}
	if made.AppCreated || made.InitialTip != gittest.Git(t, whole, "rev-parse", "main") || gittest.Git(t, whole, "remote") != "" {
		t.Fatalf("the new project: %+v", made)
	}
	some := filepath.Join(root, "some")
	if _, err := m.CreateFrom(t.Context(), some, p, store.Piece{Top: ".", Files: []string{"docs/sounds/wav", "main.txt"}}, "Copy"); err != nil {
		t.Fatal(err)
	}
	if files := gittest.Git(t, some, "ls-files"); files != "docs/sounds/wav/door.wav\nmain.txt" {
		t.Fatalf("only some files: %s", files)
	}
	if after := gittest.Git(t, game, "for-each-ref") + gittest.Git(t, game, "status", "--porcelain"); after != before {
		t.Fatalf("the project it is from changed:\n%s\n%s", before, after)
	}
}

// What isn't in the finished work can't be copied, and nothing is left of the try.
func TestAPieceMustBeInTheFinishedWork(t *testing.T) {
	t.Parallel()
	m, root := testManager(t)
	game := filepath.Join(root, "game")
	gittest.Repo(t, game, gittest.Files{"tool/a.html": "<p>\n", "main.txt": "the game\n"})
	p := attach(t, m, game)
	gittest.Write(t, game, "draft/b.html", "<p>\n")
	for _, piece := range []store.Piece{{}, {Top: "."}, {Top: "draft"}, {Top: "main.txt"}, {Top: "../game/tool"}, {Top: "tool", Files: []string{"a.html", "gone.js"}}, {Top: "tool", Files: []string{"a.html", "../main.txt"}}} {
		folder := filepath.Join(root, "new")
		if _, err := m.CreateFrom(t.Context(), folder, p, piece, "Copy"); err == nil || strings.Contains(err.Error(), "git ") {
			t.Fatalf("%+v: %v", piece, err)
		}
		if _, err := os.Lstat(folder); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%+v left a folder: %v", piece, err)
		}
	}
}
