package project

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

const howFar = "has read nothing new"

// stuckSteer is a turn that never gets to its next step.
type stuckSteer struct{ asked, end chan struct{} }

func (s stuckSteer) Steer(context.Context, string) error {
	s.asked <- struct{}{}
	<-s.end
	return errors.New("the turn ended")
}

func TestASilentAgentSaysHowFarItIs(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	runningWorker(t, f.Engine, f.state, "codex", "gpt-main")
	start := time.Now()
	stuck, works := stuckSteer{make(chan struct{}, 9), make(chan struct{})}, &recordedSteer{}
	leaveStuck := f.listen(&seat{member: f.worker("p-main"), name: "Worker 1", channelID: f.state.ChannelID}, stuck)
	leaveWorks := f.listen(&seat{member: f.worker("p-tests"), name: "Worker 2", channelID: f.state.ChannelID}, works)
	first, second := f.live[f.worker("p-main")], f.live[f.worker("p-tests")]
	first.spoke, second.spoke = start, start.Add(time.Minute)
	checkIn := func(after time.Duration, askedFirst, askedSecond int) {
		t.Helper()
		f.checkIn(t.Context(), start.Add(after))
		second.giving.Wait()
		if askedFirst > 0 {
			<-stuck.asked
		}
		if len(stuck.asked) != 0 || strings.Count(strings.Join(works.inputs, ""), howFar) != askedSecond {
			t.Fatalf("after %v the wrong agent was asked: %q", after, works.inputs)
		}
	}
	complained := func() bool {
		messages, err := f.cfg.Store.FilterMessages(t.Context(), f.state.ChannelID, "", false, 0, 50)
		return err == nil && slices.ContainsFunc(messages, func(message store.Message) bool {
			return message.MentionsMe && strings.Contains(message.Text, "Worker 1 hasn't answered for 10 minutes.")
		})
	}
	checkIn(silence, 0, 0) // the second worker wrote less than that ago
	checkIn(silence+time.Minute, 1, 0)
	checkIn(silence+2*time.Minute, 0, 0)
	if complained() {
		t.Fatal("the app complained before the time was up")
	}
	checkIn(2*silence+time.Minute, 0, 0)
	waitFor(t, "the app to say that nothing came", complained)
	checkIn(2*silence+2*time.Minute, 0, 1) // the next one speaks for the project
	if !first.mute || second.mute || !second.asked.IsZero() || second.spoke.Equal(start.Add(time.Minute)) {
		t.Fatal("an agent that took the question counts as stuck, or a stuck one doesn't")
	}
	if _, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker("p-main"), Text: "Two of three levels are done."}); err != nil {
		t.Fatal(err)
	}
	if first.mute || !first.asked.IsZero() {
		t.Fatal("a message is no sign of life")
	}
	close(stuck.end)
	leaveStuck()
	leaveWorks()
}

// Nobody is asked how far they are while an agent waits until the customer allows
// a call. They have to do something then, and the time counts anew after it.
func TestNobodyIsAskedWhileACallWaits(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	runningWorker(t, f.Engine, f.state, "codex", "gpt-main")
	servers, err := f.cfg.Store.SaveMCPServers(t.Context(), "", map[string]store.MCPEdit{"board": {URL: "https://board.test/mcp"}})
	if err == nil {
		_, err = f.cfg.Store.UpdateProjectSettings(t.Context(), f.state.ProjectID, nil, map[string]store.MCPRoles{servers[0].ID: {Worker: store.MCPAsk}}, nil, nil)
	}
	now, nowErr := f.cfg.Store.MCPPermissionServers(t.Context(), f.state.ProjectID)
	if err := errors.Join(err, nowErr); err != nil {
		t.Fatal(err)
	}
	works := &recordedSteer{}
	leave := f.listen(&seat{member: f.worker("p-main"), name: "Worker 1", channelID: f.state.ChannelID}, works)
	defer leave()
	live := f.live[f.worker("p-main")]
	asked := func(at time.Time) int {
		f.checkIn(t.Context(), at)
		live.giving.Wait()
		return strings.Count(strings.Join(works.inputs, ""), howFar)
	}
	ctx, answer := context.WithCancel(t.Context())
	over := make(chan error, 1)
	go func() {
		_, err := f.cfg.Store.MayCall(ctx, store.ToolCall{ProjectID: f.state.ProjectID, Role: "worker", Member: f.worker("p-main"),
			ServerID: now[0].ID, Revision: now[0].Revision, Server: "board", Tool: "add"})
		over <- err
	}()
	waitFor(t, "the card", func() bool {
		cards, err := f.cfg.Store.WaitingCalls(t.Context(), f.state.ChannelID)
		return err == nil && len(cards) == 1
	})
	start := time.Now().Add(time.Hour)
	if asked(start) != 0 {
		t.Fatal("asked while the customer is awaited")
	}
	answer()
	<-over
	if asked(start.Add(silence-time.Second)) != 0 {
		t.Fatal("the time that the card waited counts as silence")
	}
	if asked(start.Add(silence)) != 1 {
		t.Fatal("not asked after that")
	}
}

// When a worker's place stays free during a milestone, the Lead plans what can
// begin of the next one: once, and nothing more for the current one.
func TestTheLeadHearsThatWorkersAreFree(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	ctx, start := t.Context(), time.Now()
	f.state.BranchMode = &onlineMode{Number: 1}
	told := func(after time.Duration) int {
		t.Helper()
		if err := f.save(ctx, f.state); err != nil {
			t.Fatal(err)
		}
		if err := f.offerWork(ctx, start.Add(after)); err != nil {
			t.Fatal(err)
		}
		return len(f.waiting())
	}
	if told(0) != 0 || told(time.Hour) != 0 {
		t.Fatal("told without a next milestone")
	}
	f.state.Roadmap = append(f.state.Roadmap, milestone{Number: 2, Title: "Later"})
	limitWorkers(t, f.Engine, 1)
	at, err := f.getInLine(ctx, f.state.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if told(2*time.Hour) != 0 || told(3*time.Hour) != 0 {
		t.Fatal("told while every worker is busy")
	}
	at.leave()
	if told(4*time.Hour) != 0 || told(4*time.Hour+idleFor-time.Second) != 0 {
		t.Fatal("told before the time was up")
	}
	if told(4*time.Hour+idleFor) != 1 || told(6*time.Hour) != 1 {
		t.Fatal("not told once")
	}
	if note := f.waiting()[0]; note.TargetMemberID != leadID(f.state.ProjectID) || !strings.HasPrefix(note.Text, "Workers are free") {
		t.Fatalf("told %q to %s", note.Text, note.TargetMemberID)
	}
	next := f.state.Plan
	prior := next.Revision
	more := next.Parts[0]
	more.ID = "p-more"
	next.Revision, next.BasedOn, next.Parts, next.Changes.Keep = prior+1, &prior, []partSpec{more}, []string{"p-main", "p-tests"}
	refused := false
	f.answer = func(prompt string) leadTurn {
		if refused = strings.Contains(prompt, "2 parts at most and the next one 15, and this plan has 3 and 0"); refused {
			return leadTurn{}
		}
		return leadTurn{Plan: &next}
	}
	if err := answerChat(t, f.Engine, f.state); err != nil || !refused {
		t.Fatalf("free workers added to the current milestone: %v", err)
	}
	f.state.Plan.Parts = append(f.state.Plan.Parts, partSpec{ID: "p-next", Milestone: 2})
	if told(8*time.Hour) != 0 || told(9*time.Hour) != 0 {
		t.Fatal("told although it is planned")
	}
}

func TestShortUpdatesMeanNoCheckIn(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	runningWorker(t, f.Engine, f.state, "codex", "gpt-main")
	brief := "brief"
	if _, err := f.cfg.Store.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{Chatter: &brief}, nil); err != nil {
		t.Fatal(err)
	}
	turn := &recordedSteer{}
	leave := f.listen(&seat{member: f.worker("p-main"), channelID: f.state.ChannelID}, turn)
	f.checkIn(t.Context(), time.Now().Add(time.Hour))
	leave()
	if len(turn.inputs) != 0 {
		t.Fatal("a customer who wants short updates got one more")
	}
}

// The line shows what the agent says a command does, in both chats.
func TestTheLineShowsWhatACommandDoes(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	partID, name := runningWorker(t, f.Engine, f.state, "claude", "opus")
	ctx, clear := f.activity(t.Context(), name, name+" is working on the part", f.state.ChannelID, "thread:"+partID)
	defer clear()
	shows := func(want string) {
		t.Helper()
		waitFor(t, want, func() bool {
			lines, _, err := f.cfg.Store.VisibleActivity(t.Context())
			return err == nil && lines[f.state.ChannelID].Text == want && lines["thread:"+partID] == lines[f.state.ChannelID] && !lines[f.state.ChannelID].Since.IsZero()
		})
	}
	running, end := make(chan struct{}), make(chan struct{})
	f.cfg.Checks = workerHostFixture{host: func(context.Context, checks.Request) (checks.Result, error) {
		close(running)
		<-end
		return checks.Result{}, nil
	}}
	if _, err := f.cfg.Store.UpdateProjectSettings(ctx, f.state.ProjectID, nil, nil, new(store.AccessMedium), nil); err != nil {
		t.Fatal(err)
	}
	part := f.state.Plan.Parts[0]
	tree, err := f.preparePartAttempt(ctx, f.state, part, f.computers()[0], workspace.Worktree{}, "")
	if err != nil {
		t.Fatal(err)
	}
	place, err := f.local.Sit(ctx, f.state.job(part, f.state.Repository), tree)
	if err != nil {
		t.Fatal(err)
	}
	var opts runner.SessionOptions
	f.cfg.Runner = scriptedRunner(func(_ context.Context, session runner.SessionOptions) (runner.Channel, error) {
		opts = session
		return scriptedChannel(func(context.Context, runner.TurnOptions) (*runner.Turn, error) {
			return &runner.Turn{Events: make(chan runner.Event)}, nil // until the test is over
		}), nil
	})
	channel, err := place.Open(ctx, bench.Seat{Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := channel.Start(ctx, runner.TurnOptions{}); err != nil {
		t.Fatal(err)
	}
	shows(name + " is working on the part")
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := useTool(ctx, opts, "run_host_command", map[string]any{"command": "play", "doing": "Playing the second level"}); err != nil {
			t.Error(err)
		}
	}()
	<-running
	shows(name + ": Playing the second level")
	close(end)
	<-done
	shows(name + " is working on the part")
}
