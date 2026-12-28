package project

import (
	"context"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/store"
)

// operatorImage makes the picture a customer asks for in the Shop. It neither
// creates a project nor enters the delivery pipeline.
func (e *Engine) operatorImage(ctx context.Context, message store.Message, request imageRequest) error {
	at, err := e.getInLine(ctx, "")
	defer at.leave()
	if err == nil {
		err = at.wait(ctx)
	}
	if err != nil {
		return err
	}
	ctx, clear := e.activity(ctx, "Image worker", "Generating your image", message.ChannelID)
	defer clear()
	clientID := "image:" + message.ID
	var references []bench.Picture
	for _, file := range message.Attachments {
		if file.Kind != "image" {
			continue
		}
		_, data, err := e.cfg.Store.AttachmentContent(ctx, file.ID)
		if err != nil {
			return err
		}
		references = append(references, bench.Picture{Name: file.Name, Use: "the customer sent it with the request", Data: data})
	}
	made, err := e.local.Draw(e.cfg.Gate.Admit(ctx), "", request.Prompt, references)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if _, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{
			ChannelID: message.ChannelID, ClientID: clientID, Text: err.Error(),
		}); err != nil {
			return err
		}
		return e.cfg.Store.MarkProjectInput(ctx, message.ID)
	}
	_, err = e.cfg.Store.SendWorkerImages(ctx, store.WorkerImageInput{
		ChannelID: message.ChannelID, SourceID: message.ID, ClientID: clientID, Author: made.Author, Text: made.Summary, Images: made.Images,
	})
	return err
}
