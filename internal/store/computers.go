package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"
)

// Several computers can work together. One is the main one: it has the chat,
// the plan and the projects. The others belong to it and do tasks for it.
const (
	RoleMain     = "main"
	RoleHelper   = "helper" // belongs to a main computer, or is about to
	MainComputer = "main"   // the main computer's ID, on itself
	// AnyProject stands for every project of the main computer. On one that
	// belongs to it, workers can use all the MCP servers it has.
	AnyProject = "*"
)

// Computer is one of the others, as this one remembers it.
type Computer struct {
	ID      string `json:"id"` // the fingerprint of its key
	Name    string `json:"name"`
	System  string `json:"system"`            // as in runtime.GOOS
	Address string `json:"address,omitempty"` // of the main computer, for those that belong to it
}

// Readiness is what an agent on a computer found out about working on a
// project there.
type Readiness struct {
	Ready   bool      `json:"ready"`
	Missing string    `json:"missing,omitempty"` // in the agent's words. The operator reads them on the main computer
	At      time.Time `json:"at"`
}

// ComputersView is what is known of the computers at this moment.
type ComputersView struct {
	// Computers has this one first, with MainComputer as its ID, and on a main
	// computer the others after it.
	Computers []ComputerNow `json:"computers"`
	// Adding is there while a code is shown for one more.
	Adding *Invitation `json:"adding,omitempty"`
	// Main is the computer that this one belongs to.
	Main *ComputerNow `json:"main,omitempty"`
}

// ComputerNow is a computer and what it does.
type ComputerNow struct {
	Computer
	State    string            `json:"state"`
	Since    time.Time         `json:"since,omitzero"`     // of being away
	Version  string            `json:"version"`            // of the app there
	Problem  string            `json:"problem,omitempty"`  // why it couldn't get this computer's version
	Accounts map[string]string `json:"accounts,omitempty"` // that its agents work with, by provider, as people know them
	Differ   []string          `json:"differ,omitempty"`   // the providers with another account than on this one
	Busy     *Busy             `json:"busy,omitempty"`     // nil until it is measured
	Work     []Work            `json:"work,omitempty"`
	Trying   []string          `json:"trying,omitempty"` // the projects, by ID, that it finds out about now
	// NoServers are the names of the MCP servers that don't start there.
	NoServers []string `json:"noServers,omitempty"`
	Drive     *Drive   `json:"drive,omitempty"` // nil when there is none, and none to offer
}

// Drive is how a computer that helps stands with a drive of its own for the
// agents' copies.
type Drive struct {
	State   string `json:"state"`
	Root    string `json:"root"`              // such as W:\
	GB      int    `json:"gb"`                // how large it can get
	Problem string `json:"problem,omitempty"` // why the last step didn't work
}

const (
	DriveOffer    = "offer"    // it could have one
	DriveDeclined = "declined" // the operator said not now, or took it away
	DriveAsking   = "asking"   // the system asks the operator, and does it then
	DriveOn       = "on"       // new work has its folders there
	DriveMissing  = "missing"  // work has its folders there, and it isn't there
	DriveLeaving  = "leaving"  // only work that began before still has
	DriveUnused   = "unused"   // it is made, and nothing is on it
)

// The states of a computer.
const (
	ComputerConnected    = "connected"
	ComputerConnecting   = "connecting"
	ComputerAway         = "away"
	ComputerOutdated     = "outdated" // the two don't have the same version of the app
	ComputerOtherAccount = "account"  // Codex or Claude works with another account there
	ComputerRemoved      = "removed"  // of the main one: it has removed this computer
	ComputerNoDrive      = "drive"    // it can't get at its folders, see Drive
)

// Busy is how much of a computer is in use, in percent, and how much there is.
type Busy struct {
	Processor int    `json:"processor"`
	Memory    int    `json:"memory"`
	Small     bool   `json:"small,omitempty"` // it has less memory in all than a task takes
	Cores     int    `json:"cores"`
	MemoryGB  int    `json:"memoryGB"`
	Limits    Limits `json:"limits"`
	Agents    int    `json:"agents"` // of the processor, what the agents and everything they started use
}

// Limits is how much of a computer the agents and what they start may use; 0 is all.
type Limits struct {
	Cores    int `json:"cores"`
	MemoryGB int `json:"memoryGB"`
}

// Of is what that is of a computer with so many cores and bytes of memory.
func (l Limits) Of(cores int, memory uint64) (int, uint64) {
	if l.Cores > 0 {
		cores = min(cores, l.Cores)
	}
	if l.MemoryGB > 0 {
		memory = min(memory, uint64(l.MemoryGB)<<30)
	}
	return cores, memory
}

// Work is one agent at work on a computer.
type Work struct {
	Project string    `json:"project"` // its name
	Who     string    `json:"who"`     // the agent's name
	Doing   string    `json:"doing"`
	Since   time.Time `json:"since,omitzero"`
}

// Invitation is what the operator types on a computer to add it.
type Invitation struct {
	Addresses []string  `json:"addresses"`
	Code      string    `json:"code"`
	Until     time.Time `json:"until"`
}

// ComputerError is why something with the computers didn't work, in words the
// operator reads.
type ComputerError string

func (e ComputerError) Error() string { return string(e) }

const (
	ErrWrongCode    ComputerError = "This isn't the code that the main computer shows. Check it and try again."
	ErrCodeOver     ComputerError = "This code doesn't work any more. Press “Add a computer” on the main computer for a new one."
	ErrNobodyThere  ComputerError = "Nothing answers at this address. Check that the main computer still shows the code. If it shows another address, try that one."
	ErrOtherNetwork ComputerError = "This address isn't in your own network. Both computers have to be in the same home or office network."
	ErrOtherVersion ComputerError = "The two computers have different versions of Slop Machine. About shows which. Put the newer one on both, then try again."
	ErrNotThere     ComputerError = "This computer can't be reached now. Try again once it is connected."
	ErrInUse        ComputerError = "A computer that has projects or other computers has to stay a main one."
	ErrBelongs      ComputerError = "This computer belongs to another one. Disconnect it first."
	ErrNotNow       ComputerError = "This doesn't work at the moment. Look at what the page says now."
)

// SaveComputer remembers a computer that belongs to this one, or its new name.
func (s *Store) SaveComputer(ctx context.Context, computer Computer) error {
	return s.changeComputers(ctx, func(settings *Settings) error {
		if computer.ID == "" || computer.ID == MainComputer || computer.Name == "" || settings.Role == RoleHelper {
			return ErrInvalid
		}
		settings.Role = RoleMain
		if i := settings.computer(computer.ID); i >= 0 {
			settings.Computers[i] = computer
		} else {
			settings.Computers = append(settings.Computers, computer)
		}
		return nil
	})
}

// SaveSystem remembers which system a computer has. It never adds one, as the
// computer says this itself, maybe while it is being removed.
func (s *Store) SaveSystem(ctx context.Context, id, system string) error {
	return s.changeComputers(ctx, func(settings *Settings) error {
		i := settings.computer(id)
		if i < 0 {
			return ErrNotFound
		}
		settings.Computers[i].System = system
		return nil
	})
}

// RemoveComputer forgets it and what was found out there. The projects that
// ran only there run wherever they can again.
func (s *Store) RemoveComputer(ctx context.Context, id string) error {
	return s.changeComputers(ctx, func(settings *Settings) error {
		i := settings.computer(id)
		if i < 0 {
			return ErrNotFound
		}
		settings.Computers = slices.Delete(settings.Computers, i, i+1)
		for project, on := range settings.ProjectComputers {
			if on == id {
				delete(settings.ProjectComputers, project)
			}
		}
		settings.askAllAgain(id)
		return nil
	})
}

// SetMainComputer remembers the one that this computer belongs to, or with nil
// that there is none.
func (s *Store) SetMainComputer(ctx context.Context, main *Computer) error {
	return s.changeComputers(ctx, func(settings *Settings) error {
		if main != nil && (settings.Role != RoleHelper || main.ID == "" || main.Name == "") {
			return ErrInvalid
		}
		settings.MainComputer = main
		return nil
	})
}

// ProjectReadiness is what is known of a project on the other computers, by
// computer. One without an entry hasn't been asked.
func (s *Store) ProjectReadiness(ctx context.Context, projectID string) (map[string]Readiness, error) {
	settings, err := s.Settings(ctx)
	return settings.ProjectReadiness[projectID], err
}

// SaveReadiness remembers whether a computer can work on a project.
func (s *Store) SaveReadiness(ctx context.Context, projectID, computerID string, found Readiness) error {
	return s.changeComputers(ctx, func(settings *Settings) error {
		found.Missing = excerpt(found.Missing, 300)
		if settings.computer(computerID) < 0 || found.Ready != (found.Missing == "") {
			return ErrInvalid
		}
		if settings.ProjectReadiness[projectID] == nil {
			settings.ProjectReadiness[projectID] = map[string]Readiness{}
		}
		settings.ProjectReadiness[projectID][computerID] = found
		return nil
	}, projectID)
}

// AskAgain forgets what was found out about a project on a computer, so an
// agent there looks again.
func (s *Store) AskAgain(ctx context.Context, projectID, computerID string) error {
	return s.changeComputers(ctx, func(settings *Settings) error {
		if settings.computer(computerID) < 0 {
			return ErrNotFound
		}
		delete(settings.ProjectReadiness[projectID], computerID)
		return nil
	}, projectID)
}

// AskAllAgain does that for every project, when what agents may use on the
// computer has changed.
func (s *Store) AskAllAgain(ctx context.Context, computerID string) error {
	return s.changeComputers(ctx, func(settings *Settings) error {
		settings.askAllAgain(computerID)
		return nil
	})
}

func (s *Settings) askAllAgain(computerID string) {
	for _, found := range s.ProjectReadiness {
		delete(found, computerID)
	}
}

func (s *Settings) computer(id string) int {
	return slices.IndexFunc(s.Computers, func(c Computer) bool { return c.ID == id })
}

// changeComputers changes what the settings say of the computers, for projects
// that are there, and has the scheduler look again.
func (s *Store) changeComputers(ctx context.Context, change func(*Settings) error, projects ...string) error {
	err := s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range projects {
			if _, _, err := lookupProjectChannel(ctx, tx, id); err != nil {
				return err
			}
		}
		settings, err := readSettings(ctx, tx)
		before, _ := json.Marshal(settings)
		if err == nil {
			err = change(&settings)
		}
		if err != nil {
			return err
		}
		if after, _ := json.Marshal(settings); bytes.Equal(before, after) {
			return nil // another computer can say the same again and again
		}
		if err := writeSettings(ctx, tx, settings); err != nil {
			return err
		}
		return addEvent(ctx, tx, ShopID, "settings.updated", settings)
	})
	if err == nil {
		s.wakeForAccess()
	}
	return err
}

// setRole makes this the main computer or one that belongs to another. The
// projects stay where they are, so a computer that has some can't change.
func setRole(ctx context.Context, tx *sql.Tx, settings *Settings, role string) error {
	switch role {
	case settings.Role:
		return nil
	case RoleMain:
		if settings.MainComputer != nil {
			return ErrBelongs
		}
	case RoleHelper:
		var projects int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM projects").Scan(&projects); err != nil {
			return err
		}
		if projects+len(settings.Computers) != 0 {
			return ErrInUse
		}
	default:
		return ErrInvalid
	}
	settings.Role = role
	return nil
}

// setProjectComputers names the computer that does all of a project's tasks.
// Without one the app chooses among those that can.
func setProjectComputers(ctx context.Context, tx *sql.Tx, settings *Settings, change map[string]string) error {
	for id, computer := range change {
		if _, _, err := lookupProjectChannel(ctx, tx, id); err != nil {
			return err
		}
		switch {
		case computer == "":
			delete(settings.ProjectComputers, id)
		case computer == MainComputer || settings.computer(computer) >= 0:
			settings.ProjectComputers[id] = computer
		default:
			return ErrInvalid
		}
	}
	return nil
}
