package server

import (
	"context"

	"github.com/TKrisee/slop-machine/internal/store"
)

// Computers is the connection between this computer and the others. What it
// has to remember it saves with the store (SaveComputer, SetMainComputer).
// The errors the operator reads are store.ComputerError.
type Computers interface {
	// View is everything the pages show of the computers, as it is now.
	View() store.ComputersView
	// Changed closes when View gives something else.
	Changed() <-chan struct{}

	// Add lets one more computer join for a while, with the code in View.
	// StopAdding ends that.
	Add(context.Context) error
	StopAdding()
	// Remove ends the connection to a computer and forgets it. Its tasks
	// start again on another one.
	Remove(ctx context.Context, id string) error

	// Limit says how much of a computer agents may use.
	Limit(ctx context.Context, id string, limits store.Limits) error

	// Join makes this computer belong to the one at address. Leave ends that,
	// also when the main computer can't be reached.
	Join(ctx context.Context, address, code string) error
	Leave(context.Context) error

	// ChangeDrive has this computer "make" a drive of its own for the agents'
	// copies, or not ("no"), bring it "back", or "undo" it.
	ChangeDrive(want string) error
}

func (s *Server) computersView() *store.ComputersView {
	if s.Computers == nil {
		return nil
	}
	view := s.Computers.View()
	return &view
}

// withComputers runs one change. The page hears of it through the stream.
func (s *Server) withComputers(change func(Computers) error) (any, error) {
	if s.Computers == nil {
		return nil, store.ErrUnsupported
	}
	if err := change(s.Computers); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) addComputer(ctx context.Context, _ struct{}) (any, error) {
	return s.withComputers(func(c Computers) error { return c.Add(ctx) })
}

func (s *Server) stopAdding(context.Context, struct{}) (any, error) {
	return s.withComputers(func(c Computers) error { c.StopAdding(); return nil })
}

func (s *Server) removeComputer(ctx context.Context, in struct {
	ID string `json:"id"`
}) (any, error) {
	return s.withComputers(func(c Computers) error { return c.Remove(ctx, in.ID) })
}

func (s *Server) limitComputer(ctx context.Context, in struct {
	ID string `json:"id"`
	store.Limits
}) (any, error) {
	return s.withComputers(func(c Computers) error { return c.Limit(ctx, in.ID, in.Limits) })
}

func (s *Server) joinComputer(ctx context.Context, in struct {
	Address string `json:"address"`
	Code    string `json:"code"`
}) (any, error) {
	return s.withComputers(func(c Computers) error { return c.Join(ctx, in.Address, in.Code) })
}

func (s *Server) leaveComputer(ctx context.Context, _ struct{}) (any, error) {
	return s.withComputers(func(c Computers) error { return c.Leave(ctx) })
}

func (s *Server) changeDrive(_ context.Context, in struct {
	Do string `json:"do"`
}) (any, error) {
	return s.withComputers(func(c Computers) error { return c.ChangeDrive(in.Do) })
}

// checkComputer has an agent there look again whether it can work on a
// project.
func (s *Server) checkComputer(ctx context.Context, in struct {
	ProjectID  string `json:"projectId"`
	ComputerID string `json:"computerId"`
}) (any, error) {
	return map[string]bool{"ok": true}, s.Store.AskAgain(ctx, in.ProjectID, in.ComputerID)
}
