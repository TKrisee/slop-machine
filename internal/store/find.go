package store

import (
	"context"
	"strconv"
	"strings"
)

// Most that an agent's search shows, and how many of them may have only some of the
// words: each one takes room in what the agent can keep in mind. A report can be
// long, and is often old.
const (
	maxFound, maxLoose               = 40, 10
	maxFoundReports, maxLooseReports = 5, 1
)

// Found is what a search turned up: messages and reports, best first, and how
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

// Find looks something up in the project chat for an agent, in what agents see of
// it. With reports it finds the workers' too, of every milestone.
func (s *Store) Find(ctx context.Context, projectID, find string, reports bool) (found Found, err error) {
	find = strings.TrimSpace(find)
	number, _ := strconv.ParseInt(strings.TrimPrefix(find, "#"), 10, 64)
	messages, all, err := s.matching(ctx, find, number, maxLoose, 0, maxFound, "c.project_id=? AND "+chatOfM, projectID)
	if err != nil {
		return found, err
	}
	found.AllMessages = all
	if found.Messages, err = queryMessages(ctx, s.db, inOrder, idsOf(messages)); err != nil {
		return found, err
	}
	if reports {
		written, all, err := s.matching(ctx, find, number, maxLooseReports, 0, maxFoundReports, "c.project_id=? AND c.part_id IS NOT NULL AND m.author_kind='worker'", projectID)
		if err != nil {
			return found, err
		}
		found.AllReports = all
		best, err := queryMessages(ctx, s.db, inOrder, idsOf(written))
		if err != nil {
			return found, err
		}
		for _, message := range best {
			part, err := readRecord[Part](s.db.QueryRowContext(ctx, "SELECT data FROM project_parts WHERE id=?", message.ThreadOf))
			if err != nil {
				return found, err
			}
			found.Reports = append(found.Reports, Report{message, part})
		}
	}
	return found, s.readBy(ctx, found.Messages)
}
