package project

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/store"
)

// filesArgument is how an agent attaches files with an app tool.
var filesArgument = map[string]any{
	"type": "array", "maxItems": store.MaxAttachments, "items": map[string]any{"type": "string"},
	"description": "Files to attach, by their paths in your folder or $TMPDIR. A picture shows in the chat; any other file can be opened there.",
}

// attachedTo tells an agent which files came with a message and, for one of a
// project, where they are once keepFiles has put them there.
func (e *Engine) attachedTo(projectID string, files []store.Attachment) string {
	text := ""
	for _, file := range files {
		name := file.Name
		if projectID != "" {
			name = e.cfg.Store.AttachmentPath(projectID, file)
		}
		text += " [attached: " + name + "]"
	}
	return text
}

// keepFiles puts the files where attachedTo says they are.
func (e *Engine) keepFiles(ctx context.Context, projectID string, files []store.Attachment) {
	for _, file := range files {
		if err := e.cfg.Store.GiveAttachment(ctx, projectID, file); err != nil {
			slog.Warn("Agents can't open a file from the chat", "file", file.Name, "error", err)
		}
	}
}

// collectionTool lets the Lead give the customer a selection of the chat's
// files as one download. The files stay where they are.
func (e *Engine) collectionTool(projectID string) mcpproxy.Internal {
	return mcpproxy.Internal{
		Name: "send_collection", Description: "Send the customer a selection of the files that came with messages in this chat, such as the pictures and videos they approved. It is one message with one download, which they can pass on to others. Look for the files with read_chat and files true.",
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"text", "files"},
			"properties": map[string]any{
				"text": text("The message, in plain words: what is in it, and what you left out and why."),
				"files": map[string]any{"type": "array", "minItems": 1, "maxItems": 200, "description": "In the order in which others should look at them.", "items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"path", "name"},
					"properties": map[string]any{
						"path": text("The file's path, as read_chat shows it after attached."),
						"name": text("What it shows, in a few words that someone who doesn't know this chat understands. The file gets this name."),
					},
				}},
			},
		},
		Handle: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Text  string
				Files []struct{ Path, Name string }
			}
			if err := json.Unmarshal(args, &in); err != nil || len(in.Files) == 0 {
				return "", errors.New("give the message in text, and files as a list with a path and a name each")
			}
			post := store.ChatPost{ProjectID: projectID, From: leadID(projectID), Text: in.Text}
			for _, file := range in.Files {
				post.Collection = append(post.Collection, store.Attachment{ID: filepath.Base(filepath.Dir(file.Path)),
					Name: store.AttachmentName(file.Path, file.Name)})
			}
			_, _, err := e.say(ctx, post)
			if errors.Is(err, store.ErrNotFound) {
				return "", errors.New("not every file came with a message in this chat; give the paths as read_chat shows them")
			}
			return "Posted.", err
		},
	}
}
