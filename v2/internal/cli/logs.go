package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/tui"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

func init() {
	register(Command{Name: "logs", Args: "[-f] <task>", Help: "print the log of a task's newest attempt as text", Example: "saddle2 logs -f t14", Run: logs})
}

// logs prints the newest attempt's log. With -f it keeps printing until the
// turn ends.
func logs(e *Env) error {
	follow := e.Flags.Bool("f", false, "keep printing as the turn runs, until it ends")
	args, err := e.Parse(1, 1)
	if err != nil {
		return err
	}
	task, err := strconv.ParseInt(strings.TrimPrefix(args[0], "t"), 10, 64)
	if err != nil {
		return e.usagef("%q is not a task: want a name like t14", args[0])
	}
	dir, err := e.State()
	if err != nil {
		return err
	}
	path := tui.NewestLog(filepath.Join(dir, "logs"))(task)
	if path == "" {
		return fmt.Errorf("t%d has no log: a task has one from its first turn, and `saddle2 status` shows whether it has started", task)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r, line, ended := bufio.NewReader(f), "", false
	for {
		part, err := r.ReadString('\n')
		line += part
		switch {
		case err == nil:
			ended = logLine(e.Stdout, line) || ended
			line = ""
		case err != io.EOF:
			return err
		case !*follow || ended:
			return nil
		default:
			time.Sleep(200 * time.Millisecond)
		}
	}
}

// logLine prints one line of an attempt's log (a turn.Line) as text, and
// says whether it is the turn's last.
func logLine(w io.Writer, raw string) (ended bool) {
	var l turn.Line
	if json.Unmarshal([]byte(raw), &l) != nil {
		fmt.Fprint(w, raw)
		return false
	}
	at := time.UnixMilli(l.TS).Format("15:04:05 ")
	switch {
	case l.Start != nil:
		fmt.Fprintln(w, at+"turn started: "+strings.Join(l.Start.Argv, " "))
	case l.Outcome != "":
		fmt.Fprintln(w, at+"turn ended: "+strings.TrimSpace(l.Outcome+" "+l.Detail))
	case l.Note != "":
		fmt.Fprintln(w, at+"saddle: "+l.Note)
	case len(l.Events) == 0: // a line the driver did not know
		fmt.Fprintln(w, at+"| "+l.Raw)
	}
	for _, ev := range l.Events {
		switch ev.Kind {
		case driver.Text:
			fmt.Fprintln(w, at+ev.Text)
		case driver.Tool:
			fmt.Fprintln(w, at+"["+ev.Tool+"] "+ev.Text)
		case driver.Error:
			fmt.Fprintf(w, "%serror (%s): %s\n", at, ev.Err, ev.Text)
		}
	}
	return l.Outcome != ""
}
