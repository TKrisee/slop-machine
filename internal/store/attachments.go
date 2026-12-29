package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const MaxAttachmentBytes = 50_000_000
const MaxAttachments = 10

type Attachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mime"`
	Size int    `json:"size"`
	Kind string `json:"kind"`
	URL  string `json:"url"`
	// Path is where a file is that the operator wrote about instead of sending
	// it. It stays there, and the database has the whole path for its name.
	Path string `json:"path,omitempty"`
}

// place splits the name that the database has.
func (a *Attachment) place() {
	if filepath.IsAbs(a.Name) {
		a.Path, a.Name = a.Name, filepath.Base(a.Name)
	}
}

type AttachmentEntry struct {
	Attachment
	MessageID  string    `json:"messageId"`
	ChannelID  string    `json:"channelId"`
	At         time.Time `json:"at"`
	AuthorName string    `json:"authorName"`
}

type AttachmentPage struct {
	Attachments []AttachmentEntry `json:"attachments"`
	Total       int               `json:"total"`
}

func (s *Store) SaveAttachment(ctx context.Context, channel, name, mime, kind string, data []byte) (Attachment, error) {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == ".." || strings.TrimSpace(name) == "" || len(name) > 240 || strings.ContainsAny(name, "\r\n\x00") || len(data) > MaxAttachmentBytes {
		return Attachment{}, ErrInvalid
	}
	return s.saveAttachment(ctx, channel, Attachment{Name: name, MIME: mime, Kind: kind, Size: len(data)}, data)
}

func (s *Store) saveAttachment(ctx context.Context, channel string, a Attachment, data []byte) (Attachment, error) {
	return writeValue(ctx, s, func(tx *sql.Tx) (Attachment, error) {
		c, err := lookupChannel(ctx, tx, channel)
		if err != nil {
			return Attachment{}, err
		}
		if c.Kind == "thread" {
			_, c, err = lookupProjectChannel(ctx, tx, c.ProjectID)
			if err != nil {
				return Attachment{}, err
			}
		}
		return insertAttachment(ctx, tx, c.ID, a, data, nil, nil)
	})
}

func insertAttachment(ctx context.Context, tx *sql.Tx, channel string, a Attachment, data []byte, message, position any) (Attachment, error) {
	a.ID = "attachment-" + rand.Text()
	a.URL = "/api/attachments/" + a.ID
	_, err := tx.ExecContext(ctx, "INSERT INTO attachments(id,channel_id,name,mime,kind,size,data,message_id,position) VALUES(?,?,?,?,?,?,?,?,?)",
		a.ID, channel, cmp.Or(a.Path, a.Name), a.MIME, a.Kind, a.Size, data, message, position)
	return a, err
}

func claimAttachment(ctx context.Context, tx *sql.Tx, channel, messageID, id string, position int) (Attachment, error) {
	var a Attachment
	err := tx.QueryRowContext(ctx, `
UPDATE attachments SET message_id=?,position=? WHERE id=? AND channel_id=? AND message_id IS NULL
RETURNING id,name,mime,size,kind`, messageID, position, id, channel).
		Scan(&a.ID, &a.Name, &a.MIME, &a.Size, &a.Kind)
	a.URL = "/api/attachments/" + a.ID
	a.place()
	return a, recordError(err)
}

// ProjectDir is the folder for what the app writes down for a project's agents.
func (s *Store) ProjectDir(projectID string) string {
	digest := sha256.Sum256([]byte(projectID))
	return filepath.Join(s.ContextDir, "project-"+hex.EncodeToString(digest[:]))
}

// AttachmentPath is where a file from a project's chat is once its agents have it.
func (s *Store) AttachmentPath(projectID string, a Attachment) string {
	return cmp.Or(a.Path, filepath.Join(s.ProjectDir(projectID), "files", a.ID, a.Name))
}

// AttachmentContent reads all of a file.
func (s *Store) AttachmentContent(ctx context.Context, id string) (Attachment, []byte, error) {
	a, content, err := s.OpenAttachment(ctx, id)
	if err != nil {
		return a, nil, err
	}
	defer content.Close()
	data, err := io.ReadAll(content)
	return a, data, err
}

// OpenAttachment opens a file from the database, or where GiveAttachment put it
// or the operator has it. One that isn't there any more is ErrNotFound.
func (s *Store) OpenAttachment(ctx context.Context, id string) (a Attachment, content io.ReadSeekCloser, err error) {
	var data []byte
	var project string
	err = s.db.QueryRowContext(ctx, `
SELECT a.id,a.name,a.mime,a.size,a.kind,a.data,coalesce(c.project_id,'')
FROM attachments a JOIN channels c ON c.id=a.channel_id LEFT JOIN messages m ON m.id=a.message_id
WHERE a.id=? AND (m.id IS NULL OR NOT m.deleted)`, id).
		Scan(&a.ID, &a.Name, &a.MIME, &a.Size, &a.Kind, &data, &project)
	a.URL = "/api/attachments/" + a.ID
	if err != nil {
		return a, nil, recordError(err)
	}
	if a.place(); a.Path == "" && len(data) == a.Size {
		return a, inMemory{bytes.NewReader(data)}, nil
	}
	file, err := os.Open(s.AttachmentPath(project, a))
	if errors.Is(err, os.ErrNotExist) {
		return a, nil, ErrNotFound
	}
	return a, file, err
}

type inMemory struct{ *bytes.Reader }

func (inMemory) Close() error { return nil }

// CopyAttachment puts a file from another chat into this one, for a message there.
func (s *Store) CopyAttachment(ctx context.Context, channel string, a Attachment) (Attachment, error) {
	if a.Path != "" {
		return s.saveAttachment(ctx, channel, a, []byte{})
	}
	a, data, err := s.AttachmentContent(ctx, a.ID)
	if err != nil {
		return a, err
	}
	return s.saveAttachment(ctx, channel, a, data)
}

// GiveAttachment puts a file's content at AttachmentPath, for the project's
// agents to open. When it came with a message in the project's own chat it
// leaves the database, so that it is stored once. One that the operator only
// wrote about stays where it is.
func (s *Store) GiveAttachment(ctx context.Context, projectID string, a Attachment) error {
	if a.Path != "" {
		return nil
	}
	s.filesMu.Lock()
	defer s.filesMu.Unlock()
	var data []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM attachments WHERE id=?", a.ID).Scan(&data)
	if err != nil || len(data) < a.Size {
		return recordError(err) // or it has moved
	}
	path := s.AttachmentPath(projectID, a)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// No agent finds half a file there, as when the disk is full.
	half := path + ".half"
	file, err := os.OpenFile(half, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(half))
	}
	if err = os.Rename(half, path); err == nil {
		_, err = s.db.ExecContext(ctx, "UPDATE attachments SET data=x'' WHERE id=? AND channel_id IN (SELECT id FROM channels WHERE project_id=?)", a.ID, projectID)
	}
	return err
}

func (s *Store) ListAttachments(ctx context.Context, projectID string, images bool, offset, limit int) (AttachmentPage, error) {
	if projectID == "" || offset < 0 || !validLimit(limit) {
		return AttachmentPage{}, ErrInvalid
	}
	const wanted = `
FROM attachments a JOIN messages m ON m.id=a.message_id JOIN channels c ON c.id=m.channel_id
WHERE c.project_id=? AND NOT m.deleted AND (a.kind='image')=?`
	var page AttachmentPage
	if err := s.db.QueryRowContext(ctx, `SELECT count(*)`+wanted, projectID, images).Scan(&page.Total); err != nil {
		return page, err
	}
	var err error
	page.Attachments, err = queryAll(ctx, s.db, func(row scanner) (AttachmentEntry, error) {
		var a AttachmentEntry
		var date string
		if err := row.Scan(&a.ID, &a.Name, &a.MIME, &a.Size, &a.Kind, &a.URL, &a.MessageID, &a.ChannelID, &date, &a.AuthorName); err != nil {
			return a, err
		}
		a.place()
		var err error
		a.At, err = time.Parse(time.RFC3339Nano, date)
		return a, err
	}, `
SELECT a.id,a.name,a.mime,a.size,a.kind,'/api/attachments/'||a.id,m.id,m.channel_id,m.created_at,m.author_name`+wanted+`
ORDER BY m.seq DESC,a.position LIMIT ? OFFSET ?`, projectID, images, limit, offset)
	return page, err
}

// played has the videos and sounds that browsers play, by file extension.
var played = map[string]string{
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/mp4", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".wav": "audio/wav", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".flac": "audio/flac",
}

// AttachmentType classifies operator uploads and checked worker files.
func AttachmentType(name string, data []byte) (string, string) {
	detected, extension := http.DetectContentType(data), strings.ToLower(filepath.Ext(name))
	switch detected {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/x-icon":
		return detected, "image"
	case "application/pdf":
		return detected, "pdf"
	case "application/zip", "application/x-gzip":
		return "application/octet-stream", "archive"
	}
	if media := played[extension]; media != "" && !strings.HasPrefix(detected, "text/") {
		kind, _, _ := strings.Cut(media, "/")
		return media, kind
	}
	if strings.HasPrefix(detected, "text/") {
		switch extension {
		case ".csv":
			return "text/plain; charset=utf-8", "csv"
		case ".go", ".ts", ".tsx", ".js", ".json", ".html", ".css", ".xml", ".sh", ".py", ".rb", ".rs":
			return "text/plain; charset=utf-8", "code"
		default:
			return "text/plain; charset=utf-8", "text"
		}
	}
	return "application/octet-stream", "other"
}
