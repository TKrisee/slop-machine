package project

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/store"
)

// A project starts with one card. The Lead reads the request and, for an
// imported project, what is already there, and writes the card with the plan
// for the first milestone. Nothing is built until the customer presses Start
// or says so in the chat. Until then the Lead answers every message, and one
// that changes something gives a new card, which takes the old one's place. A
// project that waits without an open card, after a restart for one, simply
// gets its card written again, unless the customer has nothing to do for it
// yet: then it rests until they write.

const startOption = "start"

// prepareStart has the Lead write the card, in the session it keeps for the
// project's work.
func (e *Engine) prepareStart(ctx context.Context, s *projectState) error {
	if err := e.syncMembers(ctx, s); err != nil {
		return err
	}
	packet, err := e.contextPacket(ctx, s)
	if err != nil {
		return err
	}
	lead, at, err := e.lead(ctx, s, filepath.Dir(packet), s.folders()...)
	if err != nil {
		return err
	}
	defer e.leave(at)
	s.Turns, s.Allowance = 0, 6
	var out leadTurn
	prompt := "Read the request in " + packet + ". " + s.startPrompt() +
		"\nReturn the start card with the plan for the first milestone or, when you aren't confident what they mean or need something only they can set up, one blocking question."
	if err := e.askLead(ctx, lead, s, at, "Reading your request", prompt, &out, func() error { return e.validateStartTurn(ctx, s, out, at.heard) }); err != nil {
		return err
	}
	return e.applyStart(ctx, s, out, leadSource{key: "start:" + rand.Text(), messages: at.heard})
}

func (s *projectState) folders() []string {
	var folders []string
	for _, member := range s.Members {
		folders = append(folders, member.Repository.Folder)
	}
	return folders
}

// startPrompt is what each of the Lead's turns before the start is told.
func (s *projectState) startPrompt() string {
	prompt := "The project waits for the customer to start it. "
	if s.Repository.AppCreated {
		prompt += "It is a new project; its folder is empty."
	} else {
		prompt += "It is an imported project: read through its folders before you write its card, as deep as the request needs, without changing anything: " + strings.Join(s.folders(), ", ") + "."
	}
	return prompt + " The plan is revision 1 with based_on_revision null and empty changes lists. When they want nothing done for now, return done true and a reply instead of a card or a question."
}

// validateStartTurn checks a Lead's turn before the start. When the customer
// wrote meanwhile that all work should stop, Resume has the card written.
func (e *Engine) validateStartTurn(ctx context.Context, s *projectState, out leadTurn, heard []store.Message) error {
	open, err := e.openQuestions(ctx, s)
	if err != nil {
		return err
	}
	// A start card that is named as answered starts the work.
	waits := slices.ContainsFunc(open, func(card store.Message) bool {
		return card.Card.Start != nil || !slices.Contains(out.Answered, card.ID)
	})
	switch {
	case out.Review != nil:
		return errors.New("before the start, return only a start card, a question or replies")
	case out.Done && (out.Start != nil || out.Plan != nil || len(out.Questions) != 0):
		return errors.New("done before the start means that there is nothing to do for now, so return it without a card, a plan or a question")
	case out.Done && !s.Done && len(out.Replies) == 0:
		return errors.New("say in a reply that the project is ready")
	case out.Done:
		return nil
	case out.Start == nil && out.Plan != nil:
		return errors.New("before the start, a plan needs its start card: return both")
	case out.Start != nil && len(out.Questions) != 0:
		return errors.New("put open points in assuming_md, or ask the question instead of the start card")
	case out.Start != nil:
		return validateStart(*out.Start, out.Plan)
	case len(out.Questions) > 1 || len(out.Questions) == 1 && !out.Questions[0].Blocking ||
		len(out.Questions) == 0 && !waits && !s.Done && !(out.pauses() && operatorMessage(heard).ID != ""):
		return errors.New("return the start card, one blocking question, or done when there is nothing to do for now")
	}
	return nil
}

// applyStart posts the card a Lead's turn wrote, or its question. When Start
// was pressed meanwhile, the work goes by it without another card.
func (e *Engine) applyStart(ctx context.Context, s *projectState, out leadTurn, source leadSource) error {
	start := out.Start
	if start == nil {
		out.Plan = nil
		if out.Done || len(out.Questions) != 0 {
			s.mu.Lock()
			s.Done = out.Done
			s.mu.Unlock()
		}
		err := e.applyLead(ctx, s, out, source)
		if out.Done {
			open, cause := e.openQuestions(ctx, s)
			err = errors.Join(err, cause)
			for _, card := range open {
				err = errors.Join(err, e.cfg.Store.CloseQuestion(ctx, card.ID, "Nothing to do for now."))
			}
		}
		return errors.Join(err, e.restStatus(ctx, s))
	}
	if start.Folder != nil {
		if err := e.moveProject(ctx, s, *start.Folder); err != nil {
			out.Replies = append(out.Replies, reply{Text: folderRefused})
		}
	}
	if err := e.syncMembers(ctx, s); err != nil { // the plan may use a folder added since
		return err
	}
	if err := e.speak(ctx, s, &out, source.key, source.messages); err != nil {
		return err
	}
	s.mu.Lock()
	s.Brief = start.Brief + "\n\nThe start card said: " + start.Understood + "\nIt's done when: " + start.Goal + "\nAssumed: " + start.Assuming
	s.Requirements, s.Roadmap, s.Assumptions = start.Requirements, start.Milestones, nil
	s.setPlan(*out.Plan)
	s.Done = false
	s.Turns, s.Allowance = 0, 3*len(s.Plan.Parts)+6
	err := e.saveLocked(ctx, s, messageIDs(source.messages)...)
	s.mu.Unlock()
	if err != nil || !s.Starting {
		return err
	}
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	programs, installs := e.missingPrograms(ctx, s)
	if _, err := e.cfg.Store.SaveQuestion(ctx, store.QuestionInput{
		ChannelID: s.ChannelID, ClientID: source.key, Question: start.Understood, Blocking: true, Replaces: true,
		Start:   &store.StartCard{Existing: text(start.Existing), Adding: text(start.Adding), Goal: start.Goal, First: start.First, Assuming: start.Assuming, Installs: installs, Programs: strings.Join(programs, " ")},
		Options: []store.QuestionOption{{ID: startOption, Label: "Start"}},
	}); err != nil {
		return err
	}
	return e.showQuestion(ctx, s)
}

// saidStart is the start card that waits, when the Lead's turn says that the
// customer told it in the chat to start.
func (e *Engine) saidStart(ctx context.Context, s *projectState, out leadTurn, heard []store.Message) string {
	cards, err := e.openQuestions(ctx, s)
	if err != nil || !s.Starting || out.Start != nil || out.Done || operatorMessage(heard).ID == "" {
		return ""
	}
	for _, card := range cards {
		if card.Card.Start != nil && slices.Contains(out.Answered, card.ID) {
			return card.ID
		}
	}
	return ""
}

// begin starts the work the card describes.
func (e *Engine) begin(ctx context.Context, s *projectState, card string, answer store.Message, handled ...string) error {
	started, err := e.cfg.Store.ResolveQuestion(ctx, card, answer.ID)
	if err != nil {
		return err
	}
	if programs := started.Card.Start.Programs; programs != "" {
		e.cfg.Programs.Allow(strings.Fields(programs)...)
	}
	s.goOn(answer)
	s.mu.Lock()
	s.Starting = false
	err = e.saveLocked(ctx, s, append(handled, answer.ID)...)
	s.mu.Unlock()
	return errors.Join(err, e.progress(ctx, s, "running", "Starting"))
}

const folderRefused = "I can't use that folder. Pick a new folder that doesn't exist yet and isn't inside another project."

// answerStart takes what the customer pressed on the start card: Start, or
// another folder for the project.
func (e *Engine) answerStart(ctx context.Context, s *projectState, message store.Message) error {
	if message.Action.OptionID == startOption {
		return e.begin(ctx, s, message.Action.SourceMessageID, message)
	}
	folder, err := operatorFolder(message.Text)
	if err == nil {
		err = e.moveProject(ctx, s, folder)
	}
	if err != nil {
		if err := e.post(ctx, s, folderRefused); err != nil {
			return err
		}
	}
	return e.save(ctx, s, message.ID)
}

// moveProject puts a new project, which is still empty, in another new
// folder.
func (e *Engine) moveProject(ctx context.Context, s *projectState, folder string) error {
	old := s.Repository
	if folder == old.Folder {
		return nil
	}
	if !old.AppCreated {
		return errors.New("an imported project stays in its folder")
	}
	repo, err := e.cfg.Workspaces.Create(ctx, folder)
	if err != nil {
		return err
	}
	s.Repository, s.Members = repo, append([]memberState{mainMember(repo, repo.InitialTip)}, s.Members[1:]...)
	state, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := e.cfg.Store.MoveProject(ctx, s.ProjectID, repo.Folder, state); err != nil {
		return err
	}
	e.releaseLead(s.ProjectID) // its session knows the old folder
	// The customer may have put files in the old folder; then it stays.
	if entries, err := os.ReadDir(old.Folder); err == nil && len(entries) == 1 {
		err = e.cfg.Workspaces.DeleteCreatedFolder(ctx, old)
		if err != nil {
			slog.Warn("The project's old empty folder could not be deleted", "error", err)
		}
	}
	return nil
}
