package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/TKrisee/slop-machine/internal/platform"
	"mvdan.cc/sh/moreinterp/coreutils"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// runtimeFile is in the folder of every Unix tool that comes with Git.
const runtimeFile = "msys-2.0.dll"

var drive = regexp.MustCompile(`^/[A-Za-z](/|$)`)

// onDrive turns /c/folder, as Git Bash writes it, into C:/folder.
func onDrive(path string) string {
	if !drive.MatchString(path) {
		return path
	}
	return strings.ToUpper(path[1:2]) + ":/" + strings.TrimPrefix(path[2:], "/")
}

var folder = regexp.MustCompile(`[A-Za-z]:[\\/][^:]*|[^:]+`)

// folders turns a PATH that a script put together with colons, as it works in Git
// Bash, into one with semicolons: PATH="/c/tools:$PATH". /usr/bin has Git's tools.
func folders(path, tools string) string {
	var all []string
	for _, some := range strings.Split(path, ";") {
		dirs := []string{some}
		if !strings.Contains(some, `"`) {
			dirs = folder.FindAllString(some, -1)
		}
		for _, dir := range dirs {
			if dir == "/usr/bin" || dir == "/bin" {
				dir = tools
			}
			all = append(all, onDrive(dir))
		}
	}
	return strings.Join(all, ";")
}

// setPath is the line that corrects PATH, or nothing.
func setPath(env expand.Environ, tools string) string {
	path := env.Get("PATH").String()
	right := folders(path, tools)
	quoted, err := syntax.Quote(right, syntax.LangBash)
	if right == path || err != nil {
		return ""
	}
	return "PATH=" + quoted
}

// found corrects PATH in the script before a program is looked up.
func found(tools string) func(interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
		return func(ctx context.Context, args []string) error {
			at := interp.HandlerCtx(ctx)
			if set := setPath(at.Env, tools); set != "" {
				_ = at.Builtin(ctx, []string{"eval", set})
			}
			return next(ctx, args)
		}
	}
}

// lookup is one of the shell's own commands that look in PATH, after set.
func lookup(set string, args []string) ([]string, error) {
	for _, arg := range args {
		quoted, err := syntax.Quote(arg, syntax.LangBash)
		if err != nil {
			return nil, err
		}
		set += " " + quoted
	}
	return []string{"eval", set}, nil
}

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
	if err == nil {
		err = possible(program)
	}
	if err != nil {
		return err
	}
	runner, err := interp.New(interp.StdIO(os.Stdin, os.Stdout, os.Stderr),
		interp.Params(append(append(settings, "--"), args...)...),
		interp.CallHandler(func(ctx context.Context, args []string) ([]string, error) {
			if set := setPath(interp.HandlerCtx(ctx).Env, tools); set != "" && len(args) > 1 && slices.Contains([]string{"command", "type", "source", ".", "exec"}, args[0]) {
				return lookup(set+";", args)
			}
			// What works in Git Bash: /c/folder for a program, a redirect and
			// with cd, and pwd -W for the folder as C:/folder. In its own name
			// cmd.exe takes a slash for an option.
			args[0] = filepath.FromSlash(onDrive(args[0]))
			if slices.Equal(args, []string{"pwd", "-W"}) {
				args = []string{"echo", filepath.ToSlash(interp.HandlerCtx(ctx).Dir)}
			} else if args[0] == "cd" && len(args) > 1 {
				args[len(args)-1] = onDrive(args[len(args)-1])
			}
			return args, nil
		}),
		interp.OpenHandler(func(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
			return interp.DefaultOpenHandler()(ctx, onDrive(path), flag, perm)
		}),
		interp.ExecHandlers(found(tools), full(tools), coreutils.ExecHandler, nested, unix))
	if err != nil {
		return err
	}
	return runner.Run(context.Background(), program)
}

// possible refuses what the interpreter can't do on Windows. It would go on
// without it, and diff <(a) <(b) would find no difference.
func possible(program *syntax.File) (err error) {
	syntax.Walk(program, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.ProcSubst:
			err = errors.New("<(...) and >(...) don't work here, so nothing was run; write to a file first")
		case *syntax.Redirect:
			if node.N != nil && !slices.Contains([]string{"0", "1", "2"}, node.N.Value) {
				err = fmt.Errorf("%s can't be redirected here, only 0, 1 and 2, so nothing was run", node.N.Value)
			}
		}
		return err == nil
	})
	return err
}

// addGitTools makes head, tail, grep, sed and the other Unix tools found that
// come with Git for Windows, whose installer leaves them out of PATH, and
// returns their folder. They are last there: some have the name of a tool a
// build needs, such as link. A limited command brings its own.
func addGitTools() string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, runtimeFile)); err == nil {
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
			case "mktemp":
				args = inItsFolder(args, interp.HandlerCtx(ctx).Dir)
			}
			return next(ctx, args)
		}
	}
}

// inItsFolder names the folder of mktemp's template by itself, as this shell's
// mktemp takes only the end of a name there: mktemp -d "$TMPDIR/x.XXXXXX". Git's
// would answer with paths that only its own tools know.
func inItsFolder(args []string, dir string) []string {
	last := len(args) - 1
	folder, name := filepath.Split(onDrive(args[last]))
	named := func(arg string) bool { return strings.HasPrefix(arg, "-p") || strings.HasPrefix(arg, "--tmpdir") }
	if folder == "" || !strings.Contains(name, "XXX") || slices.ContainsFunc(args, named) {
		return args
	}
	if !filepath.IsAbs(folder) {
		folder = filepath.Join(dir, folder)
	}
	return append(slices.Clone(args[:last]), "-p", folder, name)
}

// unix starts Git's tools and others of their kind. When another program does,
// their runtime reads the command line as if somebody had typed it at a prompt:
// it fills in *, ? and {} and takes single quotes out, except in double quotes.
// So each argument gets some.
func unix(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(ctx context.Context, args []string) error {
		at := interp.HandlerCtx(ctx)
		path, err := interp.LookPathDir(at.Dir, at.Env, args[0])
		if err == nil {
			_, err = os.Stat(filepath.Join(filepath.Dir(path), runtimeFile))
		}
		if err != nil {
			return next(ctx, args)
		}
		line := `"` + path + `"`
		for _, arg := range args[1:] {
			line += ` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(arg) + `"`
		}
		cmd := exec.CommandContext(ctx, path)
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
		cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = at.Dir, at.Stdin, written(at.Stdout), written(at.Stderr)
		env := map[string]string{}
		for name, value := range at.Env.Each { // the newest value of one comes last
			delete(env, name)
			if value.Exported && value.Kind == expand.String {
				env[name] = value.String()
			}
		}
		for name, value := range env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		err = cmd.Run()
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			return interp.ExitStatus(exit.ExitCode())
		}
		return err
	}
}

// written has this process write to a file for the program. Git's tools take
// one that Go has opened with >> for one they may not write to, and sed doesn't
// even say so.
func written(to io.Writer) io.Writer {
	if file, ok := to.(*os.File); ok {
		if info, err := file.Stat(); err == nil && info.Mode().IsRegular() {
			return struct{ io.Writer }{file}
		}
	}
	return to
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
// limits, and returns the folder they are in. Those tools share an object with
// all others from the same folder. When one that isn't limited has made it,
// such as an open Git Bash, limited ones may not use it and crash.
func CopyGitTools(dir string) (string, error) {
	from := gitTools()
	if from == "" {
		return "", nil
	}
	to := filepath.Join(dir, "usr", "bin")
	err := os.RemoveAll(dir)
	if err == nil {
		err = errors.Join(os.MkdirAll(filepath.Join(dir, "tmp"), 0o700), os.CopyFS(to, os.DirFS(from))) // bash looks for a /tmp
	}
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}
	return to, nil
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
