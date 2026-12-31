package store

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"
)

// The words of all messages, for searching, are a full-text table of SQLite's own. It is in the
// connection's temporary database, so the saved one has no trace of it: the first search
// after a start makes it, and triggers note what changes for the next one.
const makeWords = `
CREATE VIRTUAL TABLE temp.words USING fts5(text,files,more,who,tokenize='porter unicode61 remove_diacritics 2');
CREATE TABLE temp.unread_words(seq INTEGER PRIMARY KEY);
CREATE TEMP TRIGGER words_written AFTER INSERT ON main.messages BEGIN INSERT OR IGNORE INTO unread_words VALUES(new.seq); END;
CREATE TEMP TRIGGER words_changed AFTER UPDATE OF body,detail,card ON main.messages BEGIN INSERT OR IGNORE INTO unread_words VALUES(new.seq); END;
CREATE TEMP TRIGGER words_gone AFTER DELETE ON main.messages BEGIN INSERT OR IGNORE INTO unread_words VALUES(old.seq); END;
INSERT INTO unread_words SELECT seq FROM messages;`

// readWords brings that table up to date. A report has its part's title before it.
const readWords = `
DELETE FROM temp.words WHERE rowid IN (SELECT seq FROM temp.unread_words);
INSERT INTO temp.words(rowid,text,files,more,who) SELECT m.seq,
coalesce((SELECT json_extract(CAST(data AS TEXT),'$.title')||': ' FROM project_parts WHERE id=c.part_id),'')||m.body,
coalesce((SELECT group_concat(name||CASE kind WHEN 'video' THEN ' video clip recording' WHEN 'image' THEN ' image picture photo screenshot'
 WHEN 'audio' THEN ' audio sound' ELSE '' END,char(10)) FROM attachments WHERE message_id=` + sentOfM + `),''),
m.detail||char(10)||coalesce((SELECT group_concat(value,char(10)) FROM json_tree(CAST(m.card AS TEXT)) WHERE type='text'),''),
CASE WHEN m.author_kind='operator' THEN 'Customer' WHEN m.kind='delivery' THEN 'Delivered'
 WHEN m.kind='question' AND m.author_kind='app' THEN 'Question to the customer' ELSE m.author_name END
||' '||coalesce((SELECT json_extract(CAST(data AS TEXT),'$.name') FROM project_members WHERE id=json_extract(CAST(m.interaction AS TEXT),'$.TargetMemberID')),'')
||' '||ltrim(strftime('%d ',m.created_at,'localtime'),'0')||substr('JanFebMarAprMayJunJulAugSepOctNovDec',3*strftime('%m',m.created_at,'localtime')-2,3)||strftime(' %H:%M',m.created_at,'localtime')
||CASE WHEN ` + pressOfM + ` THEN ' /stop /pause /pause-now pause now /resume' ELSE '' END
FROM messages m JOIN channels c ON c.id=m.channel_id WHERE m.seq IN (SELECT seq FROM temp.unread_words);
DELETE FROM temp.unread_words;`

// match is a message that a search found, and where its text says so: the words that
// match stand between the characters 2 and 3.
type match struct{ id, snippet string }

// matching finds messages by what they say, and by their files, cards, people and
// time. First comes the one with that number, then those with the same words in the
// same order, the newest first, and then the others by how much their words say: rare
// ones more than common ones. A message needs only one of the words, but no more than
// loose of those that don't have them all are found. where is which messages may be
// found, about m in channel c. It also says how many there are in all.
func (s *Store) matching(ctx context.Context, find string, number int64, loose, offset, limit int, where string, args ...any) (found []match, all int, err error) {
	quoted := func(text string) string { return `"` + strings.ReplaceAll(text, `"`, `""`) + `"` }
	phrase, words := `""`, []string{`""`} // which find nothing
	if number == 0 {
		phrase = quoted(find)
		words = strings.FieldsFunc(find, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("/,;", r) })
		words = slices.DeleteFunc(words, func(word string) bool { return !strings.ContainsFunc(word, isWord) })
		words = words[:min(len(words), 40)] // of a whole message, its beginning is enough
		for i, word := range words {
			words[i] = quoted(word)
		}
	}
	either := cmp.Or(strings.Join(words, " OR "), `""`)
	// A search that is given up would end the connection, and the table with it.
	ctx = context.WithoutCancel(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var made bool
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM temp.sqlite_schema WHERE name='words'").Scan(&made); err != nil {
		return nil, 0, err
	}
	if !made {
		if _, err := tx.ExecContext(ctx, makeWords); err != nil {
			return nil, 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, readWords); err != nil {
		return nil, 0, err
	}
	args = slices.Concat([]any{either, find, cmp.Or(strings.Join(words, " AND "), `""`), "{text files who} : " + phrase, number}, args, []any{loose, limit, offset, either, find})
	found, err = queryAll(ctx, tx, func(row scanner) (m match, err error) {
		return m, row.Scan(&m.id, &all, &m.snippet)
	}, `
WITH hits AS (SELECT seq,min(score) AS score,max(how) AS how FROM (
 SELECT rowid AS seq,bm25(words,3.0,4.0,1.0,0.5) AS score,0 AS how FROM words WHERE words MATCH ?
 UNION ALL SELECT rowid,0,1 FROM words WHERE instr(lower(text||char(10)||files||char(10)||more),lower(?))>0
 UNION ALL SELECT rowid,0,1 FROM words WHERE words MATCH ?
 UNION ALL SELECT rowid,0,2 FROM words WHERE words MATCH ?
 UNION ALL SELECT ?,0,3) GROUP BY seq),
allowed AS (SELECT m.id,m.seq,how,CASE WHEN how<2 THEN score*CASE m.author_kind WHEN 'operator' THEN 1.3 ELSE 1 END END AS score
 FROM hits JOIN messages m ON m.seq=hits.seq JOIN channels c ON c.id=m.channel_id WHERE `+where+`),
placed AS (SELECT *,row_number() OVER (PARTITION BY how=0 ORDER BY score,seq DESC) AS place FROM allowed),
best AS (SELECT id,seq,count(*) OVER () AS found FROM placed WHERE how>0 OR place<=?
 ORDER BY how=3 DESC,how=2 DESC,score,seq DESC LIMIT ? OFFSET ?)
SELECT id,found,coalesce((SELECT snippet(words,0,char(2),char(3),'…',28) FROM words WHERE words MATCH ? AND rowid=best.seq),
 (SELECT CASE WHEN at>0 THEN substr(text,max(1,at-60),min(at-1,60))||char(2)||substr(text,at,long)||char(3)||substr(text,at+long,100) ELSE substr(text,1,160) END
  FROM (SELECT text,instr(lower(text),lower(what)) AS at,length(what) AS long FROM words,(SELECT ? AS what) WHERE rowid=best.seq)))
FROM best`, args...)
	if err != nil {
		return nil, 0, err
	}
	return found, all, tx.Commit()
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// inOrder are the messages m of a search, best first, for a query that ends with it.
const inOrder = "JOIN json_each(CAST(? AS TEXT)) found ON found.value=m.id ORDER BY found.key"

func idsOf(found []match) asJSON {
	ids := make([]string, len(found))
	for i, m := range found {
		ids[i] = m.id
	}
	return asJSON{ids}
}
