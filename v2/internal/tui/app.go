package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/tui/render"
)

// Narrow is the width, in columns, under which one pane shows at a time.
const Narrow = 80

// Config is what the TUI is started with.
type Config struct {
	Source Source
	// LogPath names the log file to follow for a task, or "" when it has
	// none yet. The reader goroutine calls it. Nil follows no log.
	LogPath func(task int64) string
	// Panes are the screen, left to right. Nil is a task list and a log.
	Panes []Pane
	// Screen, when set, is the only pane and draws the whole terminal: the
	// header, the layout and the footer are its own (internal/tui/views).
	Screen Pane
	// Theme gives the terminal its ground and text colours. Nil leaves them.
	Theme *Theme
	// Readable turns one line of a log into the lines to show, or none. The
	// reader goroutine calls it. Nil shows the log as it is written.
	Readable func(raw string) []string
	// Tool runs one of saddle's tools as the owner (mcp.Do), for the writes
	// that have one. The writer goroutine calls it. Nil writes the rows here.
	Tool func(ctx context.Context, name string, args map[string]any) (summary string, err error)
	// Attach takes the terminal to a task's agent, and OpenPR shows a PR in
	// the browser. The writer goroutine calls them. Nil is not available yet.
	Attach func(ctx context.Context, task int64) error
	OpenPR func(ctx context.Context, pr int64) error
	// Trace, when set, gets one line of timings per frame.
	Trace io.Writer
}

// State is everything a frame is drawn from. Only the update loop changes
// it, and panes only inside their Update.
type State struct {
	Snap  store.Snapshot // the latest; never changed in place
	Seq   int            // snapshots taken so far: 0 until the first arrives
	Now   int64          // the time to draw ages from, Unix milliseconds: the reader's clock
	Gaps  int            // snapshots that reported a gap: drop anything built up from events
	Tasks []store.Task   // Snap.Live, then Snap.Ended
	Rows  []render.Row   // one per task, for a render.List

	Selected      int // index into Tasks
	Focus         int // index of the pane that gets the keys
	Width, Height int // the terminal; 0 until it reports its size
	Log           *render.Log
	Status        string // the last write's result, or a read error

	also *atomic.Int64 // the reader's second log
}

// Task is the selected task; ok is false when there are none.
func (s *State) Task() (t store.Task, ok bool) {
	if s.Selected < 0 || s.Selected >= len(s.Tasks) {
		return t, false
	}
	return s.Tasks[s.Selected], true
}

// Select moves the selection to row i, or the nearest row there is.
func (s *State) Select(i int) { s.Selected = max(0, min(i, len(s.Tasks)-1)) }

// Pane is one region of the screen. Both methods run in the update loop, so
// neither may read a file, the database, a process or the network: draw
// from State, and return Actions for anything that must be written.
type Pane interface {
	Title(s *State) string
	// Update gets key presses when the pane has the focus, and clicks and
	// wheel turns inside it with X and Y measured from its top left. It
	// reports whether it used the message; an unused key goes to the
	// global keys (tab, q).
	Update(s *State, msg tea.Msg) (used bool, acts []Action)
	// Render draws the pane: at most height lines, each exactly width
	// cells wide, which is what render.Fit returns.
	Render(s *State, width, height int) string
}

// Model is the update loop. It reads no file, database, process or network.
type Model struct {
	S      *State
	Frames int // frames drawn so far

	panes    []Pane
	full     bool // the one pane draws the whole terminal
	theme    *Theme
	reader   *Reader
	writes   chan Action
	trace    *tracer
	followed int64 // the task whose log is in S.Log
}

// New builds the model and its reader without starting anything.
func New(cfg Config) *Model {
	if len(cfg.Panes) == 0 {
		cfg.Panes = []Pane{&TaskPane{}, LogPane{}}
	}
	m := &Model{S: &State{Log: &render.Log{}}, panes: cfg.Panes, writes: make(chan Action, 64), theme: cfg.Theme,
		reader: &Reader{src: cfg.Source, logPath: cfg.LogPath, readable: cfg.Readable}}
	m.S.also = &m.reader.also
	if cfg.Screen != nil {
		m.panes, m.full = []Pane{cfg.Screen}, true
	}
	if cfg.Trace != nil {
		m.trace = &tracer{ch: make(chan frameTime, 1024)}
	}
	return m
}

// Run shows the TUI until the owner quits or ctx ends.
func Run(ctx context.Context, cfg Config, opts ...tea.ProgramOption) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := New(cfg)
	p := tea.NewProgram(m, append([]tea.ProgramOption{tea.WithContext(ctx)}, opts...)...)
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := m.reader.Run(ctx, p.Send); err != nil {
			p.Send(SnapshotMsg{Err: err})
		}
	})
	wg.Go(func() { writeLoop(ctx, cfg, m.writes, p.Send) })
	if m.trace != nil {
		wg.Go(func() { m.trace.run(ctx, cfg.Trace) })
	}
	_, err := p.Run()
	cancel()
	wg.Wait()
	return err
}

// Init starts nothing: the first frame needs no read.
func (m *Model) Init() tea.Cmd { return nil }

// Update handles one message.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	defer m.trace.updated(time.Now())
	s := m.S
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		s.Width, s.Height = msg.Width, msg.Height
	case SnapshotMsg:
		m.swap(msg)
		m.tell(msg)
	case ClockMsg:
		s.Now = msg.At
		m.tell(msg)
	case LogMsg:
		if msg.Task == m.followed {
			if msg.Reset {
				s.Log.Reset()
			}
			s.Log.Append(msg.Lines...)
		} else {
			m.tell(msg) // the other log the reader follows: a pane asked for it
		}
	case ResultMsg:
		s.Status = msg.String()
	case tea.MouseClickMsg:
		if i, mouse, ok := m.paneAt(tea.Mouse(msg)); ok {
			s.Focus = i
			_, acts := m.panes[i].Update(s, tea.MouseClickMsg(mouse))
			m.queue(acts)
		}
	case tea.MouseWheelMsg:
		if i, mouse, ok := m.paneAt(tea.Mouse(msg)); ok {
			_, acts := m.panes[i].Update(s, tea.MouseWheelMsg(mouse))
			m.queue(acts)
		}
	case tea.KeyPressMsg:
		used, acts := m.panes[s.Focus].Update(s, msg)
		m.queue(acts)
		if !used {
			switch msg.String() {
			case "q", "ctrl+c":
				return m, tea.Quit
			case "tab":
				s.Focus = (s.Focus + 1) % len(m.panes)
			case "shift+tab":
				s.Focus = (s.Focus + len(m.panes) - 1) % len(m.panes)
			}
		}
	}
	// Follow the selected task's log.
	if t, _ := s.Task(); t.ID != m.followed {
		m.followed = t.ID
		s.Log.Reset()
		m.reader.Follow(t.ID)
	}
	return m, nil
}

// swap takes a new snapshot, keeping the selection on the same task.
func (m *Model) swap(msg SnapshotMsg) {
	s := m.S
	if msg.Err != nil {
		s.Status = "reading the database failed: " + msg.Err.Error()
		return
	}
	was, _ := s.Task()
	s.Snap, s.Tasks, s.Rows, s.Now = msg.Snap, msg.Tasks, msg.Rows, msg.Snap.At
	s.Seq++
	if msg.Snap.Gap {
		s.Gaps++
	}
	for i, t := range s.Tasks {
		if t.ID == was.ID {
			s.Selected = i
			break
		}
	}
	s.Select(s.Selected)
}

// tell passes every pane a message that is not the owner's input: a new
// snapshot, the clock, or lines of a log other than the selected task's.
func (m *Model) tell(msg tea.Msg) {
	for _, p := range m.panes {
		_, acts := p.Update(m.S, msg)
		m.queue(acts)
	}
}

// Also has the reader follow a second log, the orchestrator's. Its lines
// reach the panes as LogMsgs. A pane calls it: it only stores the id.
func (s *State) Also(task int64) {
	if s.also != nil {
		s.also.Store(task)
	}
}

// queue hands actions to the writer goroutine without waiting for it.
func (m *Model) queue(acts []Action) {
	for _, a := range acts {
		select {
		case m.writes <- a:
		default:
			m.S.Status = a.String() + ": not sent, earlier writes are still waiting"
		}
	}
}

// rect is where a pane's body is on screen. A pane with no width is hidden.
type rect struct{ x, y, w, h int }

const (
	chrome = 3 // the header, the pane titles and the footer
	rule   = " │ "
)

// layout places the panes: side by side, or only the focused one when the
// terminal is narrow.
func (m *Model) layout() (rects []rect, width int) {
	width, height := m.S.Width, m.S.Height
	if width == 0 {
		width, height = Narrow, 24 // before the terminal has said
	}
	rects = make([]rect, len(m.panes))
	if m.full {
		rects[0] = rect{0, 0, width, height}
		return rects, width
	}
	h, n := max(height-chrome, 1), len(m.panes)
	if width < Narrow || n == 1 {
		rects[m.S.Focus] = rect{0, 2, width, h}
		return rects, width
	}
	x := 0
	for i := range rects {
		w := width * 2 / 5 // the first pane; the rest share what is left
		if i > 0 {
			w = (width-width*2/5)/(n-1) - len([]rune(rule))
		}
		rects[i] = rect{x, 2, w, h}
		x += w + len([]rune(rule))
	}
	return rects, width
}

// paneAt finds the pane under a mouse position and moves the position to
// that pane's own coordinates.
func (m *Model) paneAt(mouse tea.Mouse) (int, tea.Mouse, bool) {
	rects, _ := m.layout()
	for i, r := range rects {
		if mouse.X >= r.x && mouse.X < r.x+r.w && mouse.Y >= r.y && mouse.Y < r.y+r.h {
			mouse.X, mouse.Y = mouse.X-r.x, mouse.Y-r.y
			return i, mouse, true
		}
	}
	return 0, mouse, false
}

var bold = lipgloss.NewStyle().Bold(true)

// View draws one frame from the state.
func (m *Model) View() tea.View {
	start := time.Now()
	s := m.S
	rects, width := m.layout()
	if m.full {
		v := tea.NewView(m.panes[0].Render(s, width, rects[0].h))
		v.AltScreen, v.MouseMode = true, tea.MouseModeCellMotion
		if m.theme != nil {
			v.BackgroundColor, v.ForegroundColor = m.theme.Ground, m.theme.Fore
		}
		m.Frames++
		m.trace.frame(start)
		return v
	}
	var b strings.Builder
	b.Grow((width + 8) * (rects[s.Focus].h + chrome))
	b.WriteString(bold.Render(render.Fit(fmt.Sprintf("saddle  %d live  %d ended  %d questions",
		len(s.Snap.Live), len(s.Snap.Ended), len(s.Snap.Questions)), width)))
	cols := make([][]string, len(m.panes))
	for i, p := range m.panes {
		if r := rects[i]; r.w > 0 {
			title := render.Fit(fmt.Sprintf("%d %s", i+1, p.Title(s)), r.w)
			if i == s.Focus {
				title = bold.Render(title)
			}
			cols[i] = append([]string{title}, strings.Split(p.Render(s, r.w, r.h), "\n")...)
		}
	}
	// Panes return lines of exactly their width, so joining them measures
	// nothing: a short pane is filled out with blanks.
	for row := 0; row <= rects[s.Focus].h; row++ {
		b.WriteByte('\n')
		for i, col := range cols {
			if col == nil {
				continue
			}
			if rects[i].x > 0 {
				b.WriteString(rule)
			}
			if row < len(col) && col[row] != "" {
				b.WriteString(col[row])
			} else {
				b.WriteString(strings.Repeat(" ", rects[i].w))
			}
		}
	}
	footer := s.Status
	if footer == "" {
		footer = "tab next pane  q quit"
	}
	b.WriteString("\n" + render.Fit(footer, width))
	v := tea.NewView(b.String())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	m.Frames++
	m.trace.frame(start)
	return v
}
