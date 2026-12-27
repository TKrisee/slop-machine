package store

import (
	"errors"
	"runtime"
	"slices"
)

// Access is what a project's agents may use on this computer. Each level adds
// to the one before.
type Access int

const (
	AccessLow    Access = iota // the project, in their sandbox
	AccessMedium               // the operator's programs too; they still write only in their own folders
	AccessHigh                 // the operator's home folder too, with its sign-ins
	AccessFull                 // everything the operator can: nothing limits where they write
)

var accessNames = []string{"low", "medium", "high", "full"}

// Programs reports whether agents get the app's tool for commands outside the
// CLIs' sandbox. Claude Code has no sandbox on Windows, so there they always
// do: it runs them behind the app's own fence.
func (a Access) Programs() bool { return a >= AccessMedium || runtime.GOOS == "windows" }

func (a Access) MarshalText() ([]byte, error) { return []byte(accessNames[a]), nil }

func (a *Access) UnmarshalText(text []byte) error {
	level := slices.Index(accessNames, string(text))
	if level < 0 {
		return errors.New("no such access level")
	}
	*a = Access(level)
	return nil
}

// The level is kept in two columns: how far outside the sandbox (0, 1, or 2
// without a fence), and the home folder.
const accessSQL = `CASE WHEN checks_outside_sandbox THEN checks_outside_sandbox+use_home_folder ELSE 0 END`

func (a Access) columns() (outside, home int) {
	return []int{0, 1, 1, 2}[a], []int{0, 0, 1, 1}[a]
}

// accessKinds are the cards that ask for a level.
var accessKinds = map[string]Access{
	"workerCommandsOutsideSandbox": AccessMedium, "useHomeFolder": AccessHigh, "fullAccess": AccessFull,
}
