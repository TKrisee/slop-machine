package store

import (
	"context"
	"database/sql"
)

// engineAction reports whether the card records consent only: the engine
// copies the skill, installs the programs or opens the folders.
func (req PermissionRequest) engineAction() bool {
	return req.Kind == "skillImport" || req.Kind == "program" || req.Kind == "folders"
}

// Project settings require no agent turn.
func (q *QuestionCard) projectSetting() bool {
	return q.Permission != nil && !q.Permission.engineAction()
}

func (req PermissionRequest) enabled(p Project) bool {
	if req.Kind == "mcp" {
		return p.MCPServers[req.ServerID].Of(req.Role) != MCPOff
	}
	level, ok := accessKinds[req.Kind]
	return ok && (p.Access >= level || level == AccessMedium && p.Access.Programs())
}

// A settings change that turns a card's setting on answers the card as
// allowed. Never write a setting here.
func closeEnabledGrants(ctx context.Context, tx *sql.Tx, channelID string, project Project) error {
	questions, err := openQuestions(ctx, tx, channelID)
	if err != nil {
		return err
	}
	for _, message := range questions {
		q := message.Card.QuestionCard
		if !q.projectSetting() || !q.Permission.enabled(project) {
			continue
		}
		q.PermissionGranted, q.Answered = true, option(q, allowPermission).Label
		if err := saveResolvedQuestion(ctx, tx, message); err != nil {
			return err
		}
	}
	return nil
}
