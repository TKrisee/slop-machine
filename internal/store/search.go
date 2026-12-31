package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

type SearchHit struct {
	MessageID string    `json:"messageId"`
	ChannelID string    `json:"channelId"`
	ProjectID string    `json:"projectId,omitempty"`
	ThreadOf  string    `json:"threadOf,omitempty"`
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
	Snippet   string    `json:"snippet"`
	File      string    `json:"file,omitempty"`
	Commit    string    `json:"commit,omitempty"`
	Named     bool      `json:"named,omitempty"` // the one whose number was searched for
}

type SearchPage struct {
	Hits []SearchHit `json:"hits"`
	Next int         `json:"next,omitempty"` // the offset of the next page
}

// Search finds what was written, the best match first. A message's number, such as
// #12, finds that message before those that mention it. The number of a pressed
// answer, which has no row of its own in the chat, finds its question.
func (s *Store) Search(ctx context.Context, query, projectID string, offset, limit int) (SearchPage, error) {
	query = strings.TrimSpace(query)
	if len(query) > 200 || offset < 0 || !validLimit(limit) {
		return SearchPage{}, ErrInvalid
	}
	page := SearchPage{Hits: []SearchHit{}}
	if query == "" {
		return page, nil
	}
	var number int64
	if digits, found := strings.CutPrefix(query, "#"); found {
		number, _ = strconv.ParseInt(digits, 10, 64)
		if err := s.db.QueryRowContext(ctx, `
SELECT q.seq FROM messages m JOIN messages q ON q.id=json_extract(CAST(m.interaction AS TEXT),'$.Action.sourceMessageId')
WHERE m.seq=? AND json_extract(CAST(m.interaction AS TEXT),'$.Action.optionId') IS NOT NULL`, number).Scan(&number); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return SearchPage{}, err
		}
	}
	found, all, err := s.matching(ctx, query, number, math.MaxInt32, offset, limit, `(?='' OR c.project_id=?) AND NOT m.deleted AND NOT coalesce(`+pressOfM+`,0)
AND json_extract(CAST(m.interaction AS TEXT),'$.Action.optionId') IS NULL AND (m.seq=? OR `+firstHere+`)`, projectID, projectID, number)
	if err != nil {
		return SearchPage{}, err
	}
	page.Hits, err = queryAll(ctx, s.db, func(row scanner) (SearchHit, error) {
		var hit SearchHit
		var date string
		var at int
		if err := row.Scan(&hit.MessageID, &hit.ChannelID, &hit.ProjectID, &hit.ThreadOf, &hit.Kind, &date, &at, &hit.Named, &hit.Commit, &hit.File); err != nil {
			return hit, err
		}
		hit.Snippet = strings.Join(strings.Fields(found[at].snippet), " ")
		var err error
		hit.At, err = time.Parse(time.RFC3339Nano, date)
		return hit, err
	}, `
SELECT m.id,m.channel_id,coalesce(c.project_id,''),coalesce(c.part_id,''),
m.kind,m.created_at,found.key,m.seq=?,
coalesce(json_extract(m.card,'$.commit'),''),
coalesce((SELECT name FROM attachments a WHERE a.message_id=`+sentOfM+` ORDER BY instr(lower(a.name),lower(?))=0,a.position LIMIT 1),
  (SELECT value FROM json_each(m.card,'$.changedFiles') WHERE instr(lower(value),lower(?))>0 LIMIT 1),'')
FROM messages m JOIN channels c ON c.id=m.channel_id `+inOrder, number, query, query, idsOf(found))
	if offset+len(found) < all {
		page.Next = offset + len(found)
	}
	return page, err
}
