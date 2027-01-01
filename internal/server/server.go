package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/backup"
	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/skills"
	"github.com/TKrisee/slop-machine/internal/store"
)

const (
	bootstrapTTL = 2 * time.Minute
	// sessionIdle is how long a browser stays signed in without any use.
	sessionIdle = 30 * 24 * time.Hour
)

// Config is what the server serves. Every field is set before serving.
type Config struct {
	Store *store.Store
	// Host is the listener's address; the browser origin is http://Host.
	Host   string
	Assets fs.FS
	Logger *slog.Logger
	// StartPort is the preferred port tried at binding. A pending
	// preference save does not alter it.
	StartPort int
	Updates   UpdateChecker
	Launches  LaunchController
	Computers Computers // nil while the app works on this computer alone
	MCPOAuth  *MCPOAuth
	MCPProxy  http.Handler
	// RuntimeView is a read-only snapshot of observed process state;
	// UsageView the cheap usage projection the event stream sends.
	RuntimeView     func(context.Context) store.RuntimeView
	UsageView       func(context.Context) []store.ProviderUsage
	SettingsChanged func(context.Context, store.SettingsPatch, store.Settings) error
	Skills          *skills.Library

	// Set when agent runs started. Without them the chat stays usable and
	// AgentProblem says why work is paused.
	WakeProjects  func() // to look at the messages they haven't handled
	Reacted       func(ctx context.Context, on store.Message, emoji string)
	RulesChanged  func(ctx context.Context, channelID, news string)
	RemoveProject func(context.Context, string) error
	FolderRemoved func(ctx context.Context, projectID string)
	// UpdateFolder brings the finished work into the project's folder. OnTheWay
	// counts what isn't in there yet, and says why delivered work isn't merged
	// online.
	UpdateFolder func(ctx context.Context, projectID string, anyway bool, seen []string) (store.FolderUpdate, error)
	OnTheWay     func(projectID string) (behind int, notOnline string)
	// BackUp makes a backup now, in the folder in the settings.
	BackUp func()
	// Beginning lets a new installation begin from a backup.
	Beginning *backup.Beginning
	// Returned hears that the operator is back at the page.
	Returned func()
	// ServerTools lists what an MCP server has for a project's agents.
	ServerTools func(ctx context.Context, projectID, serverID string) ([]*mcp.Tool, error)
	// OpenFolder shows a folder on the operator's screen.
	OpenFolder func(context.Context, string) error
	// Quit ends the app.
	Quit func()
	// InspectFolder returns a project member's canonical repository root
	// and its Git common directory.
	InspectFolder func(context.Context, string) (string, string, error)
	AgentProblem  string
}

type Server struct {
	Config
	ActivePort      int
	projectLaunchMu sync.Mutex
	uploadMu        sync.Mutex // one uploaded file at a time is in memory
	assets          http.Handler
	api             *http.ServeMux

	mu        sync.Mutex
	bootstrap map[string]time.Time // by the hash of a launch link's token, see Expect
}

func New(cfg Config) *Server {
	_, portText, _ := net.SplitHostPort(cfg.Host)
	activePort, _ := strconv.Atoi(portText)
	s := &Server{
		Config: cfg, ActivePort: activePort,
		assets: http.FileServer(http.FS(cfg.Assets)), bootstrap: make(map[string]time.Time),
	}
	s.api = s.routes()
	return s
}

func (s *Server) applyRuntime(ctx context.Context, settings *store.Settings) []store.ProviderUsage {
	settings.ActivePort, settings.StartPort = s.ActivePort, s.StartPort
	settings.AppVersion, settings.AppCommit = AppVersion()
	settings.DebugFlag = debug.Flagged()
	view := s.RuntimeView(ctx)
	settings.LoginFails, settings.NoAgents = view.LoginFails, view.NoAgents
	if view.Providers != nil {
		settings.Providers = view.Providers
	}
	settings.Storage = view.Storage
	settings.Profiles = costprofile.Profiles(settings.Profiles, settings.Providers)
	return view.Usage
}

func randomToken() string {
	var token [32]byte
	_, _ = rand.Read(token[:]) // never fails
	return hex.EncodeToString(token[:])
}

func (s *Server) LaunchURL() string {
	token, proof := NewLaunchToken()
	return s.Expect(proof) + LaunchFragment + token
}

// LaunchFragment is between the page's address and a launch link's token.
const LaunchFragment = "/#t="

// NewLaunchToken makes the token of a launch link, and the proof by which the
// app knows it.
func NewLaunchToken() (token, proof string) {
	token = randomToken()
	return token, launchProof(token)
}

func launchProof(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Expect lets the link with this token's proof sign in once, for bootstrapTTL,
// and returns the page's address.
func (s *Server) Expect(proof string) (address string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(s.bootstrap, func(_ string, expiry time.Time) bool { return !expiry.After(now) })
	s.bootstrap[proof] = now.Add(bootstrapTTL)
	return "http://" + s.Host
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if r.URL.Path == MCPProxyPath {
		s.MCPProxy.ServeHTTP(w, r)
		return
	}
	if !local(r) || !originAllowed(r) {
		writeError(w, http.StatusForbidden, "Request origin is not allowed")
		return
	}
	if r.URL.Path != "/api" && !strings.HasPrefix(r.URL.Path, "/api/") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(w, http.StatusMethodNotAllowed, "Method is not allowed")
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; object-src 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:")
		s.assets.ServeHTTP(w, r)
		return
	}
	if _, pattern := s.api.Handler(r); pattern == "" {
		// The mux's own 404 and 405, in the API's JSON shape.
		w = jsonErrors{w}
	}
	s.api.ServeHTTP(w, r)
}

// routes maps each API endpoint to its handler. Only the session start and
// the OAuth callback answer a browser without a session.
func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", s.startSession)
	mux.HandleFunc("GET "+oauthCallbackPath, s.mcpOAuthCallback)
	handlers := map[string]http.HandlerFunc{
		"GET /api/snapshot":                 s.snapshot,
		"GET /api/events":                   s.events,
		"GET /api/messages":                 queryRoute(s, s.messages),
		"GET /api/messages/{id}/collection": s.collection,
		"POST /api/messages/{id}/folder":    s.openFolder,
		"GET /api/search":                   queryRoute(s, s.search),
		"GET /api/folders":                  s.folders,
		"GET /api/update":                   func(w http.ResponseWriter, r *http.Request) { s.updateStatus(w, r, nil) },
		"POST /api/quit":                    s.quit,
		"POST /api/returned":                s.tell(s.Returned),
		"POST /api/backup":                  s.tell(s.BackUp),
		"GET /api/backup/begin":             queryRoute(s, func(context.Context, url.Values) (any, error) { return s.beginning() }),
		"POST /api/backup/begin":            jsonRoute(s, s.begin),
		"POST /api/update/check": func(w http.ResponseWriter, r *http.Request) {
			s.updateStatus(w, r, func() { s.Updates.Check(r.Context()) })
		},
		"POST /api/update/install":            func(w http.ResponseWriter, r *http.Request) { s.updateStatus(w, r, s.Updates.Install) },
		"POST /api/update/hurry":              func(w http.ResponseWriter, r *http.Request) { s.updateStatus(w, r, s.Updates.Hurry) },
		"POST /api/update/cancel":             func(w http.ResponseWriter, r *http.Request) { s.updateStatus(w, r, s.Updates.Cancel) },
		"POST /api/send":                      jsonRoute(s, s.send),
		"POST /api/answer":                    jsonRoute(s, s.answer),
		"POST /api/control":                   jsonRoute(s, s.control),
		"POST /api/edit":                      jsonRoute(s, s.editMessage),
		"POST /api/delete":                    jsonRoute(s, s.deleteMessage),
		"POST /api/react":                     s.messageMenu(s.reactMessage),
		"POST /api/pin":                       s.messageMenu(s.pinMessage),
		"POST /api/project/look":              jsonRoute(s, s.projectLook),
		"POST /api/project/rule":              jsonRoute(s, s.projectRule),
		"POST /api/project/tool":              jsonRoute(s, s.projectTool),
		"POST /api/unread":                    jsonRoute(s, s.unread),
		"POST /api/launch":                    s.launch,
		"POST /api/launch/stop":               s.launch,
		"POST /api/settings":                  s.settings,
		"POST /api/debug":                     jsonRoute(s, pageReport),
		"POST /api/debug/open":                s.openDebugLogs,
		"GET /api/mcp/servers":                queryRoute(s, s.mcpServers),
		"POST /api/mcp/servers":               jsonRoute(s, s.saveMCPServers),
		"GET /api/mcp/servers/tools":          queryRoute(s, s.mcpTools),
		"POST /api/mcp/servers/signin":        s.mcpOAuthSignIn,
		"GET /api/mcp/servers/signin/status":  s.mcpDeviceStatus,
		"POST /api/mcp/servers/signin/cancel": s.mcpDeviceCancel,
		"POST /api/mcp/servers/remove":        jsonRoute(s, s.removeMCPServer),
		"POST /api/project":                   jsonRoute(s, s.projectPreferences),
		"POST /api/project/remove":            s.projectRemove,
		"POST /api/project/folder":            s.projectFolder,
		"POST /api/project/folders":           s.projectFolders,
		"POST /api/project/folders/remove":    s.projectFolders,
		"POST /api/computers/add":             jsonRoute(s, s.addComputer),
		"POST /api/computers/stop":            jsonRoute(s, s.stopAdding),
		"POST /api/computers/remove":          jsonRoute(s, s.removeComputer),
		"POST /api/computers/limit":           jsonRoute(s, s.limitComputer),
		"POST /api/computers/check":           jsonRoute(s, s.checkComputer),
		"POST /api/computers/join":            jsonRoute(s, s.joinComputer),
		"POST /api/computers/leave":           jsonRoute(s, s.leaveComputer),
		"POST /api/computers/drive":           jsonRoute(s, s.changeDrive),
		"POST /api/inbox":                     jsonRoute(s, s.inbox),
		"POST /api/read":                      jsonRoute(s, s.read),
		"GET /api/skills":                     queryRoute(s, s.skillLibrary),
		"GET /api/skills/local-imports":       queryRoute(s, s.skillLocalImports),
		"POST /api/skills/state":              jsonRoute(s, s.skillState),
		"POST /api/skills/import":             jsonRoute(s, s.importSkills),
		"POST /api/skills/upload":             s.uploadSkill,
		"GET /api/skills/files":               queryRoute(s, s.skillFiles),
		"GET /api/attachments":                queryRoute(s, s.listAttachments),
		"POST /api/attachments":               s.uploadAttachment,
		"GET /api/attachments/{id}":           s.attachment,
	}
	for pattern, handle := range handlers {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !s.authenticated(r) {
				writeError(w, http.StatusUnauthorized, "You are signed out. Open Slop Machine again to sign in.")
				return
			}
			handle(w, r)
		})
	}
	return mux
}

// pageReport puts what the page says of itself in the debug logs.
func pageReport(_ context.Context, page map[string]any) (any, error) {
	slog.Debug("page", "says", page)
	return struct{}{}, nil
}

func (s *Server) quit(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	s.Quit()
}

// tell has the app do something of its own, which is nil without agents.
func (s *Server) tell(do func()) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if do != nil {
			do()
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// jsonErrors turns the mux's plain-text 404 and 405 into API errors.
type jsonErrors struct{ http.ResponseWriter }

func (w jsonErrors) WriteHeader(status int) {
	message := "Endpoint is not available"
	if status == http.StatusMethodNotAllowed {
		message = "Method is not allowed"
	}
	writeError(w.ResponseWriter, status, message)
}

func (jsonErrors) Write(data []byte) (int, error) { return len(data), nil }

// jsonRoute decodes the request body into In, runs handle and answers with
// its result, or with the store error it returns.
func jsonRoute[In any](s *Server, handle func(context.Context, In) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input In
		if !decodeBody(w, r, &input) {
			return
		}
		out, err := handle(r.Context(), input)
		s.writeResult(w, out, err)
	}
}

// queryRoute is jsonRoute for a request that has its input in the address.
func queryRoute(s *Server, handle func(context.Context, url.Values) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := handle(r.Context(), r.URL.Query())
		s.writeResult(w, out, err)
	}
}

func (s *Server) writeResult(w http.ResponseWriter, out any, err error) {
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// page reads a list's before cursor and limit. The store checks the limit.
func page(query url.Values, limit int) (int64, int, error) {
	before, ok := cursor(query.Get("before"))
	limit, err := strconv.Atoi(cmp.Or(query.Get("limit"), strconv.Itoa(limit)))
	if !ok || err != nil {
		return 0, 0, store.ErrInvalid
	}
	return before, limit, nil
}

// local reports whether the browser has the page from an address of its own
// computer. The port is another one when the page comes through a tunnel, such
// as from a computer without a screen.
func local(r *http.Request) bool {
	name, _, _ := strings.Cut(r.Host, ":")
	return name == "127.0.0.1" || name == "localhost"
}

// originAllowed refuses what a page from anywhere else asks for, also from
// another port of the browser's computer.
func originAllowed(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) != 0 {
		return len(origins) == 1 && origins[0] == "http://"+r.Host
	}
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// startSession exchanges a launch link's token for a session. An open page
// whose browser dropped the cookie gets it back for its session key.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	token, supplied := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if supplied && s.signedIn(r.Context(), token) {
		s.setSessionCookie(w, r, token)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	proof := launchProof(token)
	s.mu.Lock()
	expires, found := s.bootstrap[proof]
	accepted := supplied && found && expires.After(time.Now())
	if supplied && found {
		delete(s.bootstrap, proof)
	}
	s.mu.Unlock()
	if !accepted {
		writeError(w, http.StatusUnauthorized, "Launch token is not valid or has already been used")
		return
	}
	if !s.authenticated(r) {
		value := randomToken()
		if err := s.Store.SaveBrowserSession(r.Context(), sha256.Sum256([]byte(value)), time.Now().Add(sessionIdle)); err != nil {
			s.Logger.Error("could not save browser session", "error", err)
			writeError(w, http.StatusInternalServerError, "Could not start the browser session")
			return
		}
		s.setSessionCookie(w, r, value)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// sessionCookie is the cookie's name. A page that comes through a tunnel, from
// another port than the app's, has that port in it, because a browser keeps the
// cookies of all ports together: a tunnel to another computer's app would
// replace the sign-in to this one's.
func (s *Server) sessionCookie(r *http.Request) string {
	if _, port, _ := strings.Cut(r.Host, ":"); port != strconv.Itoa(s.ActivePort) {
		return "agentchat_session_" + port
	}
	return "agentchat_session"
}

// setSessionCookie gives the cookie no end date, because the browser would
// keep it on disk then, where an agent's command could read it.
func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: s.sessionCookie(r), Value: value, Path: "/api", HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) authenticated(r *http.Request) bool {
	cookie, err := r.Cookie(s.sessionCookie(r))
	return err == nil && s.signedIn(r.Context(), cookie.Value)
}

// signedIn also counts as use of the session, which keeps it signed in.
func (s *Server) signedIn(ctx context.Context, session string) bool {
	now := time.Now()
	valid, err := s.Store.UseBrowserSession(ctx, sha256.Sum256([]byte(session)), now, now.Add(sessionIdle))
	if err != nil && ctx.Err() == nil {
		s.Logger.Error("could not check or renew the browser session", "error", err)
	}
	return valid
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	snapshot, err := s.Store.Snapshot(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	snapshot.Usage = append(snapshot.Usage, s.applyRuntime(r.Context(), &snapshot.Settings)...)
	for i := range snapshot.Projects {
		s.applyLive(r.Context(), &snapshot.Projects[i])
	}
	var key string
	if session, err := r.Cookie(s.sessionCookie(r)); err == nil {
		key = session.Value
	}
	writeJSON(w, http.StatusOK, struct {
		store.Snapshot
		AgentRuns    bool                 `json:"agentRuns"`
		AgentProblem string               `json:"agentProblem,omitempty"`
		SessionKey   string               `json:"sessionKey"`
		Computers    *store.ComputersView `json:"computers,omitempty"`
	}{snapshot, s.WakeProjects != nil, s.AgentProblem, key, s.computersView()})
}

func (s *Server) messages(ctx context.Context, query url.Values) (any, error) {
	before, limit, err := page(query, 200)
	if err != nil {
		return nil, err
	}
	messages, err := s.Store.FilterMessages(ctx, query.Get("channel"), query.Get("threadOf"), query.Get("pinned") == "1", before, limit)
	return map[string]any{"messages": messages}, err
}

func (s *Server) send(ctx context.Context, input store.SendInput) (any, error) {
	return s.queued(s.Store.Send(ctx, input))
}

func cursor(raw string) (int64, bool) {
	if raw == "" {
		return 0, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	return value, err == nil && value >= 0
}

func decodeBody(w http.ResponseWriter, r *http.Request, value any) bool {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "Expected application/json")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(value)
	if err == nil {
		err = decoder.Decode(new(any))
		if errors.Is(err, io.EOF) {
			return true
		}
	}
	var oversize *http.MaxBytesError
	if errors.As(err, &oversize) {
		writeError(w, http.StatusRequestEntityTooLarge, "Request is too large")
	} else {
		writeError(w, http.StatusBadRequest, "Invalid JSON request")
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": message})
}

func (s *Server) writeStoreError(w http.ResponseWriter, err error) {
	var refused skills.Refused
	var computer store.ComputerError
	switch {
	case errors.As(err, &computer):
		writeError(w, http.StatusBadRequest, computer.Error())
	case errors.As(err, &refused):
		writeError(w, http.StatusBadRequest, refused.Error())
	case errors.Is(err, context.Canceled):
		return
	case errors.Is(err, store.ErrButtonAnswerRequired):
		writeError(w, http.StatusBadRequest, "Press Allow or Deny on this card. To say something about it, write in the chat.")
	case errors.Is(err, costprofile.ErrProfileLeadRemoved):
		writeError(w, http.StatusBadRequest, "Switch the Lead model before removing it from the profile.")
	case errors.Is(err, mcpproxy.ErrNoAnswer):
		writeError(w, http.StatusBadGateway, "The server didn't answer. If it needs a sign-in, do that first in the MCP servers section.")
	case errors.Is(err, store.ErrMCPSignInRequired):
		writeError(w, http.StatusConflict, "Sign in to this server first, in the MCP servers section.")
	case errors.Is(err, store.ErrMCPCredentialsLocked):
		writeError(w, http.StatusServiceUnavailable, mcpCredentialsLocked)
	case errors.Is(err, credential.ErrUnavailable):
		s.Logger.Error("could not use this computer's key", "error", err)
		writeError(w, http.StatusServiceUnavailable, "Slop Machine can't read or save this computer's key. Unlock your system's credential store, such as your keychain or wallet, and try again.")
	case errors.Is(err, store.ErrBackupFolder):
		writeError(w, http.StatusBadRequest, "Choose a folder that is there, and that isn't in a project or in the app's own data.")
	case errors.Is(err, store.ErrWorkerLimits):
		writeError(w, http.StatusBadRequest, "The projects' own worker limits can't add up to more than the limit for all projects.")
	case errors.Is(err, store.ErrInvalid):
		writeError(w, http.StatusBadRequest, "Request is not valid")
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "Channel or message not found")
	case errors.Is(err, store.ErrUnsupported):
		writeError(w, http.StatusUnprocessableEntity, "This operation is not available yet")
	default:
		s.Logger.Error("database request failed", "error", err)
		writeError(w, http.StatusInternalServerError, "Could not complete the request")
	}
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	s.streamEvents(w, r, heartbeat.C)
}

func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, heartbeat <-chan time.Time) {
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("since")
	}
	after, ok := cursor(raw)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid event cursor")
		return
	}
	sequence, err := s.Store.Sequence(r.Context())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	writeFrame := func(frame string) bool {
		if err := controller.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		if _, err := io.WriteString(w, frame); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	if after > sequence {
		writeFrame("event: resync\ndata: {}\n\n")
		return
	}
	if !writeFrame(": connected\n\n") {
		return
	}
	// Clear activity left by a preceding connection or the bootstrap snapshot.
	if !writeFrame("event: activity\ndata: {\"channelId\":\"\",\"text\":\"\"}\n\n") {
		return
	}
	sentActivity := map[string]store.Activity{}
	var sentUsage string
	writeUsage := func() bool {
		usage := s.UsageView(r.Context())
		if usage == nil {
			usage = []store.ProviderUsage{}
		}
		payload, err := json.Marshal(struct {
			Usage []store.ProviderUsage `json:"usage"`
		}{usage})
		if err != nil {
			return false
		}
		if data := string(payload); data != sentUsage {
			if !writeFrame("event: usage\ndata: " + data + "\n\n") {
				return false
			}
			sentUsage = data
		}
		return true
	}
	if !writeUsage() {
		return
	}
	var computersChanged <-chan struct{} // never, without other computers
	writeComputers := func() bool {
		computersChanged = s.Computers.Changed()
		payload, err := json.Marshal(s.Computers.View())
		return err == nil && writeFrame("event: computers\ndata: "+string(payload)+"\n\n")
	}
	if s.Computers != nil && !writeComputers() {
		return
	}
	for {
		changed := s.Store.EventsChanged()
		active, activityChanged, err := s.Store.VisibleActivity(r.Context())
		if err != nil {
			return
		}
		for id := range sentActivity {
			if _, ok := active[id]; !ok {
				active[id] = store.Activity{}
			}
		}
		for id, activity := range active {
			if sentActivity[id] == activity {
				continue
			}
			payload, err := json.Marshal(struct {
				ChannelID string `json:"channelId"`
				store.Activity
			}{id, activity})
			if err != nil || !writeFrame("event: activity\ndata: "+string(payload)+"\n\n") {
				return
			}
			if activity.Text == "" {
				delete(sentActivity, id)
			} else {
				sentActivity[id] = activity
			}
		}
		batch, err := s.Store.Events(r.Context(), after, 200)
		if err != nil {
			if r.Context().Err() == nil {
				s.Logger.Error("event stream read failed", "error", err)
			}
			return
		}
		if len(batch) == 0 && after < sequence {
			writeFrame("event: resync\ndata: {}\n\n")
			return
		}
		for _, event := range batch {
			if event.Seq != after+1 {
				writeFrame("event: resync\ndata: {}\n\n")
				return
			}
			var err error
			switch event.Type {
			case "settings.updated":
				event.Data, err = reshape(event.Data, func(settings *store.Settings) { s.applyRuntime(r.Context(), settings) })
			case "project.updated":
				event.Data, err = reshape(event.Data, func(project *store.Project) { s.applyLive(r.Context(), project) })
			}
			if err != nil {
				return
			}
			frame := "id: " + strconv.FormatInt(event.Seq, 10) + "\nevent: " + event.Type + "\ndata: " + string(event.Data) + "\n\n"
			if !writeFrame(frame) {
				return
			}
			after = event.Seq
		}
		if len(batch) == 200 {
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case <-activityChanged:
		case <-computersChanged:
			if !writeComputers() {
				return
			}
		case <-heartbeat:
			s.authenticated(r) // an open page is in use
			if !writeUsage() || !writeFrame("event: keepalive\ndata: {}\n\n") {
				return
			}
		}
	}
}

// reshape decodes an event's data, adjusts it for the browser and encodes it again.
func reshape[T any](data json.RawMessage, adjust func(*T)) (json.RawMessage, error) {
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	adjust(&value)
	return json.Marshal(value)
}
