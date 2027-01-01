package server

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"

	"github.com/TKrisee/slop-machine/internal/store"
)

type LaunchController interface {
	Launch(context.Context, store.LaunchTarget) (store.LaunchResult, error)
	Stop(projectID string)
	Status(projectID string) store.LaunchResult
}

// applyLive adds what the running program knows about a project.
func (s *Server) applyLive(ctx context.Context, project *store.Project) {
	if s.OnTheWay != nil {
		project.FolderBehind, project.NotOnline = s.OnTheWay(project.ID)
		if !project.PushAllowed {
			project.NotOnline = ""
		}
	}
	state := s.Launches.Status(project.ID)
	if target, err := s.Store.ProjectLaunchTarget(ctx, project.ID); err == nil {
		project.Launch = target.Preview()
	} else if state.Running { // from an earlier delivery, or a folder that has left: it can still be stopped
		project.Launch = &store.LaunchPreview{Kind: "run"}
	} else {
		return
	}
	project.Launch.Running, project.Launch.URL = state.Running, state.URL
}

func (s *Server) launch(w http.ResponseWriter, r *http.Request) {
	s.projectLaunchMu.Lock()
	defer s.projectLaunchMu.Unlock()

	var input struct {
		ProjectID string `json:"projectId"`
	}
	if !decodeBody(w, r, &input) {
		return
	}
	stop := r.URL.Path == "/api/launch/stop"
	target, err := s.Store.ProjectLaunchTarget(r.Context(), input.ProjectID)
	if err != nil && !stop {
		s.writeStoreError(w, err)
		return
	}
	if !stop {
		pending, err := s.Store.ProjectRemovalPending(r.Context(), input.ProjectID)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if pending {
			writeError(w, http.StatusConflict, "This project is queued for removal.")
			return
		}
	}
	var state store.LaunchResult
	if stop {
		s.Launches.Stop(input.ProjectID)
	} else if state, err = s.Launches.Launch(r.Context(), target); err != nil {
		if errors.Is(err, store.ErrUnsupported) || errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) {
			s.writeStoreError(w, err)
		} else if target.Spec.Kind == "open" && errors.Is(err, fs.ErrNotExist) {
			writeError(w, http.StatusConflict, path.Base(target.Spec.Path)+" isn't in your project folder any more. It was moved or deleted. Ask for it again in the chat.")
		} else {
			s.Logger.Error("project launch operation failed", "error", err)
			problem := "Could not open or run the delivered project."
			if target.Spec.Kind == "open" { // such as on a computer without a screen
				file, _ := target.File()
				problem = "Could not open it on the main computer. It is there in " + filepath.Dir(file)
			}
			writeError(w, http.StatusConflict, problem)
		}
		return
	}
	if err := s.Store.NotifyProject(context.WithoutCancel(r.Context()), input.ProjectID); err != nil {
		s.Logger.Error("could not update project launch status", "error", err)
	}
	writeJSON(w, http.StatusOK, struct {
		OK bool `json:"ok"`
		store.LaunchResult
	}{true, state})
}
