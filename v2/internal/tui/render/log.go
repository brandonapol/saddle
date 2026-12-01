package render

import (
	"slices"
	"strings"
)

// LogCap is how many lines a Log keeps. Older ones fall off.
const LogCap = 5000

// Log is the tail of an attempt's log: a ring of lines, each drawn the
// first time it is on screen and kept until the width changes. Appending
// draws nothing, so a flood of lines costs only the ones that show.
type Log struct {
	Renders int // lines drawn so far
	buf     []logLine
	head    int // the oldest line, once the ring is full
	back    int // lines scrolled back from the newest; 0 follows the tail
}

type logLine struct {
	raw   string
	width int
	rows  []string // drawn at width; nil until first shown
}

// Len is how many lines are held.
func (l *Log) Len() int { return len(l.buf) }

// Reset forgets every line.
func (l *Log) Reset() { l.buf, l.head, l.back = nil, 0, 0 }

// Append adds lines at the tail. A reader scrolled back keeps its place.
func (l *Log) Append(lines ...string) {
	for _, s := range lines {
		if len(l.buf) < LogCap {
			l.buf = append(l.buf, logLine{raw: s})
		} else {
			l.buf[l.head] = logLine{raw: s}
			l.head = (l.head + 1) % LogCap
		}
	}
	if l.back > 0 {
		l.back = min(l.back+len(lines), len(l.buf)-1)
	}
}

// Scroll moves by lines: positive goes back, negative toward the tail.
func (l *Log) Scroll(by int) { l.back = max(0, min(l.back+by, len(l.buf)-1)) }

// Seek scrolls to the nearest line match accepts, before (dir 1) or after
// (dir -1) the line that is under rows from the bottom of the screen, and
// puts it there. It reports whether there was one.
func (l *Log) Seek(dir, under int, match func(line string) bool) bool {
	for i := len(l.buf) - 1 - l.back - under - dir; i >= 0 && i < len(l.buf); i -= dir {
		if match(l.buf[(l.head+i)%len(l.buf)].raw) {
			l.back = max(0, len(l.buf)-1-i-under)
			return true
		}
	}
	return false
}

// Following reports whether the view shows the tail.
func (l *Log) Following() bool { return l.back == 0 }

// View returns the last height rows up to the scroll position. draw turns
// one log line into one or more rows; it is called only for lines on
// screen that were not yet drawn at this width.
func (l *Log) View(width, height int, draw func(line string, width int) string) string {
	rows := make([]string, 0, max(height, 0))
	for i := len(l.buf) - 1 - l.back; i >= 0 && len(rows) < height; i-- {
		e := &l.buf[(l.head+i)%len(l.buf)]
		if e.rows == nil || e.width != width {
			e.rows, e.width = strings.Split(draw(e.raw, width), "\n"), width
			l.Renders++
		}
		for j := len(e.rows) - 1; j >= 0 && len(rows) < height; j-- {
			rows = append(rows, e.rows[j])
		}
	}
	slices.Reverse(rows)
	return strings.Join(rows, "\n")
}
