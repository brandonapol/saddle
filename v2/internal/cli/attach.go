package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

func init() {
	register(Command{Name: "attach", Args: "[--yes] <task|orchestrator>", Help: "open the real CLI on a task's session, in its worktree; no turn starts meanwhile", Example: "saddle2 attach t14", Run: attach})
}

// AttachCommand is how the TUI attaches: it gives `saddle2 attach t<task>`
// to tea.ExecProcess, which suspends the TUI, lends the command the
// terminal, and redraws when it exits.
func AttachCommand(stateDir string, task int64) *exec.Cmd {
	return exec.Command(os.Args[0], "attach", "--state", stateDir, fmt.Sprintf("t%d", task))
}

// attach puts the marker on the task, stops its running turn, runs the
// provider's own CLI on its session until the human leaves it, then takes
// the marker off. The engine starts the task no turn in between.
func attach(e *Env) error {
	yes := e.Flags.Bool("yes", false, "interrupt the task's running turn without asking")
	args, err := e.Parse(1, 1)
	if err != nil {
		return err
	}
	s, dir, err := e.Open()
	if err != nil {
		return err
	}
	defer s.Close()
	ctx := context.Background()
	snap, err := s.Snapshot(ctx, 0)
	if err != nil {
		return err
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(args[0], "t"), 10, 64)
	for _, t := range snap.Live {
		if args[0] == "orchestrator" && t.Role == core.Orchestrator {
			id, err = t.ID, nil
		}
	}
	if err != nil {
		return e.usagef("%q is not a task: want a name like t14, or orchestrator once it has run", args[0])
	}
	me := store.Attached{PID: os.Getpid(), Started: store.ProcessStart(os.Getpid())}
	var t store.Task
	var d driver.Driver
	// The marker is written with the task's row in hand: from this
	// transaction on, the engine starts the task no turn.
	err = s.Tx(ctx, func(x *store.Tx) (err error) {
		if t, err = x.Task(id); err != nil {
			return fmt.Errorf("%w: `saddle2 status` shows every task", err)
		}
		last, err := x.LastAttempt(id)
		if err != nil {
			return err
		}
		other, taken, err := x.Attached(id)
		var known bool
		d, known = driver.ByName(last.Provider)
		switch {
		case err != nil:
			return err
		case taken:
			return fmt.Errorf("%s is attached to already, by process %d: leave that CLI first", t.Name(), other.PID)
		case t.Session == "" || !known:
			return fmt.Errorf("%s has no session to attach to: it gets one in its first turn, and `saddle2 status` shows whether that has started", t.Name())
		}
		return x.SetAttached(id, &me)
	})
	if err != nil {
		return err
	}
	defer func() { _ = s.Tx(ctx, func(x *store.Tx) error { return x.SetAttached(id, nil) }) }()
	if err := stopTurn(ctx, e, s, dir, t, *yes); err != nil {
		return err
	}
	c := d.Attach(t.Session)
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	// The orchestrator has no worktree: its session is in the repo.
	cmd.Dir, cmd.Env = cmp.Or(t.Worktree, filepath.Dir(dir)), append(os.Environ(), c.Env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = e.Stdin, e.Stdout, e.Stderr
	// ctrl-c is the CLI's to handle: saddle stays, to take the marker off.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	return cmp.Or(cmd.Run(), ensure(ctx, s, dir, e.Build))
}

// stopTurn ends the task's running turn once the human agrees: SIGTERM to
// its wrapper, which records interrupted. The marker is on already, so no
// other turn starts. A turn whose wrapper has not started within two
// seconds never will while the marker is on, and is left as it is.
func stopTurn(ctx context.Context, e *Env, s *store.Store, dir string, t store.Task, agreed bool) error {
	sent := false
	for began := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		var a store.Attempt
		if err := s.Tx(ctx, func(x *store.Tx) (err error) { a, err = x.LastAttempt(t.ID); return err }); err != nil {
			return err
		}
		switch waited := time.Since(began); {
		case a.ID == 0 || a.Ended != 0, a.PID == 0 && waited > 2*time.Second:
			return nil
		case waited > time.Minute:
			return fmt.Errorf("%s's turn has not stopped: `saddle2 logs %s` shows what it is doing", t.Name(), t.Name())
		case !agreed:
			fmt.Fprintf(e.Stdout, "%s's turn is running. Interrupt it and attach? [y/N] ", t.Name())
			var answer string
			_, _ = fmt.Fscanln(e.Stdin, &answer)
			if agreed = strings.HasPrefix(strings.ToLower(answer), "y"); !agreed {
				return errors.New("not attached: the turn carries on")
			}
			began = time.Now()
		case a.PID != 0 && !sent:
			// Alive ends an attempt whose wrapper died, so a pid that was
			// reused is never signalled.
			if sent, _ = turn.Alive(ctx, s, dir, a.ID); sent {
				_ = syscall.Kill(a.PID, syscall.SIGTERM)
			}
		}
	}
}
