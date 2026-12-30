package store

import (
	"context"
	"database/sql"
	"slices"
)

// QueueProjectRemoval is the only way to ask for a removal. Ordinary chat
// text and the control endpoint can't.
func (s *Store) QueueProjectRemoval(ctx context.Context, projectID, clientID string) (Message, error) {
	_, channel, err := lookupProjectChannel(ctx, s.db, projectID)
	if err != nil {
		return Message{}, err
	}
	return s.Send(ctx, SendInput{
		ChannelID: channel.ID, ClientID: clientID, Text: "Remove this project from Slop Machine.",
		action: &ProjectAction{Kind: "remove", SourceMessageID: projectID},
	})
}

// ProjectRemovalPending reports a removal the engine hasn't finished yet.
func (s *Store) ProjectRemovalPending(ctx context.Context, projectID string) (bool, error) {
	return s.pressed(ctx, projectID, "remove")
}

// pressed reports a press of one of these controls, with a space between them,
// that the engine hasn't followed yet.
func (s *Store) pressed(ctx context.Context, projectID, controls string) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS (
 SELECT 1 FROM channels c JOIN messages m ON m.channel_id=c.id
 LEFT JOIN handled_inputs h ON h.message_id=m.id
 WHERE c.project_id=? AND m.author_kind='operator' AND h.message_id IS NULL
 AND instr(' '||?||' ',' '||json_extract(CAST(m.interaction AS TEXT),'$.Action.kind')||' ')>0
)`, projectID, controls).Scan(&pending)
	return pending, recordError(err)
}

// DeleteProject deletes the project once the engine has stopped its work and
// put its folders back. The database deletes its chat, parts, milestones,
// deliveries and settings with it. Clients load a new snapshot.
func (s *Store) DeleteProject(ctx context.Context, projectID string) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		if _, _, err := lookupProjectChannel(ctx, tx, projectID); err != nil {
			return err
		}
		// The resync event comes first, so event numbers keep rising even
		// when the project's own events were the newest.
		if err := addEvent(ctx, tx, ShopID, "resync", struct{}{}); err != nil {
			return err
		}
		for _, change := range []string{
			"UPDATE messages SET linked_channel_id=NULL WHERE linked_channel_id IN (SELECT id FROM channels WHERE project_id=?)",
			"INSERT INTO handled_inputs SELECT id FROM messages WHERE author_id='lead:'||? ON CONFLICT DO NOTHING", // nobody is left to answer
			"DELETE FROM projects WHERE id=?",
		} {
			if _, err := tx.ExecContext(ctx, change, projectID); err != nil {
				return err
			}
		}
		settings, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		delete(settings.ProjectWorkers, projectID)
		delete(settings.ProjectComputers, projectID)
		delete(settings.ProjectReadiness, projectID)
		delete(settings.ProjectTools, projectID)
		if err := setConnected(ctx, tx, &settings, slices.DeleteFunc(settings.ConnectedProjects, func(pair [2]string) bool { return slices.Contains(pair[:], projectID) })); err != nil {
			return err
		}
		return writeSettings(ctx, tx, settings)
	})
	if err == nil {
		s.wakeForAccess() // the others share its places
	}
	return err
}
