package platform

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// ProgramsWriting names the programs that have files under the folders open
// for writing, such as an editor with the project in it. Those of this app
// and what it started don't count. It asks lsof, and without that, as on
// Windows, it names none: there the system itself keeps open files.
func ProgramsWriting(ctx context.Context, folders []string) []string {
	return programsWriting(ctx, folders, os.Getpid())
}

func programsWriting(ctx context.Context, folders []string, self int) []string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "lsof", "-w", "-n", "-P", "+c", "0", "-F", "pRcan")
	cmd.Env = append(os.Environ(), "LC_ALL=en_US.UTF-8") // or it writes accented letters as codes
	out, _ := cmd.Output()                               // it fails when a single process can't be read
	folders = slices.Clone(folders)
	for i, folder := range folders {
		if real, err := filepath.EvalSymlinks(folder); err == nil {
			folders[i] = real
		}
	}
	type program struct {
		parent int
		name   string
		writes bool
	}
	programs := map[int]*program{}
	now, writing := &program{}, false
	for line := range strings.Lines(string(out)) {
		field, value := line[0], strings.TrimSuffix(line[1:], "\n")
		switch field {
		case 'p':
			pid, _ := strconv.Atoi(value)
			now, writing = &program{}, false
			programs[pid] = now
		case 'R':
			now.parent, _ = strconv.Atoi(value)
		case 'c':
			now.name = value
		case 'a':
			writing = value == "w" || value == "u"
		case 'n':
			now.writes = now.writes || writing && slices.ContainsFunc(folders, func(folder string) bool {
				return strings.HasPrefix(value, folder+string(filepath.Separator))
			})
		}
	}
	// A program's helpers aren't named beside it.
	var names []string
	for pid, p := range programs {
		if !p.writes {
			continue
		}
		name, ours := p.name, false
		for up := pid; programs[up] != nil && up != programs[up].parent; up = programs[up].parent {
			ours = ours || up == self
			if programs[up].writes {
				name = programs[up].name
			}
		}
		if !ours {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.CompactFunc(names, func(a, b string) bool { return strings.HasPrefix(b, a) })
}

// EndPrograms ends what an agent left behind in a folder that is to go, and names
// it: a program that runs in there, or whose command names something in there. One
// that started a session of its own isn't in the agent's Group. Whoever started it
// has ended by then. What still has a program above it, such as an agent at work or
// a terminal of the operator's, isn't left behind.
func EndPrograms(ctx context.Context, folder string) (names []string) {
	folders := []string{folder}
	if real, err := filepath.EvalSymlinks(folder); err == nil && real != folder {
		folders = append(folders, real)
	}
	plain := func(path string) string { return strings.ToLower(filepath.ToSlash(path)) + "/" }
	self := int32(os.Getpid())
	all, _ := process.ProcessesWithContext(ctx)
	running, parents := map[int32]*process.Process{}, map[int32]int32{} // parents are of those in the folder
	for _, p := range all {
		running[p.Pid] = p
		at, _ := p.CwdWithContext(ctx) // it fails for the programs of others
		command, _ := p.CmdlineSliceWithContext(ctx)
		if p.Pid != self && slices.ContainsFunc(folders, func(folder string) bool {
			return at != "" && Inside(folder, at) || slices.ContainsFunc(command, func(word string) bool { return strings.Contains(plain(word), plain(folder)) })
		}) {
			parents[p.Pid], _ = p.PpidWithContext(ctx)
		}
	}
	for pid := range parents {
		above := pid
		for range parents { // Windows gives the number of one that has ended to another
			above = cmp.Or(parents[above], above)
		}
		over := running[above]
		if above == pid || above == self {
			continue
		}
		if above != 1 && over != nil {
			if name, _ := over.NameWithContext(ctx); name != "systemd" { // which takes them in on Linux
				continue
			}
		}
		name, _ := running[pid].NameWithContext(ctx)
		if running[pid].KillWithContext(ctx) == nil {
			names = append(names, name)
		}
	}
	return names
}
