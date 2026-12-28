package runner

// Activity says what kind of step a turn is on. The app turns the kind
// into the line under the chat. Terminal events end any activity still
// shown for a turn.
type Activity struct {
	Kind   string
	Active bool
}

// codexSteps and claudeSteps are the steps the chat shows. Calls of the app's
// connection aren't among them: the app sees those itself.
var (
	codexSteps  = map[string]string{"fileChange": "editing", "commandExecution": "command", "webSearch": "web"}
	claudeSteps = map[string]string{"Read": "reading", "Glob": "reading", "Grep": "reading", "Bash": "command",
		"Edit": "editing", "Write": "editing", "WebSearch": "web", "WebFetch": "web"}
)

// step queues the begin of a step of this kind, or with "" the end of one that
// was shown. It reports false when the queue is full.
func (t *Turn) step(id, kind string) bool {
	begins := kind != ""
	if begins {
		t.steps[id] = kind
	} else {
		kind = t.steps[id]
		delete(t.steps, id)
	}
	return id == "" || kind == "" || t.emit(Event{Kind: EventActivity, ItemID: id, Activity: &Activity{Kind: kind, Active: begins}})
}
