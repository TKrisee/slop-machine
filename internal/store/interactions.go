package store

import "context"

type messageInteraction struct {
	Skill          string
	TargetMemberID string
	Action         *ProjectAction
	Collection     []Attachment `json:",omitempty"`
	Folder         string       `json:",omitempty"`
}

func projectMember(ctx context.Context, q querier, projectID, memberID string) (Member, error) {
	return readRecord[Member](q.QueryRowContext(ctx,
		"SELECT data FROM project_members WHERE id=? AND project_id=?", memberID, projectID))
}
