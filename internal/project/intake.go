package project

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// The Shop only finds out where a message goes: to projects that exist, to
// new ones, or back to the customer as an answer or one question. What a new
// project is gets worked out in its own chat, on its start card.

func (e *Engine) intake(ctx context.Context, message store.Message, states map[string]*projectState) error {
	started := time.Now()
	defer func() { slog.Info("Shop intake finished", "duration_ms", time.Since(started).Milliseconds()) }()
	ctx, clear := e.activity(ctx, "Shop", "Shop is reading your request", message.ChannelID)
	defer clear()
	request, err := e.shopRequest(ctx, message)
	if errors.Is(err, store.ErrInvalid) {
		return e.settle(ctx, message, "shop-answer:"+message.ID, "That question is already answered.", "")
	}
	if err != nil {
		return err
	}
	picks, input, err := e.invocation(ctx, request)
	if err != nil {
		return e.rejectSkillCommand(ctx, message, err)
	}
	names, err := e.cfg.Store.ProjectNames(ctx)
	if err != nil {
		return err
	}
	byID, known, catalog := map[string]*projectState{}, map[string]bool{}, []string{}
	for _, state := range states {
		byID[state.ProjectID], known[state.ProjectID] = state, true
		catalog = append(catalog, state.ProjectID+" "+names[state.ProjectID]+": "+strings.Join(state.folders(), ", "))
	}
	slices.Sort(catalog)
	dir, err := os.MkdirTemp(e.cfg.Store.ContextDir, "intake-turn-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	channel, err := e.local.Open(ctx, bench.Session{Folder: dir, Seat: bench.Seat{Role: "intake", Effort: "medium", Skills: picks}})
	if err != nil {
		return e.inputError(ctx, message, err)
	}
	defer bench.Close(channel)
	var out intake
	var repos [][]workspace.Project // of each destination
	prompt := "Customer's request:\n" + input + e.attachedTo("", request.Attachments) + "\nManaged projects (ID name: folders):\n" + strings.Join(catalog, "\n")
	if err := e.askValid(ctx, channel, nil, "Intake", prompt, &out, func() error {
		if err := validateIntake(out, known); err != nil {
			return err
		}
		if out.Destinations[0].Route == "image" && request.Skill != "" {
			return errors.New("use a normal project route for work targeting a skill")
		}
		// New projects come last, because the last one is saved together with
		// the note that the message is handled.
		slices.SortStableFunc(out.Destinations, func(a, b destination) int { return strings.Compare(a.Route, b.Route) })
		repos = nil
		taken := map[string]bool{}
		for _, to := range out.Destinations {
			named, err := e.namedFolders(ctx, to, request.Text)
			if err != nil {
				return err
			}
			for _, repo := range named {
				if taken[repo.CommonDir] && repo.CommonDir != "" {
					return fmt.Errorf("folder %q is in two projects, and a repository belongs to one", repo.Folder)
				}
				taken[repo.CommonDir] = true
			}
			repos = append(repos, named)
		}
		return nil
	}); err != nil {
		return e.inputError(ctx, message, err)
	}
	switch out := out.Destinations[0]; out.Route {
	case "image":
		clear() // or an update of the app would wait for the Shop, and the picture for the update
		return e.operatorImage(ctx, message, *out.Image)
	case "answer":
		return e.settle(ctx, message, "shop-answer:"+message.ID, *out.Reply, "")
	case "ask":
		if _, err := e.cfg.Store.SaveQuestion(ctx, store.QuestionInput{
			ChannelID: store.ShopID, ClientID: "ask:" + message.ID, ReplyTo: message.ID,
			Question: out.Question.Text, Options: questionOptions(out.Question.Options), Blocking: true, FolderPicker: true,
		}); err != nil {
			return err
		}
		return e.cfg.Store.MarkProjectInput(ctx, message.ID)
	}
	// One that can't be set up doesn't keep the others from their project.
	var problems error
	for i, to := range out.Destinations {
		if len(out.Destinations) > 1 || to.Route == "existing" {
			request.Text, request.Detail = *to.ForwardText, ""
			if _, input, err = e.invocation(ctx, request); err != nil {
				return e.inputError(ctx, message, err)
			}
		}
		var state *projectState
		if to.Route == "existing" {
			state = byID[*to.ProjectID]
		}
		for _, repo := range repos[i] {
			state = cmp.Or(state, sameRepository(states, repo))
		}
		if state != nil {
			err = e.forwardIntake(ctx, message, i, state, request)
		} else if err = e.openProject(ctx, message, to, i < len(out.Destinations)-1, input, request.Attachments, repos[i]); err != nil {
			err = fmt.Errorf("%s: %w", *to.Name, err)
		}
		problems = errors.Join(problems, err)
	}
	if problems != nil {
		return e.inputError(ctx, message, problems)
	}
	return e.cfg.Store.MarkProjectInput(ctx, message.ID)
}

// shopRequest is the request a Shop message is about: the message itself or,
// for an answer, the request the question was about with what was asked and
// answered since. The question's card is the only record of it.
func (e *Engine) shopRequest(ctx context.Context, message store.Message) (store.Message, error) {
	if !isAnswer(message) {
		return message, nil
	}
	card, err := e.cfg.Store.ResolveQuestion(ctx, message.Action.SourceMessageID, message.ID)
	if err != nil {
		return message, err
	}
	if card.ReplyTo == nil {
		return message, nil
	}
	source, err := e.cfg.Store.Message(ctx, card.ReplyTo.MessageID)
	if err != nil {
		return message, err
	}
	request, err := e.shopRequest(ctx, source)
	request.Text += fmt.Sprintf("\nWe asked: %s\nThe customer answered: %s", card.Card.Question, message.Text)
	return request, err
}

// settle answers a message with one of the app's, and then it is handled.
func (e *Engine) settle(ctx context.Context, message store.Message, clientID, text, detail string) error {
	if _, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{
		ChannelID: message.ChannelID, ClientID: clientID, Text: text, Detail: detail,
	}); err != nil {
		return err
	}
	return e.cfg.Store.MarkProjectInput(ctx, message.ID)
}

func questionOptions(choices []choice) []store.QuestionOption {
	var options []store.QuestionOption
	for i, choice := range choices {
		options = append(options, store.QuestionOption{ID: fmt.Sprintf("option-%d", i+1), Label: choice.Label, Detail: choice.Detail})
	}
	return options
}

// namedFolders checks the folders a new project works in, main folder first:
// each is written in the customer's words, so no agent guesses one, and is a
// Git repository or doesn't exist yet.
func (e *Engine) namedFolders(ctx context.Context, out destination, written string) ([]workspace.Project, error) {
	var repos []workspace.Project
	for _, named := range out.Folders {
		if out.Route != "new" || !strings.Contains(written, named) {
			return nil, fmt.Errorf("folder %q isn't written in the customer's message; ask when you can't tell which folder they mean", named)
		}
		path, err := operatorFolder(named)
		if err != nil {
			return nil, err
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) && len(out.Folders) == 1 {
			return []workspace.Project{{Folder: path}}, nil
		}
		repo, err := e.cfg.Workspaces.InspectContaining(ctx, path)
		if err != nil {
			return nil, fmt.Errorf("folder %q isn't a Git repository, so the app can't work there; ask the customer for another folder and say why", named)
		}
		if !slices.ContainsFunc(repos, func(seen workspace.Project) bool { return seen.CommonDir == repo.CommonDir }) {
			repos = append(repos, repo)
		}
	}
	return repos, nil
}

// sameRepository is the project that already works in repo's repository,
// also through another path or worktree.
func sameRepository(states map[string]*projectState, repo workspace.Project) *projectState {
	for _, state := range states {
		if slices.ContainsFunc(state.Members, func(member memberState) bool { return member.Repository.CommonDir == repo.CommonDir }) {
			return state
		}
	}
	return nil
}

// forwardIntake hands the request for the message's destination n to a project
// that exists.
func (e *Engine) forwardIntake(ctx context.Context, message store.Message, n int, state *projectState, request store.Message) error {
	var ids []string
	for _, file := range request.Attachments {
		_, data, err := e.cfg.Store.AttachmentContent(ctx, file.ID)
		if err != nil {
			return err
		}
		if file, err = e.cfg.Store.SaveAttachment(ctx, state.ChannelID, file.Name, file.MIME, file.Kind, data); err != nil {
			return err
		}
		ids = append(ids, file.ID)
	}
	_, err := e.cfg.Store.Send(ctx, store.SendInput{ClientID: fmt.Sprintf("shop-forward-%s-%d", safeID(message.ID), n), ChannelID: state.ChannelID, Text: request.Text, Skill: request.Skill, AttachmentIDs: ids})
	return err
}

// openProject makes the project and its chat at once, in a new folder or in
// the folders the customer named. Its first state is saved with it, so the
// Lead goes on from there also after a restart. With more, the message opens
// another project after this one.
func (e *Engine) openProject(ctx context.Context, message store.Message, out destination, more bool, request string, files []store.Attachment, repos []workspace.Project) error {
	setActor(ctx, "Shop", "is setting up the project")
	if len(repos) == 0 || repos[0].CommonDir == "" {
		folder := ""
		if len(repos) != 0 {
			folder = repos[0].Folder
		} else {
			var err error
			if folder, err = e.freeFolder(ctx, *out.Name); err != nil {
				return err
			}
		}
		if err := e.cfg.AdmitWork(folder); err != nil {
			return err
		}
		repo, err := e.cfg.Workspaces.Create(ctx, folder)
		if err != nil {
			return err
		}
		repos = []workspace.Project{repo}
	}
	paths, extra := []string{}, []store.ProjectFolder{}
	for i, repo := range repos {
		paths = append(paths, repo.Folder)
		if i > 0 {
			extra = append(extra, store.ProjectFolder{Path: repo.Folder, CommonDir: repo.CommonDir})
		}
	}
	if len(repos) > 1 {
		if _, err := workspace.CompositeLayout(paths); err != nil {
			return err
		}
	}
	for i, repo := range repos {
		if repo.AppCreated {
			continue
		}
		if err := e.cfg.AdmitWork(repo.Folder); err != nil {
			return err
		}
		var err error
		if repos[i], err = e.cfg.Workspaces.Attach(ctx, repo.Folder, safeID(message.ID+"\n"+repo.Folder)); err != nil {
			return err
		}
	}
	project, _, err := e.cfg.Store.CreateProject(ctx, message.ID, store.ProjectInput{
		Name: *out.Name, Folder: repos[0].Folder, CommonDir: repos[0].CommonDir, Extra: extra, More: more,
		State: func(project store.Project, channel store.Channel) ([]byte, error) {
			state := &projectState{
				ProjectID: project.ID, ChannelID: channel.ID, Request: request + e.attachedTo(project.ID, files), Starting: true, Repository: repos[0],
				Completed: map[string]partReceipt{}, Attempts: map[string]workspace.Worktree{},
			}
			for i, folder := range project.Folders {
				state.Members = append(state.Members, memberState{ID: folder.ID, Name: folder.Name,
					Repository: repos[i], Anchor: repos[i].InitialTip})
			}
			return json.Marshal(state)
		},
	})
	if err != nil {
		return err
	}
	// The request stays in the Shop with its files, and the project has its own.
	for _, file := range files {
		_, data, err := e.cfg.Store.AttachmentContent(ctx, file.ID)
		if path := e.cfg.Store.AttachmentPath(project.ID, file); err == nil {
			err = errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), platform.Replace(path, data))
		}
		if err != nil {
			slog.Warn("Agents can't open a file of the request", "file", file.Name, "error", err)
		}
	}
	return nil
}

var slugPattern = regexp.MustCompile(`[^a-z0-9]+`)

// freeFolder is a new folder in the operator's projects folder, named after
// the project.
func (e *Engine) freeFolder(ctx context.Context, name string) (string, error) {
	settings, err := e.cfg.Store.Settings(ctx)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(settings.ProjectsDir, 0700); err != nil {
		return "", err
	}
	slug := strings.Trim(slugPattern.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if slug == "" {
		slug = "project"
	}
	if len(slug) > 48 {
		slug = strings.TrimRight(slug[:48], "-")
	}
	folder := filepath.Join(settings.ProjectsDir, slug)
	for n := 2; ; n++ {
		if _, err := os.Lstat(folder); err != nil {
			return folder, nil
		}
		folder = filepath.Join(settings.ProjectsDir, fmt.Sprintf("%s-%d", slug, n))
	}
}

func operatorFolder(text string) (string, error) {
	path := strings.TrimSpace(text)
	if len(path) >= 2 && ((path[0] == '"' && path[len(path)-1] == '"') || (path[0] == '\'' && path[len(path)-1] == '\'')) {
		path = path[1 : len(path)-1]
	}
	return store.AbsoluteFolder(path)
}
