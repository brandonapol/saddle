package render

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func rows(n int) []Row {
	out := make([]Row, n)
	for i := range out {
		out[i] = Row{Key: int64(i + 1)}
	}
	return out
}

func draw(i, width int, selected bool) string {
	mark := " "
	if selected {
		mark = ">"
	}
	return Fit(fmt.Sprintf("%srow %d", mark, i), width)
}

func TestListDrawsOnlyWhatIsOnScreenAndOnlyWhatChanged(t *testing.T) {
	var l List
	rs := rows(500)
	out := l.View(rs, 0, 20, 10, draw)
	if l.Renders != 10 || strings.Count(out, "\n") != 9 || !strings.HasPrefix(out, ">row 0") {
		t.Fatalf("first view drew %d rows:\n%s\nwant the 10 on screen of 500", l.Renders, out)
	}
	l.View(rs, 0, 20, 10, draw)
	if l.Renders != 10 {
		t.Errorf("an unchanged view drew %d more rows", l.Renders-10)
	}
	rs[3].Version++
	rs[400].Version++ // off screen
	l.View(rs, 0, 20, 10, draw)
	if l.Renders != 11 {
		t.Errorf("one row on screen changed and %d were drawn", l.Renders-10)
	}
	l.View(rs, 0, 30, 10, draw)
	if l.Renders != 21 {
		t.Errorf("a new width drew %d rows; want all 10 on screen", l.Renders-11)
	}
}

func TestListScrollsToKeepTheSelectionOnScreen(t *testing.T) {
	var l List
	rs := rows(100)
	l.View(rs, 0, 20, 10, draw)
	out := l.View(rs, 10, 20, 10, draw) // one past the bottom
	if l.Top() != 1 || !strings.Contains(out, ">row 10") || strings.Contains(out, "row 0 ") {
		t.Fatalf("top %d after selecting row 10:\n%s", l.Top(), out)
	}
	if l.Renders != 10+1 {
		t.Errorf("scrolling by one drew %d rows; want 1: the row that came on screen (the old selection went off it)", l.Renders-10)
	}
	l.View(rs, 99, 20, 10, draw)
	if l.Top() != 90 {
		t.Errorf("top %d after selecting the last row; want 90", l.Top())
	}
	if out := l.View(rs[:3], 2, 20, 10, draw); l.Top() != 0 || strings.Count(out, "\n") != 2 {
		t.Errorf("a list shorter than the screen: top %d, %q", l.Top(), out)
	}
	if out := l.View(nil, 0, 20, 10, draw); out != "" {
		t.Errorf("an empty list drew %q", out)
	}
}

func TestListForgetsRowsThatLeft(t *testing.T) {
	var l List
	for i := range 100 { // a hundred different lists of 10 rows pass through
		rs := rows(10)
		for j := range rs {
			rs[j].Key += int64(i * 10)
		}
		l.View(rs, 0, 20, 10, draw)
	}
	if len(l.cells) > 4*10 { // cleared once it passes twice the list and a screen
		t.Errorf("the cache holds %d rows for a list of 10", len(l.cells))
	}
}

func TestLogDrawsOnlyTheLinesOnScreen(t *testing.T) {
	var l Log
	for i := range 10000 {
		l.Append(fmt.Sprintf("line %d", i))
	}
	if l.Renders != 0 || l.Len() != LogCap {
		t.Fatalf("after appending: %d drawn, %d held; want 0 and %d", l.Renders, l.Len(), LogCap)
	}
	out := l.View(30, 40, Fit)
	if l.Renders != 40 || !strings.HasPrefix(out, "line 9960 ") || !strings.Contains(out, "\nline 9999 ") {
		t.Fatalf("drew %d lines; want the last 40:\n%s", l.Renders, out)
	}
	l.View(30, 40, Fit)
	l.Append("new")
	l.View(30, 40, Fit)
	if l.Renders != 41 {
		t.Errorf("one new line and %d drawn", l.Renders-40)
	}
	l.View(20, 40, Fit)
	if l.Renders != 81 {
		t.Errorf("a new width drew %d lines; want the 40 on screen", l.Renders-41)
	}
}

func TestLogKeepsItsPlaceWhenScrolledBack(t *testing.T) {
	var l Log
	for i := range 100 {
		l.Append(fmt.Sprintf("line %d", i))
	}
	l.Scroll(10)
	if out := l.View(30, 5, Fit); !strings.HasPrefix(out, "line 85 ") || !strings.Contains(out, "\nline 89 ") {
		t.Fatalf("scrolled back 10:\n%s", out)
	}
	l.Append("a", "b", "c")
	if out := l.View(30, 5, Fit); !strings.HasPrefix(out, "line 85 ") {
		t.Fatalf("new lines moved a reader who had scrolled back:\n%s", out)
	}
	l.Scroll(-LogCap)
	if out := l.View(30, 2, Fit); !strings.HasPrefix(out, "b ") {
		t.Fatalf("back at the tail:\n%s", out)
	}
	l.Scroll(LogCap)
	if out := l.View(30, 5, Fit); !strings.HasPrefix(out, "line 0 ") || strings.Contains(out, "\n") {
		t.Fatalf("scrolled all the way back should show the oldest line:\n%s", out)
	}
	l.Reset()
	if l.Len() != 0 || l.View(30, 5, Fit) != "" {
		t.Error("Reset left lines behind")
	}
}

func TestLogLinesMayTakeSeveralRows(t *testing.T) {
	var l Log
	l.Append("one", "two", "three")
	wrap := func(line string, width int) string { return Fit(line, width) + "\n" + Fit("  more of "+line, width) }
	out := l.View(20, 3, wrap)
	want := Fit("  more of two", 20) + "\n" + Fit("three", 20) + "\n" + Fit("  more of three", 20)
	if out != want || l.Renders != 2 {
		t.Fatalf("drew %d lines:\n%s\nwant the last 3 rows, from 2 lines", l.Renders, out)
	}
}

func TestMemoDrawsOncePerIDPerWidth(t *testing.T) {
	var m Memo
	text := func(s string) func() string { return func() string { return s } }
	for range 3 {
		if m.Get(1, 80, text("one")) != "one" || m.Get(2, 80, text("two")) != "two" {
			t.Fatal("wrong text")
		}
	}
	if m.Renders != 2 {
		t.Fatalf("%d draws for two messages at one width", m.Renders)
	}
	if m.Get(1, 60, text("narrow one")) != "narrow one" || m.Renders != 3 {
		t.Errorf("a new width should draw again: %d draws", m.Renders)
	}
	if len(m.text) != 1 {
		t.Errorf("the old width's text was kept: %d entries", len(m.text))
	}
}

func TestFitIsExactlyTheWidth(t *testing.T) {
	for _, s := range []string{"", "short", "exactly ten", strings.Repeat("long ", 20), "tab\tbed", "wide 日本語のテキスト here",
		"\x1b[1mbold and long enough to be cut\x1b[0m", "emoji 👩‍👩‍👧 family"} {
		for _, w := range []int{1, 5, 10, 11, 40} {
			if got := ansi.StringWidth(Fit(s, w)); got != w {
				t.Errorf("Fit(%q, %d) is %d cells wide: %q", s, w, got, Fit(s, w))
			}
		}
	}
	if Fit("anything", 0) != "" || Fit("abcdef", 4) != "abc…" {
		t.Error("Fit should cut with an ellipsis and give nothing for no width")
	}
}

func TestLogSeeksToALine(t *testing.T) {
	var l Log
	for i := range 100 {
		l.Append(fmt.Sprintf("line %d", i))
	}
	tens := func(line string) bool { return strings.HasSuffix(line, "0") }
	if !l.Seek(1, 4, tens) || l.Following() {
		t.Fatal("no line found going back")
	}
	if out := l.View(30, 5, Fit); !strings.HasPrefix(out, "line 90 ") {
		t.Fatalf("seeking back with 4 rows under should put line 90 at the top of 5 rows:\n%s", out)
	}
	l.Seek(1, 4, tens)
	if out := l.View(30, 5, Fit); !strings.HasPrefix(out, "line 80 ") {
		t.Fatalf("a second seek should go to line 80:\n%s", out)
	}
	if l.Seek(-1, 4, tens); !strings.HasPrefix(l.View(30, 5, Fit), "line 90 ") {
		t.Fatal("seeking forward should return to line 90")
	}
	if l.Seek(-1, 4, tens) {
		t.Error("there is no line ending in 0 after line 90")
	}
}
