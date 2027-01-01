package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/TKrisee/slop-machine/internal/backup"
	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/launch"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/remote"
	"github.com/TKrisee/slop-machine/internal/server"
	"github.com/TKrisee/slop-machine/internal/skills"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/update"
	"github.com/TKrisee/slop-machine/internal/workspace"
	"github.com/TKrisee/slop-machine/seed"
	"github.com/TKrisee/slop-machine/web"
)

func main() {
	if asked, code := platform.DriveStep(os.Args[1:]); asked {
		os.Exit(code)
	}
	dataDirectory := flag.String("data-dir", "", "data directory (default: user configuration directory/SlopMachine)")
	noBrowser := flag.Bool("no-browser", false, "print a one-use link to the page instead of opening a browser")
	enableAgentRuns := flag.Bool("enable-agent-runs", fullApp, "run agents on project requests in this app data directory")
	loginLaunch := flag.Bool("login-launch", false, "resume saved projects without opening a browser at login")

	computersAt := flag.String("computers-at", "", "address and port where other computers reach this one (default: port 47810 in the local network). With 127.0.0.1 only copies of the app on this computer can, for a test")
	debugLogs := flag.Bool("debug", false, "write the debug logs in this run, whatever the settings say")
	version := flag.Bool("version", false, "print the version and end")
	var updated restart
	flag.IntVar(&updated.port, "updated-port", 0, "set by the app when it has updated itself: the port of the page that waits for it")
	flag.StringVar(&updated.problem, "update-problem", "", "set by the app when an update failed: what the page says about it")

	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if *version {
		version, _ := server.AppVersion()
		fmt.Println(version)
		return
	}
	beside(func() {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		if err := runWithOptions(ctx, *dataDirectory, *noBrowser, *enableAgentRuns, *loginLaunch, *debugLogs, *computersAt, updated, credential.NewSystem()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	})
}

// beside runs the app. On a Mac that is beside the main thread, which has the
// icon in the menu bar.
var beside = func(run func()) { run() }

// The menu of the app's icon, on a Mac and on Windows.
const openLabel, stopLabel = "Open Slop Machine", "Stop Slop Machine"

func runWithOptions(ctx context.Context, dataDirectory string, noBrowser, enableAgentRuns, loginLaunch, debugLogs bool, computersAt string, updated restart, credentials credential.Backend) (err error) {
	ctx, quit := context.WithCancel(ctx)
	defer quit()
	if dataDirectory == "" {
		configDirectory, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("locate data directory: %w", err)
		}
		dataDirectory = filepath.Join(configDirectory, "SlopMachine")
	}
	dataDirectory, err = privateDataDirectory(dataDirectory)
	if err != nil {
		return err
	}
	if loginLaunch {
		if err := platform.UseLoginPath(dataDirectory); err != nil {
			slog.Warn("started at login without the last start's PATH", "error", err)
		}
	}
	var updates *update.Installer
	var config server.Config
	var chosen func()          // tells that there is another folder for backups
	var fromBackup atomic.Bool // a backup has arrived
	providers := &providerRuntime{data: dataDirectory}
	port := 0
	defer func() { // after everything below has ended
		if updates != nil && updates.Replaced() {
			err = errors.Join(err, startNew(updates, dataDirectory, port, cmp.Or(config.AgentProblem, providers.noCLI())))
		} else if fromBackup.Load() {
			_, _, startErr := start(updates.Program, restart{port: port})
			err = errors.Join(err, startErr)
		}
	}()
	lock, err := lockDirectory(dataDirectory)
	if errors.Is(err, errInstanceRunning) {
		if loginLaunch || updated.port != 0 {
			return nil
		}
		var token, proof, address string
		if noBrowser {
			token, proof = server.NewLaunchToken()
		}
		if lock, address, err = takeOver(ctx, dataDirectory, build(), proof); err != nil || lock == nil {
			if address != "" {
				printLink(address + server.LaunchFragment + token)
			}
			if err == nil && debugLogs {
				fmt.Fprintln(os.Stderr, "Slop Machine was already running, so --debug changed nothing. Stop it first, or switch Debug logs on in Settings > App & storage.")
			}
			return err
		}
	} else if err != nil {
		return err
	}
	defer lock.Close()
	version, commit := server.AppVersion()
	if err := debug.Open(dataDirectory, version, debugLogs); err != nil {
		return fmt.Errorf("open the debug logs: %w", err)
	}
	if err := backup.Settle(dataDirectory); err != nil {
		return fmt.Errorf("put the backup in its place: %w", err)
	}
	vault := credential.New(credentials, dataDirectory)
	database, err := store.Open(filepath.Join(dataDirectory, "agentchat.sqlite3"), vault)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Close()
	if err := database.ResetPresence(ctx); err != nil {
		return err
	}
	// A locked store can hold this up with a question to the operator. What
	// isn't moved stays where it is until the next start.
	moving, stop := context.WithTimeout(ctx, 15*time.Second)
	if err := database.TakeOverMCPSecrets(moving); err != nil {
		slog.Warn("could not move the MCP secrets to the app's own place in the credential store", "error", err)
	}
	stop()

	prefs, err := database.Settings(ctx)
	if err != nil {
		return err
	}
	if err := debug.Turn(prefs.DebugLogs); err != nil {
		slog.Warn("no debug logs", "error", err)
	}
	listener, err := listenPreview(cmp.Or(updated.port, prefs.Port))
	if err != nil {
		return fmt.Errorf("listen on localhost: %w", err)
	}
	defer listener.Close()
	address := listener.Addr().String()
	port = listener.Addr().(*net.TCPAddr).Port
	oauth := server.NewMCPOAuth(database)
	defer oauth.Close()
	proxy := mcpproxy.New(mcpproxy.Config{SignedIn: oauth.Send})
	defer proxy.Close()
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve app executable: %w", err)
	}
	place, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return fmt.Errorf("resolve app executable: %w", err)
	}
	updates = &update.Installer{Context: ctx, Program: place, Gate: &update.Gate{Step: bench.Step}, Calm: 3 * time.Second, Grace: update.Grace, Hasten: func() {}, Quit: quit, Main: func() (string, bool) { return "", false },
		Working: func() ([]string, time.Time) { return database.Working(update.Held) },
		Checker: update.New(server.Version, func(checkCtx context.Context) bool {
			settings, err := database.Settings(checkCtx)
			return err == nil && settings.CheckUpdates
		})}
	if updated.problem != "" {
		updates.Failed(updated.problem, false)
	}
	platformRuntime := platform.New(platform.Config{Executable: executable, DataDirectory: dataDirectory, ManageLogin: fullApp, AgentRuns: enableAgentRuns})
	defer platformRuntime.Close()
	platformRuntime.KeepAwake(prefs.KeepAwake)
	// The saved choice applies at every start, so a default-on login entry
	// exists and keeps this start's PATH.
	if err := platformRuntime.SetLoginPreference(prefs.StartOnLogin); err != nil {
		slog.Warn("could not apply start on login", "error", err)
	}
	serviceContext, cancelService := context.WithCancel(ctx)
	defer cancelService()
	projectLauncher := launch.New()
	defer projectLauncher.Close()
	builtIn, err := fs.Sub(seed.Files, "skills")
	if err != nil {
		return err
	}
	library, err := skills.Open(dataDirectory, builtIn)
	if err != nil {
		return fmt.Errorf("open the skill library: %w", err)
	}
	providers.database = database
	go providers.watchStorage(serviceContext)
	goOn := make(chan struct{}, 1) // the projects may be worked on here
	if prefs.FromBackup == "" {
		goOn <- struct{}{}
	}
	config = server.Config{
		Store: database, Host: address, Assets: web.Assets(), Logger: slog.Default(), StartPort: prefs.Port,
		Updates: updates, Launches: projectLauncher, MCPOAuth: oauth, MCPProxy: proxy, Skills: library, OpenFolder: platform.OpenWithSystem, Quit: quit,
		ServerTools: (&bench.Config{Store: database, MCPProxy: proxy}).ServerTools,
		UsageView:   providers.usageView,
		RuntimeView: func(ctx context.Context) store.RuntimeView {
			view := providers.view(ctx)
			view.LoginFails = platformRuntime.LoginFails()
			return view
		},
		SettingsChanged: func(_ context.Context, patch store.SettingsPatch, settings store.Settings) error {
			if patch.KeepAwake != nil {
				platformRuntime.KeepAwake(settings.KeepAwake)
			}
			var logs, login error
			if patch.DebugLogs != nil {
				logs = debug.Turn(settings.DebugLogs)
			}
			if patch.StartOnLogin != nil {
				login = platformRuntime.SetLoginPreference(settings.StartOnLogin)
			}
			if patch.BackupFolder != nil && chosen != nil {
				chosen()
			}
			if patch.GoOn {
				select {
				case goOn <- struct{}{}:
				default:
				}
			}
			return errors.Join(logs, login)
		},
	}
	var agentDone chan error
	if enableAgentRuns {
		binding := mcpBinding{proxy: proxy, url: "http://" + address + server.MCPProxyPath, pulls: oauth.GitHubPullRequests(), gitHub: oauth.GitHubToken}
		same := version // on every computer that works together
		if !update.Stable(server.Version) {
			same += " " + commit
		}
		agents, err := openAgentRuns(serviceContext, providers, platformRuntime, library, binding, updates.Gate, remote.Config{Vault: vault, Version: same, Problem: updates.Problem, Listen: computersAt})
		if err != nil {
			if serviceContext.Err() != nil {
				return serviceContext.Err()
			}
			config.AgentProblem = reportAgentStartupProblem(serviceContext, database, err)
		} else {
			updates.Hasten = agents.engine.Hurry
			config.WakeProjects = agents.engine.Wake
			config.Reacted = agents.engine.Reacted
			config.RulesChanged = agents.engine.RulesChanged
			config.RemoveProject = agents.engine.RemoveProject
			config.FolderRemoved = agents.engine.FolderRemoved
			config.UpdateFolder = agents.engine.UpdateFolder
			config.OnTheWay = agents.engine.OnTheWay
			config.Returned = agents.engine.LookOnline
			config.Computers = agents.computers
			config.ServerTools = agents.bench.ServerTools // with those that the app gets
			config.BackUp, chosen = agents.backups.Now, agents.backups.Chosen
			config.Beginning = agents.beginning
			agents.beginning.Restart = func() { fromBackup.Store(true); quit() }
			config.InspectFolder = func(inspectCtx context.Context, path string) (string, string, error) {
				repo, err := agents.workspaces.InspectExisting(inspectCtx, path)
				return repo.Folder, repo.CommonDir, err
			}
			runtimeDone, backupsDone := make(chan struct{}), make(chan struct{})
			go func() { defer close(runtimeDone); providers.monitor(serviceContext) }()
			go func() {
				defer close(backupsDone)
				agents.backups.Run(serviceContext)
				agents.beginning.Wait()
			}()
			updates.Main = func() (string, bool) { return mainVersion(agents.computers, updates.Current) }
			go keepUp(serviceContext, agents.computers, updates)

			done := make(chan error, 1)
			agentDone = done
			go func() {
				defer close(done)
				if prefs.FromBackup != "" { // meanwhile the operator signs in again
					agents.programs.InstallAll(serviceContext)
				}
				select {
				case <-goOn:
					if providers.ready(serviceContext) { // or what waits would fail, and projects would pause
						done <- agents.engine.Run(serviceContext)
					}
				case <-serviceContext.Done():
				}
			}()
			defer func() {
				cancelService()
				<-done
				agents.computers.Close()
				<-runtimeDone
				select {
				case <-backupsDone:
				case <-time.After(10 * time.Second): // a network storage that doesn't answer keeps nothing from ending
				}
				_ = providers.Close()
			}()
		}
	}
	handler := server.New(config)
	localLauncher, err := listenLauncher(dataDirectory)
	if err != nil {
		return fmt.Errorf("listen for local relaunches: %w", err)
	}
	open := func() error { return platform.OpenWithSystem(serviceContext, handler.LaunchURL()) }
	launcherDone := make(chan struct{})
	go func() {
		defer close(launcherDone)
		serveLauncher(serviceContext, localLauncher, dataDirectory, build(), func(proof string) (string, error) {
			if proof != "" {
				return handler.Expect(proof), nil
			}
			return "", open()
		}, quit)
	}()
	defer func() {
		_ = localLauncher.Close()
		<-launcherDone
	}()
	defer showTrayIcon(open, quit)()
	httpServer := &http.Server{
		Handler: debug.Requests(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		IdleTimeout: 60 * time.Second,
		BaseContext: func(net.Listener) context.Context { return serviceContext },
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- httpServer.Serve(listener) }()
	go updates.Run(serviceContext)

	time.AfterFunc(time.Minute, updates.Tidy)
	if updated.port != 0 && prefs.FromBackup == "" {
		go updates.Check(serviceContext) // for the page, which says at once what became of the update
	}
	if updated.port != 0 && updated.problem == "" {
		if err := platform.Replace(filepath.Join(dataDirectory, upName), []byte(cmp.Or(config.AgentProblem, providers.noCLI()))); err != nil {
			return err
		}
	}
	if updated.port != port && (updated.port != 0 || !loginLaunch) {
		url := handler.LaunchURL()
		if noBrowser {
			printLink(url)
			if runtime.GOOS == "linux" { // packaging/linux/open waits for this. On Windows it can be the log
				_ = os.Stdout.Close()
				os.Stdout, _ = os.OpenFile(os.DevNull, os.O_WRONLY, 0)
			}
		} else if err := platform.OpenWithSystem(ctx, url); err != nil {
			slog.Warn("could not open a browser", "error", err)
			printLink(url)
		}
	}

	var agentError error
	select {
	case err := <-serveDone:
		return err
	case agentError = <-agentDone:
	case <-ctx.Done():
	}
	cancelService()
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	if err := httpServer.Shutdown(shutdown); err != nil {
		_ = httpServer.Close()
		return fmt.Errorf("shut down HTTP server: %w", err)
	}
	if err := <-serveDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if agentError != nil && !errors.Is(agentError, context.Canceled) {
		return fmt.Errorf("project engine stopped: %w", agentError)
	}
	return nil
}

func printLink(link string) {
	fmt.Println(linkText(link, os.Getenv("USER"), os.Getenv("SSH_CONNECTION")))
}

// reportAgentStartupProblem tells the operator that agent work is paused and
// returns the notice the app shows.
func reportAgentStartupProblem(ctx context.Context, database *store.Store, startupErr error) string {
	const title = "Agents can’t work"
	message := "Agents can’t work, because Slop Machine couldn’t set something up at its start. Press Stop in Settings, under App & storage, and open Slop Machine again. Chat messages are still saved."
	if errors.Is(startupErr, workspace.ErrGit) {
		message = startupErr.Error()
	}
	slog.Warn("agent work is paused", "error", startupErr)
	if _, err := database.SendAppMessage(ctx, store.AppMessageInput{
		ChannelID: store.ShopID, ClientID: "agent-startup-unavailable",
		Title: title, Text: message, Detail: startupErr.Error(), MentionOperator: true,
	}); err != nil {
		slog.Error("could not save agent startup notice", "error", err)
	}
	return message
}

func listenPreview(port int) (net.Listener, error) {
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return net.Listen("tcp4", "127.0.0.1:0")
	}
	return listener, nil
}

var errInstanceRunning = errors.New("Slop Machine is already running for this data directory")

func lockDirectory(directory string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(directory, ".instance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock: %w", err)
	}
	if err := platform.LockFile(file); err != nil {
		_ = file.Close()
		if errors.Is(err, platform.ErrLocked) {
			return nil, errInstanceRunning
		}
		return nil, fmt.Errorf("lock data directory: %w", err)
	}
	return file, nil
}
