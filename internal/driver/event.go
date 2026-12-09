package driver

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"sync"
)

// Kind names a stream event. The set is closed: a driver maps whatever its
// CLI prints onto these six or onto nothing.
type Kind string

// Every stream event.
const (
	Session Kind = "session" // the id a later turn resumes with
	Text    Kind = "text"    // something the agent said
	Tool    Kind = "tool"    // a tool the agent called
	Usage   Kind = "usage"   // tokens and cost not reported before; they add up, unless Total
	Error   Kind = "error"   // the CLI reported a failure
	End     Kind = "end"     // the CLI said its turn is over
)

// ErrKind sorts an error event by what saddle does about it.
type ErrKind string

// Every kind of error event.
const (
	ErrQuota ErrKind = "quota" // out of quota or rate limited
	ErrAuth  ErrKind = "auth"  // not signed in
	ErrOther ErrKind = "other"
)

// Event is one thing a driver read from a turn's output. Each kind uses the
// fields its comment names and leaves the rest zero.
type Event struct {
	Kind    Kind    `json:"kind"`
	Session string  `json:"session,omitempty"` // session: the id
	Text    string  `json:"text,omitempty"`    // text; a tool's summary; an error's message
	Tool    string  `json:"tool,omitempty"`    // tool: its name
	In      int64   `json:"in,omitempty"`      // usage: input tokens
	Out     int64   `json:"out,omitempty"`     // usage: output tokens
	Cost    float64 `json:"cost,omitempty"`    // usage: dollars
	Total   bool    `json:"total,omitempty"`   // usage: In and Out are the session's running total, not what is new
	Err     ErrKind `json:"error,omitempty"`   // error: its kind
	Reset   int64   `json:"reset,omitempty"`   // quota error: unix time it resets; 0 if unknown
}

// TailSize is how many of a stream's last events Classify is given.
const TailSize = 16

// Normaliser turns a CLI's raw output into events, a line at a time, and
// holds what every driver's stream must obey whatever its Parse does: only
// the six kinds, and no panic. A stream may carry more than one end (a resumed
// claude session prints an empty result first); the last decides. It is safe
// for concurrent use, so stdout and stderr can feed one.
type Normaliser struct {
	parse func([]byte) []Event

	mu    sync.Mutex
	ended bool
	tail  []Event
}

// NewNormaliser reads d's stream.
func NewNormaliser(d Driver) *Normaliser { return &Normaliser{parse: d.Parse} }

// Line returns the events in one line of output, without its newline. A line
// the driver does not know, or one its Parse panics on, gives none: the
// caller keeps the raw line in the log either way.
func (n *Normaliser) Line(raw []byte) []Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	raw = bytes.TrimRight(raw, "\r\n")
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var out []Event
	for _, e := range n.safeParse(raw) {
		switch e.Kind {
		case Session, Text, Tool, Usage, End:
		case Error:
			if e.Err != ErrQuota && e.Err != ErrAuth {
				e.Err = ErrOther
			}
		default:
			continue
		}
		out = append(out, e)
		if e.Kind == End {
			n.ended = true
		}
	}
	n.tail = append(n.tail, out...)
	if len(n.tail) > TailSize {
		n.tail = append([]Event(nil), n.tail[len(n.tail)-TailSize:]...)
	}
	return out
}

func (n *Normaliser) safeParse(raw []byte) (events []Event) {
	defer func() {
		if recover() != nil {
			events = nil
		}
	}()
	return n.parse(raw)
}

// Run reads r to its end and calls fn for every line, of any length, with
// the raw line and its events. A last line with no newline counts.
func (n *Normaliser) Run(r io.Reader, fn func(raw []byte, events []Event)) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimRight(line, "\r\n")
			fn(line, n.Line(line))
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Ended reports whether the CLI has said a turn is over. It is not the last
// word: a resumed claude session prints an empty result before its real turn,
// so the stream goes on being read, and the turn is what its last end says.
func (n *Normaliser) Ended() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ended
}

// Tail returns the last events seen, at most TailSize, for Classify.
func (n *Normaliser) Tail() []Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Event(nil), n.tail...)
}
