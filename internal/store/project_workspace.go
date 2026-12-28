package store

import (
	"context"
	"database/sql"
	"slices"
)

type WarmFolder struct {
	Path string `json:"path"`
}

type ProjectWorkspace struct {
	Access      Access       `json:"access"`
	WarmFolders []WarmFolder `json:"warmFolders,omitempty"`
}

func (s *Store) ProjectWorkspace(ctx context.Context, projectID string) (ProjectWorkspace, error) {
	project, err := scanProject(s.db.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id=?", projectID))
	return project.ProjectWorkspace, err
}

func setWorkspaceFolders(ctx context.Context, tx *sql.Tx, projectID string, folders []WarmFolder) error {
	project, _, err := lookupProjectChannel(ctx, tx, projectID)
	if err != nil {
		return err
	}
	if slices.Equal(project.WarmFolders, folders) {
		return nil
	}
	if _, err = tx.ExecContext(ctx, "UPDATE projects SET warm_folders=? WHERE id=?", asJSON{folders}, projectID); err != nil {
		return err
	}
	return projectUpdated(ctx, tx, projectID)
}
