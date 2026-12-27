package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/runner"
)

// drawer is an image worker that hands in a red tile.
type drawer struct {
	drawn   bool          // with code, so no picture counts as generated
	unsure  bool          // it reports that it has no picture
	limited bool          // it reaches its limit before it reports
	hold    chan struct{} // the picture waits for it

	input     string
	reference []byte
}

func (d *drawer) turn(tile []byte) func(context.Context, runner.SessionOptions, string) (*runner.Turn, error) {
	return func(ctx context.Context, opts runner.SessionOptions, input string) (*runner.Turn, error) {
		if !opts.Image || opts.WritableRoot != opts.CWD || opts.Model != "codex:" || opts.AllowWorkerNetwork {
			return nil, errors.New("the picture reached the wrong session")
		}
		d.input = input
		d.reference, _ = os.ReadFile(filepath.Join(opts.CWD, "reference-1.png"))
		if d.hold != nil {
			select {
			case <-d.hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		made := filepath.Join(opts.CWD, "tile.png")
		if err := os.WriteFile(made, tile, 0o600); err != nil {
			return nil, err
		}
		var generated []string
		if !d.drawn {
			generated = []string{made}
		}
		if d.unsure {
			return answers(map[string]any{"status": "blocked", "summary": "Nothing.", "blocker": map[string]string{"detail": "no tool for it"}}, "", generated...)
		}
		outcome := ""
		if d.limited {
			outcome = runner.OutcomeLimited
		}
		return answers(map[string]any{"status": "done", "summary": "A red tile.", "attachments": []map[string]string{{"relative_path": "tile.png"}}}, outcome, generated...)
	}
}

// drawFor calls make_picture as an agent does.
func (b *testBench) drawFor(ctx context.Context, args map[string]any) (string, error) {
	data, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	return b.pictureTool(b.project).Handle(ctx, data)
}

// An agent gets the picture it describes in its own folder, made with the
// pictures it points to.
func TestAnAgentHasAPictureMade(t *testing.T) {
	t.Parallel()
	folder, tile, d := t.TempDir(), redTile(t), &drawer{}
	ctx, _ := inTurn(t, folder)
	b := newTestBench(t)
	b.turn = d.turn(tile)
	if err := errors.Join(os.WriteFile(filepath.Join(folder, "Style.PNG"), tile, 0o600), os.WriteFile(filepath.Join(folder, "notes.txt"), []byte("red"), 0o600)); err != nil {
		t.Fatal(err)
	}
	ask := func(saveAs, reference string) (string, error) {
		return b.drawFor(ctx, map[string]any{"prompt": "A red tile.", "save_as": saveAs,
			"references": []any{map[string]any{"path": reference, "use": "the style only"}}})
	}
	for _, refused := range [][2]string{{"../tile.png", "Style.PNG"}, {"Style.PNG", "Style.PNG"}, {".git/tile.png", "Style.PNG"}, {"tile.txt", "Style.PNG"}, {"", "Style.PNG"}, {"tile.png", "notes.txt"}, {"tile.png", "missing.png"}} {
		if said, err := ask(refused[0], refused[1]); err == nil {
			t.Errorf("saved as %q from %s: %s", refused[0], refused[1], said)
		}
	}
	if len(b.opens) != 0 {
		t.Fatal("a refused picture was made")
	}
	said, err := ask("art/tile.png", "Style.PNG")
	if err != nil || !strings.Contains(said, filepath.Join(folder, "art", "tile.png")) {
		t.Fatalf("%q %v", said, err)
	}
	if got, err := os.ReadFile(filepath.Join(folder, "art", "tile.png")); err != nil || !bytes.Equal(got, tile) {
		t.Fatalf("the saved picture: %v", err)
	}
	if !strings.Contains(d.input, "A red tile.") || !strings.Contains(d.input, "reference-1.png: the style only") || !bytes.Equal(d.reference, tile) {
		t.Fatalf("the image worker got %q and a reference of %d bytes", d.input, len(d.reference))
	}
}

// A picture counts whether the worker drew it or had it generated, also when
// its report doesn't know the generated one or never came. Without any the
// agent hears why.
func TestAPictureCountsHoweverItWasMade(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	for name, tc := range map[string]struct {
		drawer
		ok bool
	}{
		"drawn with code": {drawer{drawn: true}, true}, "generated but not listed": {drawer{unsure: true}, true},
		"generated just before the limit": {drawer{limited: true}, true}, "none": {drawer{drawn: true, unsure: true}, false},
	} {
		b.turn = tc.turn(redTile(t))
		ctx, _ := inTurn(t, t.TempDir())
		said, err := b.drawFor(ctx, map[string]any{"prompt": "A red tile.", "save_as": "tile.png"})
		if tc.ok != (err == nil) || !tc.ok && !strings.Contains(err.Error(), "no tool for it") {
			t.Errorf("%s: %q %v", name, said, err)
		}
	}
}

// A message reaches the agent while its picture is being made, and the next
// call brings the picture.
func TestAMessageDoesNotWaitForAPicture(t *testing.T) {
	t.Parallel()
	folder, d := t.TempDir(), &drawer{hold: make(chan struct{})}
	b := newTestBench(t)
	b.turn = d.turn(redTile(t))
	ctx, at := inTurn(t, folder)
	at.commands.Message()()
	if said, err := b.drawFor(ctx, map[string]any{"prompt": "A red tile.", "save_as": "tile.png"}); err != nil || !strings.HasPrefix(said, messageCame) {
		t.Fatalf("%q %v", said, err)
	}
	close(d.hold)
	if said, err := b.drawFor(ctx, map[string]any{}); err != nil || !strings.HasPrefix(said, "Saved as ") {
		t.Fatalf("%q %v", said, err)
	}
	if _, err := os.Stat(filepath.Join(folder, "tile.png")); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorImageBlockerUsesSafeGuidance(t *testing.T) {
	t.Parallel()
	const private = "/private/tmp/operator/secret.png"
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%s: %w", private, runner.ErrImageStaging), "permission"},
		{&OutcomeError{Outcome: runner.OutcomeFailed, Detail: runner.ErrImageArtifact.Error()}, "generated_images"},
		{&OutcomeError{Outcome: runner.OutcomeFailed, Detail: runner.ErrImageArtifact.Error() + private}, "model settings"},
	} {
		if got := operatorImageBlocker(tc.err); !strings.Contains(got, tc.want) || strings.Contains(got, private) {
			t.Errorf("unexpected operator notice %q", got)
		}
	}
}

// Every picture in the worker's own folder counts, generated or drawn, and
// nothing else does.
func TestPicturesComeFromTheWorkersFolder(t *testing.T) {
	t.Parallel()
	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "other.png")
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "art"), 0o700), os.WriteFile(filepath.Join(dir, "art/one.png"), redTile(t), 0o600),
		os.WriteFile(outside, redTile(t), 0o600), os.WriteFile(filepath.Join(dir, "text.png"), []byte("no picture"), 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Preview", "Lantern v1.2", "../unsafe.png"} {
		if got, err := loadPictures(dir, []attachment{{"art/one.png", title}}); err != nil || len(got) != 1 {
			t.Errorf("picture with display name %q: %v", title, err)
		}
	}
	for _, path := range []string{outside, "../" + filepath.Base(filepath.Dir(outside)) + "/other.png", "text.png", "missing.png"} {
		if _, err := loadPictures(dir, []attachment{{RelativePath: path}}); err == nil {
			t.Errorf("took %s", path)
		}
	}
}
