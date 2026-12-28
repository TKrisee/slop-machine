package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/platform"
	"mvdan.cc/sh/moreinterp/coreutils"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

func init() {
	if len(os.Args) < 2 || os.Args[1] != internalArg {
		return
	}
	// Without a console its commands would open windows, but they would run.
	_ = platform.HiddenConsole()
	err := run(os.Args[2:])
	if status, ok := interp.IsExitStatus(err); ok {
		os.Exit(int(status))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sh:", err)
		os.Exit(2)
	}
	os.Exit(0)
}

// run takes sh's own arguments: options such as -euo pipefail, then -c and a
// line, a script or neither for standard input, then the script's arguments.
func run(args []string) error {
	var settings []string
	command := false
	for len(args) > 0 && len(args[0]) > 1 && strings.ContainsRune("-+", rune(args[0][0])) {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			continue // bash's own, such as --login and --norc
		}
		for _, flag := range arg[1:] {
			switch flag {
			case 'c':
				command = true
			case 'i', 'l', 's': // the same here with or without
			case 'o':
				if len(args) == 0 {
					return errors.New("-o needs a name")
				}
				settings, args = append(settings, arg[:1]+"o", args[0]), args[1:]
			default:
				settings = append(settings, arg[:1]+string(flag))
			}
		}
	}
	var source io.Reader = os.Stdin
	name := "sh"
	switch {
	case command && len(args) == 0:
		return errors.New("-c needs a command")
	case command:
		source, args = strings.NewReader(args[0]), args[1:]
		if len(args) > 0 {
			args = args[1:] // $0
		}
	case len(args) > 0:
		name = args[0]
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		defer file.Close()
		source, args = file, args[1:]
	}
	tools := addGitTools()
	program, err := syntax.NewParser().Parse(source, name)
	if err != nil {
		return err
	}
	runner, err := interp.New(interp.StdIO(os.Stdin, os.Stdout, os.Stderr),
		interp.Params(append(append(settings, "--"), args...)...),
		interp.CallHandler(func(ctx context.Context, args []string) ([]string, error) {
			if slices.Equal(args, []string{"pwd", "-W"}) { // Git Bash's, for the folder as C:/folder
				args = []string{"echo", filepath.ToSlash(interp.HandlerCtx(ctx).Dir)}
			}
			return args, nil
		}),
		interp.ExecHandlers(full(tools), coreutils.ExecHandler, nested))
	if err != nil {
		return err
	}
	return runner.Run(context.Background(), program)
}

// addGitTools makes head, tail, grep, sed and the other Unix tools found that
// come with Git for Windows, whose installer leaves them out of PATH, and
// returns their folder. They are last there: some have the name of a tool a
// build needs, such as link. A limited command brings its own.
func addGitTools() string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, "msys-2.0.dll")); err == nil {
			return dir
		}
	}
	tools := gitTools()
	if tools != "" {
		_ = os.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+tools)
	}
	return tools
}

// full runs Git's own tool where this shell's lacks common options, such as
// find's -maxdepth, or where Windows has another program of that name.
func full(tools string) func(interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
		return func(ctx context.Context, args []string) error {
			switch args[0] {
			case "cat", "cp", "find", "ls", "mv", "sort", "xargs":
				if tool := filepath.Join(tools, args[0]+".exe"); tools != "" {
					if _, err := os.Stat(tool); err == nil {
						args = append([]string{tool}, args[1:]...)
					}
				}
			}
			return next(ctx, args)
		}
	}
}

// gitTools is the folder that Git has them in.
func gitTools() string {
	git, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	// git.exe is in cmd or bin, or one deeper, as in ucrt64/bin.
	for _, root := range []string{filepath.Dir(filepath.Dir(git)), filepath.Dir(filepath.Dir(filepath.Dir(git)))} {
		tools := filepath.Join(root, "usr", "bin")
		if _, err := os.Stat(filepath.Join(tools, "tail.exe")); err == nil {
			return tools
		}
	}
	return ""
}

// CopyGitTools makes dir a copy of Git's Unix tools for commands that the fence
// limits, and returns where Git has them and where the copy does. Those tools
// share an object with all others from the same folder. When one that isn't
// limited has made it, such as an open Git Bash, limited ones may not use it and
// crash.
func CopyGitTools(dir string) (from, to string, err error) {
	if from = gitTools(); from == "" {
		return "", "", nil
	}
	to = filepath.Join(dir, "usr", "bin")
	if err = os.RemoveAll(dir); err == nil {
		err = errors.Join(os.MkdirAll(filepath.Join(dir, "tmp"), 0o700), os.CopyFS(to, os.DirFS(from))) // bash looks for a /tmp
	}
	if err != nil {
		return "", "", errors.Join(err, os.RemoveAll(dir))
	}
	return from, to, nil
}

// nested runs sh and bash with this shell too.
func nested(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(ctx context.Context, args []string) error {
		if name := strings.TrimSuffix(filepath.Base(args[0]), ".exe"); name == "sh" || name == "bash" {
			self, err := os.Executable()
			if err != nil {
				return err
			}
			args = append([]string{self, internalArg}, args[1:]...)
		}
		err := next(ctx, args)
		// The interpreter keeps 8 of an exit code's 32 bits, and panics when
		// they make a failure look like success.
		if status, ok := interp.IsExitStatus(err); ok && status == 0 {
			err = interp.NewExitStatus(1)
		}
		return err
	}
}
