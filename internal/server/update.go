package server

import (
	"context"
	"net/http"

	"github.com/TKrisee/slop-machine/internal/update"
)

// UpdateChecker reports whether a newer release is published, and installs it.
type UpdateChecker interface {
	Status(context.Context) update.Status
	Check(context.Context) update.Status
	Install()
	Hurry()
	Cancel()
}

// updateStatus answers with what is known of the newest release after do, if any.
func (s *Server) updateStatus(w http.ResponseWriter, r *http.Request, do func()) {
	if do != nil {
		do()
	}
	status := s.Updates.Status(r.Context())
	if status.Current == "" {
		status.Current, _ = AppVersion()
	}
	writeJSON(w, http.StatusOK, status)
}
