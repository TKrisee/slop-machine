package store

import (
	"cmp"
	"context"
	"database/sql"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SetProjectLook gives a project another name or icon in the page. An empty
// name and a nil icon stay as they are. An icon is an emoji or the URL of a
// picture uploaded to the project's chat. An empty one is the name's first
// letters, which then follow the name.
func (s *Store) SetProjectLook(ctx context.Context, projectID, name string, icon *string) (Project, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > 80 || strings.ContainsFunc(name, unicode.IsControl) {
		return Project{}, ErrInvalid
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (Project, error) {
		before, channel, err := lookupProjectChannel(ctx, tx, projectID)
		if err != nil {
			return Project{}, err
		}
		name, look := cmp.Or(name, before.Name), before.Icon
		if icon != nil {
			look = *icon
		}
		if look == "" || icon == nil && look == initials(before.Name) {
			look = initials(name)
		}
		if look != before.Icon {
			if strings.HasPrefix(look, "/api/") {
				var id string
				if err := tx.QueryRowContext(ctx, "SELECT id FROM attachments WHERE '/api/attachments/'||id=? AND channel_id=? AND kind='image' AND message_id IS NULL",
					look, channel.ID).Scan(&id); err != nil {
					return Project{}, recordError(err)
				}
			} else if utf8.RuneCountInString(look) > 10 || strings.ContainsFunc(look, unicode.IsControl) {
				return Project{}, ErrInvalid
			}
			// The picture it had is nowhere else.
			if _, err := tx.ExecContext(ctx, "DELETE FROM attachments WHERE '/api/attachments/'||id=? AND message_id IS NULL", before.Icon); err != nil {
				return Project{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE projects SET name=?,initials=? WHERE id=?", name, look, projectID); err != nil {
			return Project{}, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE channels SET title=? WHERE id=?", name, channel.ID); err != nil {
			return Project{}, err
		}
		project, channel, err := lookupProjectChannel(ctx, tx, projectID)
		if err != nil {
			return Project{}, err
		}
		if err := addEvent(ctx, tx, channel.ID, "project.updated", project); err != nil {
			return Project{}, err
		}
		return project, addEvent(ctx, tx, channel.ID, "channel.updated", channel)
	})
}
