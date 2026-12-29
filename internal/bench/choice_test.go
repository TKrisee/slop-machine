package bench

import (
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

func TestWhoGetsWork(t *testing.T) {
	t.Parallel()
	now := time.Now()
	started := now.Add(-time.Hour)
	yes, no := store.Readiness{Ready: true}, store.Readiness{Missing: "PHP isn't there."}
	// The Mac is busy, the PC and the box are free, and the box has other things.
	fresh := func() []Computer {
		return []Computer{
			{ID: store.MainComputer, Name: "Mac", System: "darwin", Reachable: true, Providers: []string{"codex"}, Room: 1, Disk: true},
			{ID: "pc", Name: "PC", System: "windows", Reachable: true, Seen: now, Providers: []string{"codex"}, Room: 4.5, Disk: true},
			{ID: "box", Name: "Box", System: "linux", Reachable: true, Seen: now, Access: store.AccessHigh, Servers: []string{"docs"}, Providers: []string{"codex", "claude"}, Room: 4.2, Disk: true},
		}
	}
	for _, c := range []struct {
		name    string
		demand  Demand
		change  func([]Computer)
		only    string
		ready   map[string]store.Readiness
		files   []string
		given   map[string]int
		want    string // the computer, "" for none
		awaited string
	}{
		{name: "the most room", want: "pc"},
		{name: "just given tasks count", given: map[string]int{"pc": 1}, want: "box"},
		{name: "full computers still work", given: map[string]int{"pc": 9, "box": 9, "main": 5}, want: "main"},
		{name: "the project's files, when about equal", files: []string{"box"}, want: "box"},
		{name: "nobody has tried the project there", ready: map[string]store.Readiness{}, want: "main"},
		{name: "not ready", ready: map[string]store.Readiness{"pc": no, "box": yes}, want: "box"},
		{name: "a system", demand: Demand{System: "linux"}, want: "box"},
		{name: "a system nobody was asked about", demand: Demand{System: "linux"}, ready: map[string]store.Readiness{}, want: "box"},
		{name: "a system that lacks something", demand: Demand{System: "linux"}, ready: map[string]store.Readiness{"box": no}},
		{name: "a system that nobody has", demand: Demand{System: "plan9"}},
		{name: "a system whose computer is away", demand: Demand{System: "linux"}, change: func(l []Computer) { l[2].Reachable = false }, awaited: "box"},
		{name: "a system whose computer is away for long", demand: Demand{System: "linux"}, change: func(l []Computer) { l[2].Reachable, l[2].Seen = false, now.Add(-time.Hour) }},
		{name: "access", demand: Demand{Access: store.AccessHigh}, want: "box"},
		{name: "Windows has the command tool", demand: Demand{Access: store.AccessMedium}, given: map[string]int{"box": 3}, want: "pc"},
		{name: "access nobody allows gives the card", demand: Demand{Access: store.AccessFull}, want: "main"},
		{name: "a connection", demand: Demand{Servers: []string{"docs"}}, want: "box"},
		{name: "a connection where no agent has tried the project", demand: Demand{Servers: []string{"docs"}}, ready: map[string]store.Readiness{}, awaited: "box"},
		{name: "a connection whose computer is away", demand: Demand{Servers: []string{"docs"}}, change: func(l []Computer) { l[2].Reachable = false }, awaited: "box"},
		{name: "a connection whose computer is away for long", demand: Demand{Servers: []string{"docs"}}, change: func(l []Computer) { l[2].Reachable, l[2].Seen = false, now.Add(-time.Hour) }, want: "main"},
		{name: "a connection where the project isn't ready", demand: Demand{Servers: []string{"docs"}}, ready: map[string]store.Readiness{"box": no}, want: "main"},
		{name: "a provider", demand: Demand{Provider: "claude"}, want: "box"},
		{name: "a provider without allowance", demand: Demand{Avoid: "codex"}, want: "box"},
		{name: "a program that can't be installed there", demand: Demand{Programs: []string{"engine", "tool"}}, change: func(l []Computer) { l[1].NoPrograms = []string{"tool"} }, want: "box"},
		{name: "one that no other computer gets", demand: Demand{Programs: []string{"tool"}}, change: func(l []Computer) { l[1].NoPrograms, l[2].NoPrograms = []string{"tool"}, []string{"tool"} }, want: "main"},
		{name: "one that the only computer with that system doesn't get", demand: Demand{System: "linux", Programs: []string{"tool"}}, change: func(l []Computer) { l[2].NoPrograms = []string{"tool"} }},
		{name: "it couldn't before", demand: Demand{Not: map[string]string{"pc": "no engine"}}, want: "box"},
		{name: "away", change: func(l []Computer) { l[1].Reachable = false }, want: "box"},
		{name: "no disk space", change: func(l []Computer) { l[1].Disk = false }, want: "box"},
		{name: "no disk space on the main one", given: map[string]int{"pc": 9, "box": 9}, change: func(l []Computer) { l[0].Disk = false }, want: "pc"},
		{name: "no disk space anywhere", change: func(l []Computer) { l[0].Disk, l[1].Disk, l[2].Disk = false, false, false }, want: "main"},
		{name: "too little memory", change: func(l []Computer) { l[1].Small = true }, want: "box"},
		{name: "too little memory, and nobody else has room", given: map[string]int{"main": 9}, change: func(l []Computer) { l[1].Small, l[2].Small = true, true }, want: "main"},
		{name: "the operator's choice", only: "box", want: "box"},
		{name: "the choice isn't asked", only: "box", ready: map[string]store.Readiness{"box": no}, demand: Demand{Not: map[string]string{"box": "no engine"}, Programs: []string{"tool"}}, change: func(l []Computer) { l[2].NoPrograms = []string{"tool"} }, want: "box"},
		{name: "the main one chosen", only: "main", want: "main"},
		{name: "the choice is away", only: "pc", change: func(l []Computer) { l[1].Reachable = false }, awaited: "pc"},
		{name: "the choice is away for long", only: "pc", change: func(l []Computer) { l[1].Reachable, l[1].Seen = false, now.Add(-time.Hour) }, want: "main"},
		{name: "asked for in the chat", demand: Demand{Asked: "box"}, only: "pc", given: map[string]int{"box": 9}, ready: map[string]store.Readiness{"box": no}, want: "box"},
		{name: "one asked for that was removed", demand: Demand{Asked: "Laptop"}, only: "box", want: "box"},
		{name: "one asked for that is away", demand: Demand{Asked: "PC"}, change: func(l []Computer) { l[1].Reachable = false }, awaited: "pc"},
		{name: "the choice can't", only: "pc", demand: Demand{Servers: []string{"docs"}}},
	} {
		list := fresh()
		if c.change != nil {
			c.change(list)
		}
		if c.ready == nil {
			c.ready = map[string]store.Readiness{"pc": yes, "box": yes}
		}
		got := Choose(list, c.demand, Allocation{Only: c.only, Ready: c.ready, Files: c.files, Given: c.given, Since: started}, now)
		if got.ID != c.want || got.Awaited.ID != c.awaited || (c.awaited != "") != got.Until.After(now) {
			t.Errorf("%s: %q does it, waits for %q until %v, want %q and %q. Not: %q", c.name, got.ID, got.Awaited.ID, got.Until, c.want, c.awaited, got.Why)
		}
	}
	list := fresh()
	list[1].Reachable, list[1].Seen = false, now.Add(-time.Hour)
	if got := Choose(list, Demand{}, Allocation{Only: "pc", Since: now.Add(-time.Minute)}, now); got.Awaited.ID != "pc" {
		t.Errorf("an app that has just started doesn't give a computer time to connect: %+v", got)
	}
	list[1] = Computer{ID: "pc", Name: "PC", System: "windows"} // all that is known before that
	for _, d := range []Demand{{System: "windows"}, {Servers: []string{"assets"}}} {
		if got := Choose(list, d, Allocation{Since: now.Add(-time.Minute)}, now); got.Awaited.ID != "pc" {
			t.Errorf("a part that needs %+v doesn't wait for it to connect: %+v", d, got)
		}
	}
	if got := Choose(list, Demand{System: "plan9"}, Allocation{Since: now.Add(-time.Minute)}, now); got.ID != "" || got.Awaited.ID != "" {
		t.Errorf("a part waits for a system that nobody has: %+v", got)
	}
}

// A task takes the same of every computer, so what counts is how much of one is
// free, and not which share of it.
func TestRoomIsAnAmount(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	strong := func(free, memory float64) float64 { return Room(10*free, 6500, memory*gb) }
	small := func(free, memory float64) float64 { return Room(4*free, 700, memory*gb) } // such as a Raspberry Pi 4
	for _, c := range []struct {
		name        string
		main, other float64
		given       map[string]int
		want        string
	}{
		{name: "a strong one half busy, a small one idle", main: strong(0.5, 20), other: small(1, 7), want: "main"},
		{name: "a small one half busy, a strong one half busy", main: small(0.5, 4), other: strong(0.5, 20), want: "other"},
		{name: "two equal ones, the main one busier", main: strong(0.4, 30), other: strong(0.8, 30), want: "other"},
		{name: "two equal ones, about as busy", main: strong(0.78, 30), other: strong(0.8, 30), want: "main"},
		{name: "two equal ones that got tasks just now", main: strong(1, 30), other: strong(1, 30), given: map[string]int{"main": 2, "other": 1}, want: "other"},
		{name: "a strong one whose processor is full", main: strong(0, 20), other: small(1, 7), want: "other"},
		{name: "a strong one whose memory is full", main: strong(0.9, 0.2), other: small(1, 7), want: "other"},
		{name: "a small one that has its task", main: strong(0, 20), other: small(1, 7), given: map[string]int{"other": 1}, want: "main"},
	} {
		list := []Computer{{ID: store.MainComputer, Reachable: true, Providers: []string{"codex"}, Room: c.main, Disk: true},
			{ID: "other", Reachable: true, Providers: []string{"codex"}, Room: c.other, Disk: true}}
		got := Choose(list, Demand{}, Allocation{Ready: map[string]store.Readiness{"other": {Ready: true}}, Given: c.given}, time.Now())
		if got.ID != c.want {
			t.Errorf("%s: %q gets it, with room for %.2f and %.2f tasks", c.name, got.ID, c.main, c.other)
		}
	}
	if speed := CoreSpeed(); speed < 10 || speed > 1e6 {
		t.Errorf("a core sorts %v times a second", speed)
	}
}
