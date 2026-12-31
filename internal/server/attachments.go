package server

import (
	"archive/zip"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/store"
)

func (s *Server) attachment(w http.ResponseWriter, r *http.Request) {
	a, content, err := s.Store.OpenAttachment(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	defer content.Close()
	disposition := "inline"
	if r.URL.Query().Get("download") == "1" || a.MIME == "application/octet-stream" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Type", a.MIME)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": a.Name}))
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'self'")
	http.ServeContent(w, r, a.Name, time.Time{}, content)
}

// openFolder shows the folder that a message has a button for.
func (s *Server) openFolder(w http.ResponseWriter, r *http.Request) {
	message, err := s.Store.Message(r.Context(), r.PathValue("id"))
	if err == nil && message.Folder == "" {
		err = store.ErrNotFound
	}
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.showFolder(w, r, message.Folder, "This folder isn't there any more. It was moved or deleted.")
}

func (s *Server) openDebugLogs(w http.ResponseWriter, r *http.Request) {
	s.showFolder(w, r, debug.Folder(), "There are no debug logs yet.")
}

func (s *Server) showFolder(w http.ResponseWriter, r *http.Request, folder, missing string) {
	if _, err := os.Stat(folder); err != nil {
		writeError(w, http.StatusConflict, missing)
		return
	}
	if err := s.OpenFolder(r.Context(), folder); err != nil {
		s.Logger.Error("could not open a folder", "error", err)
		writeError(w, http.StatusConflict, "Could not open the folder.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// collection sends the files a message collects as one zip archive.
func (s *Server) collection(w http.ResponseWriter, r *http.Request) {
	message, err := s.Store.Message(r.Context(), r.PathValue("id"))
	if err == nil && len(message.Collection) == 0 {
		err = store.ErrNotFound
	}
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "Collection " + message.At.Local().Format("2006-01-02 15.04") + ".zip"}))
	archive := zip.NewWriter(w)
	for i, file := range message.Collection {
		_, content, err := s.Store.OpenAttachment(r.Context(), file.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue // its message was deleted
		}
		var part io.Writer
		if err == nil { // pictures and videos are compressed already
			part, err = archive.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("%02d %s", i+1, file.Name), Method: zip.Store, Modified: message.At})
		}
		if err == nil {
			_, err = io.Copy(part, content)
			_ = content.Close()
		}
		if err != nil {
			s.Logger.Error("could not send a collection of files", "error", err)
			panic(http.ErrAbortHandler) // so the browser doesn't keep half of it as whole
		}
	}
	_ = archive.Close()
}

func (s *Server) listAttachments(ctx context.Context, query url.Values) (any, error) {
	offset, limit, err := from(query)
	if err != nil {
		return nil, err
	}
	return s.Store.ListAttachments(ctx, query.Get("projectId"), query.Get("images") == "1", offset, limit)
}

// from reads which part of a list the page asks for.
func from(query url.Values) (offset, limit int, err error) {
	offset, offsetErr := strconv.Atoi(cmp.Or(query.Get("offset"), "0"))
	limit, limitErr := strconv.Atoi(cmp.Or(query.Get("limit"), "50"))
	if offsetErr != nil || limitErr != nil {
		return 0, 0, store.ErrInvalid
	}
	return offset, limit, nil
}

func (s *Server) uploadAttachment(w http.ResponseWriter, r *http.Request) {
	form, ok := s.readUpload(w, r)
	if !ok {
		return
	}
	channel, files := r.PostFormValue("channelId"), form.File["file"]
	if channel == "" || len(files) == 0 {
		s.writeStoreError(w, store.ErrInvalid)
		return
	}
	if files[0].Size > store.MaxAttachmentBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "File exceeds the upload limit")
		return
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	file, err := uploaded(files[0])
	if err != nil {
		s.writeStoreError(w, store.ErrInvalid)
		return
	}
	name := files[0].Filename
	typ, kind := store.AttachmentType(name, file)
	a, err := s.Store.SaveAttachment(r.Context(), channel, name, typ, kind, file)
	s.writeResult(w, map[string]any{"ok": true, "attachment": a}, err)
}

// readUpload reads a multipart body of at most one attachment's size. Large files
// wait on the disk until the request is over, not in memory. When the body is
// refused it answers the request itself.
func (s *Server) readUpload(w http.ResponseWriter, r *http.Request) (*multipart.Form, bool) {
	const limit = store.MaxAttachmentBytes + 64<<10
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(5 * time.Minute)) // it can come from a slow drive
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	err := r.ParseMultipartForm(1 << 20)
	var oversize *http.MaxBytesError
	switch {
	case errors.As(err, &oversize), errors.Is(err, multipart.ErrMessageTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "File exceeds the upload limit")
	case err != nil:
		s.writeStoreError(w, store.ErrInvalid)
	default:
		return r.MultipartForm, true
	}
	return nil, false
}

func uploaded(header *multipart.FileHeader) ([]byte, error) {
	file, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data := make([]byte, header.Size)
	_, err = io.ReadFull(file, data)
	return data, err
}
