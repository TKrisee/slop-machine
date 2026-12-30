package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Most that an agent's search shows. A report can be long, and is often old.
const (
	maxFound        = 40
	maxFoundReports = 5
)

// Found is what a search turned up: messages and reports, oldest first, and how
// many there are of each in all.
type Found struct {
	Messages                []Message
	Reports                 []Report
	AllMessages, AllReports int
}

// Report is what a worker wrote about its part when a turn ended.
type Report struct {
	Message
	Part Part
}

// Find looks something up in the project chat for an agent, in all that agents see
// of a message (chatLine in internal/project): its number, who wrote it and to whom,
// its text and detail, and the names of its files. With reports it finds the workers'
// too, of every milestone. Of too many it shows the latest, first those that say it in
// their text.
func (s *Store) Find(ctx context.Context, projectID, find string, reports bool) (found Found, err error) {
	// The app has one connection, and rows come much faster when nobody can cancel them.
	lines, err := queryAll(context.WithoutCancel(ctx), s.db, func(row scanner) (l seen, err error) {
		err = row.Scan(&l.id, &l.report, &l.number, &l.at, &l.from, &l.to, &l.text, &l.more)
		for _, text := range []*string{&l.from, &l.to, &l.text, &l.more} {
			*text = strings.ToLower(*text)
		}
		return l, err
	}, `
SELECT m.id,c.part_id IS NOT NULL,CASE WHEN c.part_id IS NULL THEN '#'||m.seq ELSE '' END,m.created_at,
CASE WHEN m.author_kind='operator' THEN 'Customer' WHEN m.kind='delivery' THEN 'Delivered'
 WHEN m.kind='question' AND m.author_kind='app' THEN 'Question to the customer' ELSE m.author_name END,
coalesce((SELECT json_extract(CAST(data AS TEXT),'$.name') FROM project_members WHERE id=json_extract(CAST(m.interaction AS TEXT),'$.TargetMemberID')),''),
CASE WHEN `+pressOfM+` THEN '/stop /pause /pause-now pause now /resume'
 ELSE coalesce((SELECT json_extract(CAST(data AS TEXT),'$.title')||': ' FROM project_parts WHERE id=c.part_id),'')||m.body END,
coalesce((SELECT group_concat(name,' ') FROM attachments WHERE message_id=`+sentOfM+`),'')||' '||m.detail
FROM messages m JOIN channels c ON c.id=m.channel_id
WHERE c.project_id=? AND (`+chatOfM+` OR ? AND c.part_id IS NOT NULL AND m.author_kind='worker') ORDER BY m.seq`, projectID, reports)
	if err != nil {
		return found, err
	}
	find = strings.ToLower(strings.TrimSpace(find))
	messages, written := matching(lines, find, false), matching(lines, find, true)
	found.AllMessages, found.AllReports = len(messages), len(written)
	if found.Messages, err = s.latest(ctx, messages, maxFound); err != nil {
		return found, err
	}
	latest, err := s.latest(ctx, written, maxFoundReports)
	if err != nil {
		return found, err
	}
	for _, message := range latest {
		part, err := readRecord[Part](s.db.QueryRowContext(ctx, "SELECT data FROM project_parts WHERE id=?", message.ThreadOf))
		if err != nil {
			return found, err
		}
		found.Reports = append(found.Reports, Report{message, part})
	}
	return found, s.readBy(ctx, found.Messages)
}

// seen is what agents see of a message, or of a report, which has no number, in small
// letters. More is what comes with the text: the names of its files, and the detail.
type seen struct {
	id, number, at, from, to, text, more string
	report                               bool
}

// matching are the messages, or the reports, that have what someone looks for as it is
// written, those that say it in their text last. When none has, they are those with
// all of its words, also the time's.
func matching(lines []seen, find string, reports bool) (ids []string) {
	name := strings.TrimPrefix(find, "@")
	fits := make([][]string, 4)
	for _, l := range lines {
		how := 0
		switch {
		case l.report != reports:
			continue
		case l.isNumber(find):
			how = 3
		case l.from == name || l.to == name || strings.Contains(l.text, find):
			how = 2
		case strings.Contains(l.more, find):
			how = 1
		}
		fits[how] = append(fits[how], l.id)
	}
	if ids = slices.Concat(fits[1:]...); len(ids) != 0 {
		return ids
	}
	words := strings.Fields(find)
	for _, l := range lines {
		if l.report != reports {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, l.at)
		line := fmt.Sprintf("%s %s: %s → %s: %s %s", strings.ToLower(at.Local().Format("2 Jan 15:04")), l.from, l.from, l.to, l.text, l.more)
		if !slices.ContainsFunc(words, func(word string) bool { return !l.isNumber(word) && !strings.Contains(line, word) }) {
			ids = append(ids, l.id)
		}
	}
	return ids
}

func (l seen) isNumber(text string) bool { return l.number == "#"+strings.TrimPrefix(text, "#") }

// latest reads the last few of these messages, oldest first.
func (s *Store) latest(ctx context.Context, ids []string, limit int) ([]Message, error) {
	return queryMessages(ctx, s.db, "WHERE m.id IN (SELECT value FROM json_each(CAST(? AS TEXT))) ORDER BY m.seq", asJSON{ids[max(0, len(ids)-limit):]})
}
