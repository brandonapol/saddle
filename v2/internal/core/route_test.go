package core

import "testing"

func turnsOn(p Provider, n int) Provider {
	p.Turns = n
	return p
}

func can(p Provider, caps ...string) Provider {
	p.Capabilities = caps
	return p
}

func TestRoute(t *testing.T) {
	const now = 10_000
	all := []Provider{claude, codex, grok}
	verified := grok
	verified.Verified = true
	for _, c := range []struct {
		name      string
		task      RouteTask
		providers []Provider
		routes    Routes
		want      string // provider:model
		why       string
	}{
		{"hard: the first in the hard list", RouteTask{Difficulty: "hard"}, all, listed,
			"claude:opus", "claude: first in the hard list with quota, 0 turns running"},
		{"mechanical: its own list", RouteTask{Difficulty: "mechanical"}, []Provider{claude, turnsOn(codex, 1), grok}, listed,
			"codex:luna", "codex: first in the mechanical list with quota, 1 turn running"},
		{"no difficulty is standard", RouteTask{}, all, listed,
			"claude:sonnet", "claude: first in the standard list with quota, 0 turns running"},
		{"the list's order wins over who is busier", RouteTask{}, []Provider{turnsOn(claude, 3), codex, grok}, listed,
			"claude:sonnet", "claude: first in the standard list with quota, 3 turns running"},
		{"a provider that is out is passed over, and so is one that is not verified",
			RouteTask{}, []Provider{out(claude, now+1), codex, grok}, listed,
			"codex:sol", "codex: first in the standard list with quota, 0 turns running"},
		{"grok is routed to once it is verified", RouteTask{}, []Provider{out(claude, now+1), codex, verified}, listed,
			"grok:", "grok: first in the standard list with quota, 0 turns running"},
		{"out with no reset time: until doctor passes", RouteTask{}, []Provider{out(claude, 0), codex}, listed,
			"codex:sol", "codex: first in the standard list with quota, 0 turns running"},
		{"a reset time that has passed: available again", RouteTask{}, []Provider{out(claude, now), codex}, listed,
			"claude:sonnet", "claude: first in the standard list with quota, 0 turns running"},
		{"every listed provider out: none", RouteTask{Difficulty: "hard"}, []Provider{out(claude, now+1), out(codex, 0), verified}, listed,
			":", "no provider: none is first in the hard list with quota"},
		{"Needs: only a provider with every capability", RouteTask{Needs: []string{"images", "web"}},
			[]Provider{can(claude, "images"), can(codex, "web", "images"), grok}, listed,
			"codex:sol", "codex: first in the standard list with quota and images, web, 0 turns running"},
		{"Needs nobody has: none", RouteTask{Needs: []string{"images"}}, all, listed,
			":", "no provider: none is first in the standard list with quota and images"},
		{"a difficulty with no list uses the standard list", RouteTask{Difficulty: "hard"}, all, Routes{"standard": {"codex:sol"}},
			"codex:sol", "codex: no hard list, first in the standard list with quota, 0 turns running"},
		{"no lists: among equals, the fewest running turns", RouteTask{}, []Provider{turnsOn(claude, 2), turnsOn(codex, 1), grok}, nil,
			"codex:", "codex: no list in [route], fewest turns running of those with quota, 1 turn running"},
		{"no lists and a tie: by name", RouteTask{}, []Provider{codex, claude, verified}, nil,
			"claude:", "claude: no list in [route], fewest turns running of those with quota, 0 turns running"},
		{"a listed provider the config does not have is passed over", RouteTask{}, all, Routes{"standard": {"gemini:pro", "codex"}},
			"codex:", "codex: first in the standard list with quota, 0 turns running"},

		{"named on the spawn: it wins over the list", RouteTask{Difficulty: "hard", Provider: "codex", Model: "luna"}, all, listed,
			"codex:luna", "codex: named on the spawn"},
		{"named on the spawn: not verified, and without what the ticket needs",
			RouteTask{Provider: "grok", Needs: []string{"images"}}, all, listed, "grok:", "grok: named on the spawn"},
		{"named on the spawn: still named on its later turns",
			RouteTask{Provider: "grok", Why: "grok: named on the spawn"}, all, listed, "grok:", "grok: named on the spawn"},
		{"named on the spawn and out: the task waits, it is not moved",
			RouteTask{Provider: "claude", Model: "opus"}, []Provider{out(claude, now+1), codex}, listed,
			":", "claude, named on the spawn, is out"},
		{"named on the spawn and unknown to the config", RouteTask{Provider: "fake"}, all, listed, "fake:", "fake: named on the spawn"},

		{"a routed task stays where its session is, whatever the list says now",
			RouteTask{Provider: "codex", Model: "sol", Why: "codex: first in the standard list with quota, 0 turns running"},
			all, listed, "codex:sol", "codex: first in the standard list with quota, 0 turns running"},
		{"a routed task whose provider is out is routed again, and takes over",
			RouteTask{Provider: "claude", Model: "sonnet", Why: "claude: first in the standard list with quota, 0 turns running"},
			[]Provider{out(claude, now+1), turnsOn(codex, 1), grok}, listed,
			"codex:sol", "codex: first in the standard list with quota, 1 turn running; taking over from claude"},
		{"a routed task with nowhere to go waits",
			RouteTask{Difficulty: "hard", Provider: "claude", Model: "opus", Why: "claude: first in the hard list with quota, 0 turns running"},
			[]Provider{out(claude, now+1), out(codex, now+9)}, listed, ":", "no provider: none is first in the hard list with quota"},
	} {
		provider, model, why := Route(c.task, c.providers, c.routes, now)
		if got := provider + ":" + model; got != c.want || why != c.why {
			t.Errorf("%s:\n got %s, %q\nwant %s, %q", c.name, got, why, c.want, c.why)
		}
	}
}

func TestAllOut(t *testing.T) {
	const now = 10_000
	for _, c := range []struct {
		name      string
		providers []Provider
		all       bool
		reset     int64
	}{
		{"one available", []Provider{out(claude, now+5), codex, grok}, false, 0},
		{"every verified provider out: the first reset", []Provider{out(claude, now+9), out(codex, now+5), grok}, true, now + 5},
		{"a reset that is not known does not count as the first", []Provider{out(claude, 0), out(codex, now+5)}, true, now + 5},
		{"no reset known", []Provider{out(claude, 0), out(codex, 0)}, true, 0},
		{"a reset that has passed", []Provider{out(claude, now), out(codex, now+5)}, false, 0},
		{"no providers at all", nil, false, 0},
	} {
		if all, reset := AllOut(c.providers, now); all != c.all || reset != c.reset {
			t.Errorf("%s: AllOut = %v, %d; want %v, %d", c.name, all, reset, c.all, c.reset)
		}
	}
	if UnknownReset != 3_600_000 {
		t.Errorf("UnknownReset = %d ms; want one hour", UnknownReset)
	}
}
