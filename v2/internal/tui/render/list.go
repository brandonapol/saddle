package render

import "strings"

// Row names one row of a list and says when it must be drawn again.
type Row struct {
	Key     int64  // the same for the row's whole life
	Version uint64 // changes when what the row shows changes
}

// List is a scrolling list that draws only the rows on screen, and each of
// those only when its version, the width or whether it is selected changed
// since it was last drawn.
type List struct {
	Renders int // rows drawn so far
	top     int
	cells   map[int64]cell
}

type cell struct {
	version  uint64
	width    int
	selected bool
	text     string
}

// Top is the index of the first row on screen, for turning a click into a row.
func (l *List) Top() int { return l.top }

// View returns up to height lines, scrolled so the selected row shows.
// draw makes one row's line; it is called only for rows that changed.
func (l *List) View(rows []Row, selected, width, height int, draw func(i, width int, selected bool) string) string {
	if selected < l.top {
		l.top = selected
	}
	if selected >= l.top+height {
		l.top = selected - height + 1
	}
	l.top = max(0, min(l.top, len(rows)-height))
	if l.cells == nil || len(l.cells) > 2*len(rows)+height {
		l.cells = map[int64]cell{} // rows that left the list go with it
	}
	end := min(l.top+height, len(rows))
	lines := make([]string, 0, max(end-l.top, 0))
	for i := l.top; i < end; i++ {
		r, sel := rows[i], i == selected
		c, ok := l.cells[r.Key]
		if !ok || c.version != r.Version || c.width != width || c.selected != sel {
			c = cell{r.Version, width, sel, draw(i, width, sel)}
			l.cells[r.Key] = c
			l.Renders++
		}
		lines = append(lines, c.text)
	}
	return strings.Join(lines, "\n")
}
