package bench

import (
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// Computer is one that can take work, as it is right now.
type Computer struct {
	ID, Name, System string // ID is store.MainComputer for this one; System is a GOOS
	Bench            Bench
	Reachable        bool
	Seen             time.Time    // when it was last reached
	Access           store.Access // what its owner allows there; the main computer goes by the project's own
	Servers          []string     // names of the MCP servers its workers can use; the main computer goes by the project's own
	Broken           []string     // revisions of the project's MCP servers that don't start there
	NoPrograms       []string     // names of programs that the app couldn't install there a short while ago
	Providers        []string     // signed in there
	Room             float64      // how many more tasks it has room for, see the function Room
	Small            bool         // it has less memory in all than a task takes
	Disk             bool         // it has enough free space for another copy
}

// Computers lists the computers that share the work, the main one first. When
// what agents may use on one changes, it has the store ask again what can be
// worked on there (AskAllAgain).
type Computers interface {
	List() []Computer
	Listed() <-chan struct{} // closes when List gives something else than room
	// Trying shows that an agent finds out whether a computer can do a
	// project's work, until done is called.
	Trying(projectID, computerID string) (done func())
	// Clean forgets the work on other computers whose folder isn't among these.
	Clean(live []string)
}
