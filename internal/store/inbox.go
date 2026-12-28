package store

import (
	"context"
	"database/sql"
	"time"
)

// inboxExcerpt is long enough for most questions to be found by their words.
const inboxExcerpt = 400

func insertInbox(ctx context.Context, tx *sql.Tx, message Message, kind, title string) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO inbox_items(message_id,kind,title) VALUES(?,?,?)",
		message.ID, kind, title); err != nil {
		return err
	}
	item, err := inboxItem(ctx, tx, message.ID)
	if err != nil {
		return err
	}
	return addEvent(ctx, tx, item.ChannelID, "inbox.updated", item)
}

// pressedSQL holds for a card that one of its own buttons answered.
const pressedSQL = `coalesce(json_extract(CAST(m.card AS TEXT),'$.answered') IN (SELECT json_extract(value,'$.label') FROM json_each(CAST(m.card AS TEXT),'$.options')),0)`

const inboxSQL = `
SELECT i.message_id,m.channel_id,coalesce(c.project_id,''),m.seq,m.author_name,i.kind,i.title,m.body,m.created_at,
       CASE WHEN a.id IS NOT NULL OR ` + pressedSQL + ` THEN json_extract(CAST(m.card AS TEXT),'$.answered') ELSE '' END,
       m.seq>coalesce(r.seq,0) AND NOT i.opened, i.resolved
FROM inbox_items i
JOIN messages m ON m.id=i.message_id
JOIN channels c ON c.id=m.channel_id
LEFT JOIN read_positions r ON r.channel_id=m.channel_id
LEFT JOIN messages a ON a.id=json_extract(CAST(m.card AS TEXT),'$.answerMessageId') AND a.author_kind='operator'
`

func inboxItem(ctx context.Context, q querier, id string) (InboxItem, error) {
	return scanInboxItem(q.QueryRowContext(ctx, inboxSQL+"WHERE i.message_id=?", id))
}

func listInbox(ctx context.Context, q querier, channel string, after, before int64) ([]InboxItem, error) {
	return queryAll(ctx, q, scanInboxItem, inboxSQL+`
WHERE (?='' OR m.channel_id=?) AND m.seq>? AND (?=0 OR m.seq<=?)
ORDER BY m.seq DESC`, channel, channel, after, before, before)
}

func scanInboxItem(row scanner) (InboxItem, error) {
	var item InboxItem
	var date string
	if err := row.Scan(&item.MessageID, &item.ChannelID, &item.ProjectID, &item.Seq, &item.From, &item.Kind, &item.Title,
		&item.Preview, &date, &item.Answer, &item.Unread, &item.Resolved); err != nil {
		return item, recordError(err)
	}
	item.ID = item.MessageID
	item.Preview, item.Answer = excerpt(item.Preview, inboxExcerpt), excerpt(item.Answer, inboxExcerpt)
	var err error
	item.At, err = time.Parse(time.RFC3339Nano, date)
	return item, err
}

func changeInbox(ctx context.Context, tx *sql.Tx, id string, resolve bool) (InboxItem, error) {
	result, err := tx.ExecContext(ctx, `
UPDATE inbox_items SET opened=1,resolved=(resolved OR ? OR kind='delivery')
WHERE message_id=? AND (NOT opened OR (NOT resolved AND (? OR kind='delivery')))`, resolve, id, resolve)
	if err != nil {
		return InboxItem{}, err
	}
	item, err := inboxItem(ctx, tx, id)
	if err != nil {
		return InboxItem{}, err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed > 0 {
		err = addEvent(ctx, tx, item.ChannelID, "inbox.updated", item)
	}
	return item, err
}

func (s *Store) OpenInbox(ctx context.Context, id string) (InboxItem, error) {
	return writeValue(ctx, s, func(tx *sql.Tx) (InboxItem, error) {
		return changeInbox(ctx, tx, id, false)
	})
}
