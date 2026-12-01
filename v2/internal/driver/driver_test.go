package driver_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
)

// stub is a driver whose Parse is a function, to feed the normaliser what a
// careless driver might.
type stub struct {
	fake.Driver
	name  string
	parse func([]byte) []driver.Event
}

func (s stub) Name() string                     { return s.name }
func (s stub) Parse(line []byte) []driver.Event { return s.parse(line) }

func TestRegistry(t *testing.T) {
	if _, ok := driver.ByName("nobody"); ok {
		t.Fatal("ByName found a driver nobody registered")
	}
	driver.Register(stub{name: "zeta"})
	driver.Register(stub{name: "alpha"})
	driver.Register(stub{name: "zeta"}) // replaces, never panics
	if got := driver.Names(); !slices.Equal(got, []string{"alpha", "zeta"}) {
		t.Errorf("Names() = %q, want alpha then zeta", got)
	}
	if d, ok := driver.ByName("alpha"); !ok || d.Name() != "alpha" {
		t.Errorf("ByName(alpha) = %v, %v", d, ok)
	}
}

func TestOutcomesAreTheStateMachinesTurnEndedArgs(t *testing.T) {
	got := []string{string(driver.OK), string(driver.Crash), string(driver.Timeout),
		string(driver.Quota), string(driver.Auth), string(driver.Interrupted)}
	if want := core.Args[core.TurnEnded]; !slices.Equal(got, want) {
		t.Errorf("outcome kinds are %q; core.Transition takes %q", got, want)
	}
}

func TestClassify(t *testing.T) {
	quota := driver.Event{Kind: driver.Error, Err: driver.ErrQuota, Text: "limit", Reset: 1800000000}
	auth := driver.Event{Kind: driver.Error, Err: driver.ErrAuth, Text: "signed out"}
	other := driver.Event{Kind: driver.Error, Err: driver.ErrOther, Text: "boom"}
	text := driver.Event{Kind: driver.Text, Text: "hello"}
	end := driver.Event{Kind: driver.End}
	for _, c := range []struct {
		name string
		exit int
		tail []driver.Event
		want driver.Outcome
	}{
		{"clean", 0, []driver.Event{text, end}, driver.Outcome{Kind: driver.OK}},
		{"clean with nothing read", 0, nil, driver.Outcome{Kind: driver.OK}},
		{"quota carries the reset", 1, []driver.Event{text, quota}, driver.Outcome{Kind: driver.Quota, Reset: 1800000000, Detail: "limit"}},
		{"quota wins over a zero exit", 0, []driver.Event{quota, end}, driver.Outcome{Kind: driver.Quota, Reset: 1800000000, Detail: "limit"}},
		{"auth", 1, []driver.Event{auth}, driver.Outcome{Kind: driver.Auth, Detail: "signed out"}},
		{"the last of quota and auth decides", 1, []driver.Event{quota, auth}, driver.Outcome{Kind: driver.Auth, Detail: "signed out"}},
		{"crash says what the CLI said", 1, []driver.Event{text, other}, driver.Outcome{Kind: driver.Crash, Detail: "boom"}},
		{"crash with no error names the exit code", 137, []driver.Event{text}, driver.Outcome{Kind: driver.Crash, Detail: "exit 137"}},
		{"an end does not excuse a bad exit", 2, []driver.Event{end}, driver.Outcome{Kind: driver.Crash, Detail: "exit 2"}},
	} {
		if got := driver.Classify(c.exit, c.tail); got != c.want {
			t.Errorf("%s: Classify(%d) = %+v, want %+v", c.name, c.exit, got, c.want)
		}
	}
}

func TestNormaliserHoldsTheStreamRules(t *testing.T) {
	// One line may carry several events; the driver here is careless in
	// every way the normaliser has to cover.
	d := stub{parse: func(line []byte) []driver.Event {
		switch string(line) {
		case "panic":
			panic("driver bug")
		case "made up":
			return []driver.Event{{Kind: "thinking"}, {Kind: driver.Text, Text: "kept"}}
		case "bare error":
			return []driver.Event{{Kind: driver.Error, Text: "no kind"}}
		case "end":
			return []driver.Event{{Kind: driver.End}, {Kind: driver.Text, Text: "after the end"}}
		}
		return []driver.Event{{Kind: driver.Text, Text: string(line)}}
	}}
	n := driver.NewNormaliser(d)
	if got := n.Line([]byte("panic")); got != nil {
		t.Errorf("a line the driver panics on gave %+v, want no events", got)
	}
	if got := n.Line([]byte("  \r\n")); got != nil {
		t.Errorf("a blank line gave %+v", got)
	}
	if got := n.Line([]byte("made up")); len(got) != 1 || got[0].Text != "kept" {
		t.Errorf("an event of an unknown kind was not dropped alone: %+v", got)
	}
	if got := n.Line([]byte("bare error")); len(got) != 1 || got[0].Err != driver.ErrOther {
		t.Errorf("an error with no kind = %+v, want kind other", got)
	}
	if n.Ended() {
		t.Error("Ended before an end event")
	}
	if got := n.Line([]byte("end")); len(got) != 1 || got[0].Kind != driver.End {
		t.Errorf("end line = %+v, want the end event alone", got)
	}
	if got := n.Line([]byte("more")); got != nil || !n.Ended() {
		t.Errorf("a line after the end gave %+v (ended %v)", got, n.Ended())
	}
	if tail := n.Tail(); len(tail) != 3 || tail[2].Kind != driver.End {
		t.Errorf("Tail() = %+v, want kept, the error and the end", tail)
	}
}

func TestNormaliserRunReadsEveryLine(t *testing.T) {
	long := strings.Repeat("x", 3<<20) // longer than any scanner buffer
	n := driver.NewNormaliser(stub{parse: func(line []byte) []driver.Event {
		return []driver.Event{{Kind: driver.Text, Text: string(line)}}
	}})
	var raws []string
	events := 0
	err := n.Run(strings.NewReader("one\r\n\n"+long+"\nlast, with no newline"), func(raw []byte, ev []driver.Event) {
		raws = append(raws, string(raw))
		events += len(ev)
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"one", "", long, "last, with no newline"}; !slices.Equal(raws, want) {
		t.Errorf("Run gave %d raw lines, want one, a blank, the long one and the last", len(raws))
	}
	if events != 3 {
		t.Errorf("events = %d, want 3: the blank line has none", events)
	}
	if tail := n.Tail(); len(tail) != 3 {
		t.Errorf("Tail() holds %d events, want 3", len(tail))
	}
	for i := 0; i < 2*driver.TailSize; i++ {
		n.Line([]byte("more"))
	}
	if tail := n.Tail(); len(tail) != driver.TailSize {
		t.Errorf("Tail() holds %d events, want the last %d", len(tail), driver.TailSize)
	}
}

// terminal reports whether a line of the fake's stream says the turn is
// over, without using the driver's own Parse.
func terminal(line []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(line, &fields) != nil {
		return false
	}
	for k, v := range fields {
		var s string
		if strings.EqualFold(k, "kind") && json.Unmarshal(v, &s) == nil && s == "end" {
			return true
		}
	}
	return false
}

func FuzzNormaliser(f *testing.F) {
	for _, s := range []fake.Script{fake.Finishes(), fake.QuotaError(1800000000), fake.Crashes()} {
		var stream []byte
		for _, step := range s {
			if step.Emit != nil {
				line, _ := json.Marshal(step.Emit)
				stream = append(append(stream, line...), '\n')
			}
			stream = append(stream, step.Raw...)
		}
		f.Add(stream)
	}
	f.Add([]byte("{\"kind\":\"end\"\n}\n\x00{\"KIND\":\"end\"}"))
	f.Add([]byte(`{"kind":"end","kind":"text"}` + "\n" + `[{"kind":"end"}]` + "\n" + `"end"`))
	f.Fuzz(func(t *testing.T, stream []byte) {
		n := driver.NewNormaliser(fake.Driver{})
		sawTerminal, ended := false, false
		err := n.Run(bytes.NewReader(stream), func(raw []byte, events []driver.Event) {
			sawTerminal = sawTerminal || terminal(raw)
			for _, e := range events {
				if ended {
					t.Fatalf("an event after the end: %+v", e)
				}
				if e.Kind == driver.End {
					if !sawTerminal {
						t.Fatalf("an end event with no terminal line; last line %q", raw)
					}
					ended = true
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if ended != n.Ended() {
			t.Fatalf("Ended() = %v, but the events say %v", n.Ended(), ended)
		}
	})
}
