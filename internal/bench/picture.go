package bench

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

// pictureLimit is how long a picture may take.
const pictureLimit = 9 * time.Minute

// canDraw reports whether the project may use a Codex model: only Codex makes
// pictures.
func (l *Local) canDraw(ctx context.Context, projectID string) bool {
	policy, err := l.Cost(ctx, projectID)
	return err == nil && policy != nil && slices.ContainsFunc(policy.Models, func(model string) bool {
		return strings.HasPrefix(model, "codex:") && len(policy.Supported(model)) != 0
	})
}

// Pictures is the tool with which an agent has an image worker make a picture
// and save it in the agent's folder, or none where no model can.
func (l *Local) Pictures(ctx context.Context, projectID string) []mcpproxy.Internal {
	if !l.canDraw(ctx, projectID) {
		return nil
	}
	return []mcpproxy.Internal{l.pictureTool(projectID)}
}

func (l *Local) pictureTool(projectID string) mcpproxy.Internal {
	return mcpproxy.Internal{
		Name: "make_picture", Timeout: pictureLimit + time.Minute,
		Description: "One of the ways to get a picture: a Codex worker makes it, or changes one, from your words and reference pictures, and it is saved in your folder. It can generate pictures and draw them with code, and takes what suits yours unless you name a way. This takes a few minutes. Drawing it yourself with code is just as good where that fits better. The house skill make-pictures says what each way is good for.",
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{},
			"properties": map[string]any{
				"prompt":  text("Everything the picture should show and how it should look. Whoever makes it sees only this and the references. Leave it out to wait for a picture that is still being made."),
				"save_as": text("Where to save it: a new path in your folder that ends with .png."),
				"references": map[string]any{
					"type": "array", "maxItems": 5, "description": "Pictures to go by, such as an approved design.",
					"items": map[string]any{
						"type": "object", "additionalProperties": false, "required": []string{"path", "use"},
						"properties": map[string]any{
							"path": text("The picture's path in a folder you can read, or as the chat shows it after attached."),
							"use":  text("What to take from it: the style only, this person, the layout. Or: change this picture."),
						},
					},
				},
			},
		},
		Handle: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Prompt     string
				SaveAs     string `json:"save_as"`
				References []struct{ Path, Use string }
			}
			if json.Unmarshal(args, &in) != nil {
				return "", errors.New("give prompt and save_as as texts, and references as a list with a path and a use each")
			}
			at := workplaceOf(ctx)
			var start func(context.Context) (string, error)
			if strings.TrimSpace(in.Prompt) != "" {
				left := store.MaxAttachmentBytes
				save, err := newPicture(at.folders[0], in.SaveAs)
				if err != nil {
					return "", err
				}
				var references []Picture
				for _, reference := range in.References {
					data, err := at.readFile(reference.Path, left)
					if err != nil {
						return "", fmt.Errorf("%s: %w", reference.Path, err)
					}
					if _, kind := store.AttachmentType(reference.Path, data); kind != "image" {
						return "", fmt.Errorf("%s isn't a picture", reference.Path)
					}
					left -= len(data)
					references = append(references, Picture{reference.Path, reference.Use, data})
				}
				start = func(ctx context.Context) (string, error) {
					defer step(ctx, " is having a picture made")()
					ctx = WithSteps(ctx, nil) // the picture's turn isn't the one of the agent that asked for it
					ctx, cancel := context.WithTimeoutCause(ctx, pictureLimit, errors.New("the picture took too long; ask for a simpler one"))
					defer cancel()
					made, err := l.Draw(ctx, projectID, in.Prompt, references)
					if err != nil {
						return "", cmp.Or(context.Cause(ctx), err)
					}
					data, err := made.Images[len(made.Images)-1].PNG()
					if err != nil {
						return "", err
					}
					if err := save(data); err != nil {
						return "", err
					}
					return "Saved as " + filepath.Join(at.folders[0], filepath.Clean(in.SaveAs)) + ". Open it and look at it before you use it or show it to anyone.", nil
				}
			}
			return at.commands.Run(ctx, "make_picture", start == nil, messageCame+"Then call make_picture without a prompt for the picture.", start)
		},
	}
}

// text is a string argument of an app tool.
func text(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

// newPicture checks where an agent wants its picture and returns what saves it
// there. The folder is opened as a root, so no link leads out of it.
func newPicture(folder, path string) (func([]byte) error, error) {
	path = filepath.Clean(path)
	if !filepath.IsLocal(path) || hidden(path) || !strings.EqualFold(filepath.Ext(path), ".png") {
		return nil, errors.New("save_as must be a path in your folder that ends with .png")
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if _, err := root.Lstat(path); err == nil {
		return nil, errors.New("save_as names a file that is there already; give the picture a new name")
	}
	return func(data []byte) error {
		root, err := os.OpenRoot(folder)
		if err != nil {
			return err
		}
		defer root.Close()
		if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fs.FileMode(0o644))
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		return errors.Join(err, file.Close())
	}, nil
}

// hidden reports whether a clean relative path has a hidden file or folder in
// it: they hold settings and passwords.
func hidden(path string) bool {
	return strings.HasPrefix(path, ".") && path != "." || strings.Contains(filepath.ToSlash(path), "/.")
}

// Use only fixed messages. Provider errors can contain private filesystem paths.
func operatorImageBlocker(err error) string {
	var outcome *OutcomeError
	switch {
	case errors.Is(err, runner.ErrImageStaging):
		return "Codex could not prepare a safe image output folder. Check the generated_images directory in your Codex home for links or permission issues, then ask again."
	case errors.Is(err, runner.ErrImageArtifact) || (errors.As(err, &outcome) && outcome.Outcome == runner.OutcomeFailed && outcome.Detail == runner.ErrImageArtifact.Error()):
		return runner.ErrImageArtifact.Error() + " Check that Codex saves PNGs in its standard generated_images folder and that the folder is writable."
	default:
		return "Image generation needs a supported Codex installation and an available Codex model. Check your sign-in, model settings and usage allowance, then ask again."
	}
}

// Picture is a picture for the image worker to go by.
type Picture struct {
	Name, Use string
	Data      []byte
}

// Drawing is what the image worker made.
type Drawing struct {
	Images  []store.WorkerImage
	Summary string
	Author  store.Author
}

// pictureReport is what a draw turn says, in the form of a worker's report.
type pictureReport struct {
	Status, Summary string
	Attachments     []attachment
	Blocker         *struct{ Detail string }
}

type attachment struct {
	RelativePath string `json:"relative_path"`
	DisplayName  string `json:"display_name"`
}

// Draw has a Codex worker make pictures, generated or drawn with code, in a
// folder of its own, which goes afterwards. An error's text is for the customer or the agent that asked.
func (l *Local) Draw(ctx context.Context, projectID, prompt string, references []Picture) (Drawing, error) {
	var made Drawing
	var report pictureReport
	dir, err := os.MkdirTemp(l.cfg.Store.ContextDir, "image-worker-")
	if err != nil {
		return made, errors.New("Could not create an image workspace. Check available disk space and try again.")
	}
	defer os.RemoveAll(dir)
	ask := "Make this picture:\n" + prompt
	if len(references) != 0 {
		ask += "\n\nReference pictures in your folder, and what each is for:"
	}
	for i, reference := range references {
		name := fmt.Sprintf("reference-%d%s", i+1, strings.ToLower(filepath.Ext(reference.Name)))
		if err := os.WriteFile(filepath.Join(dir, name), reference.Data, 0o600); err != nil {
			return made, errors.New("Could not save the reference pictures. Check available disk space and try again.")
		}
		ask += "\n- " + name + ": " + reference.Use
	}
	var schema []byte
	if l.cfg.Schemas != nil {
		schema, _ = fs.ReadFile(l.cfg.Schemas, "WorkerReport.json")
	}
	channel, err := l.open(ctx, dir, "narrow", "low", "codex:", true, turnScope{ProjectID: projectID, Image: true, AttachmentOnly: true})
	if err != nil {
		return made, errors.New(operatorImageBlocker(err))
	}
	defer Close(channel)
	provider, model, _ := Choice(channel, "codex:")
	made.Author = store.Author{Kind: "worker", ID: "worker:image", Name: "Image worker", Provider: provider, Model: model}
	var generated []string
	turns := context.WithValue(ctx, generatedImageKey{}, &generated)
	err = Valid("WorkerReport", ask, func(prompt string) error {
		return Turn(turns, channel, runner.TurnOptions{Input: prompt, Schema: schema}, &report, nil)
	}, func() error {
		if made.Images, _ = loadPictures(dir, report.Attachments); made.Images != nil || len(generated) != 0 {
			return nil
		}
		if report.Status == "done" {
			return fmt.Errorf("%w: attachments must list the finished pictures, PNG, JPEG or WebP files in this folder", ErrInvalid)
		}
		if report.Status != "blocked" || report.Blocker == nil {
			return fmt.Errorf("worker status %q disagrees with blocker", report.Status)
		}
		return nil
	})
	if made.Images == nil {
		// What was generated is there, also when the report doesn't list it or never came.
		var items []attachment
		for _, path := range generated {
			items = append(items, attachment{RelativePath: path})
		}
		if made.Images, _ = loadPictures(dir, items); made.Images != nil {
			report.Summary = "" // it speaks of no picture
		}
	}
	made.Summary = report.Summary
	switch {
	case ctx.Err() != nil:
		return made, ctx.Err()
	case made.Images != nil:
	case report.Blocker != nil:
		return made, errors.New("There is no picture: " + report.Blocker.Detail)
	case errors.Is(err, ErrInvalid):
		return made, errors.New("The image worker handed in no usable picture. Try asking for fewer or smaller ones.")
	default:
		return made, errors.New(operatorImageBlocker(err))
	}
	return made, nil
}

// generatedImageKey carries a *[]string for the paths of the images that the
// runner says a turn generated.
type generatedImageKey struct{}

var errWorkerImage = errors.New("worker image is missing, unsafe or invalid")

// loadPictures reads the pictures a worker made in its folder, all or none.
func loadPictures(dir string, items []attachment) ([]store.WorkerImage, error) {
	if len(items) == 0 || len(items) > store.MaxAttachments {
		return nil, errWorkerImage
	}
	var images []store.WorkerImage
	remaining := store.MaxAttachmentBytes
	for _, item := range items {
		data, err := workplace{folders: []string{dir}}.readFile(item.RelativePath, remaining)
		if err != nil {
			return nil, errWorkerImage
		}
		image, err := store.NewWorkerImage(store.AttachmentName(item.RelativePath, item.DisplayName), data)
		if err != nil {
			return nil, errWorkerImage
		}
		remaining -= len(data)
		images = append(images, image)
	}
	return images, nil
}
