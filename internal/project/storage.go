package project

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
)

func (e *Engine) admitWork(path string) error {
	if e.cfg.AdmitWork == nil {
		return nil
	}
	return e.cfg.AdmitWork(path)
}

func (e *Engine) waitForStorage(ctx context.Context, s *projectState, disk *platform.LowDiskError) error {
	s.pause(time.Time{}, "not enough free disk space")
	shown := errors.Join(e.save(ctx, s), e.progress(ctx, s, "paused", "Waiting for free disk space"))
	_, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{
		ChannelID: s.ChannelID, ClientID: fmt.Sprintf("disk:%d", s.Plan.Revision),
		Title: "Waiting for free disk space", Text: "Waiting for free disk space. Now: " + disk.Error() + ". Press Resume once there is room.", MentionOperator: true,
	})
	return errors.Join(shown, err)
}
