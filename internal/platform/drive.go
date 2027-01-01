package platform

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
)

// Drive is a drive of the app's own. All that is on it is in one file, which
// grows with it. On Windows the file system of such a drive lets copies of a
// file share their content, which that of C: can't.
type Drive struct {
	Folder string `json:"-"`    // the file's, which has nothing else of the app's than its notes on the drive
	Root   string `json:"root"` // such as W:\
	Mark   string `json:"mark"` // in a file on the drive, as another one can get its letter
	GB     int    `json:"gb"`   // how large it can get
}

const driveMark, driveFolder = "Slop Machine.txt", "copies"

// Copies is the folder on it for the app, which only this user can open.
func (d Drive) Copies() string { return filepath.Join(d.Root, driveFolder) }

func (d Drive) file() string { return filepath.Join(d.Folder, "drive.vhdx") }

// Made reports whether there is a file for it, whatever its state.
func (d Drive) Made() bool {
	_, err := os.Lstat(d.file())
	return err == nil
}

// There reports whether it can be used now.
func (d Drive) There() bool {
	mark, err := os.ReadFile(filepath.Join(d.Root, driveMark))
	return err == nil && d.Mark != "" && string(mark) == d.Mark
}

// Others names what somebody else has put on it.
func (d Drive) Others() (names []string) {
	entries, _ := os.ReadDir(d.Root)
	for _, entry := range entries {
		if name := entry.Name(); !slices.Contains([]string{driveMark, driveFolder, "System Volume Information", "$RECYCLE.BIN"}, name) {
			names = append(names, name)
		}
	}
	return names
}

// SystemDrives makes them, where the system can.
type SystemDrives struct{}

// Full reports that nothing new is to begin on the drive.
func (SystemDrives) Full(d Drive) bool {
	usage, err := Disk(d.Root)
	return err == nil && usage.Free < usage.Floor
}

// ErrNotAllowed says that the operator, or nobody, answered the system's question.
var ErrNotAllowed = errors.New("Windows didn't get your permission")
