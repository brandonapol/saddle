package turn

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/brandonapol/saddle/v2/internal/store"
	"golang.org/x/sys/unix"
)

// LogPath is an attempt's log: <state>/logs/t<task>/<attempt>.jsonl.
func LogPath(stateDir string, task, attempt int64) string {
	return filepath.Join(stateDir, "logs", fmt.Sprintf("t%d", task), fmt.Sprintf("%d.jsonl", attempt))
}

// Dir is an attempt's own directory, beside its log, where the files its
// driver asks for are written: <state>/logs/t<task>/<attempt>/.
func Dir(stateDir string, task, attempt int64) string {
	return strings.TrimSuffix(LogPath(stateDir, task, attempt), ".jsonl")
}

// lockLog opens an attempt's log for appending and takes its lock.
func lockLog(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%s is locked: a wrapper is already running this attempt", path)
	}
	return f, nil
}

// Spawn starts `exe turn` for an attempt as its own session leader, so it
// outlives the caller, and returns its pid. The caller takes the log's lock
// and hands it over, so Alive is true from before the wrapper exists until
// it dies. The wrapper's own stderr goes to the log: a line there that is
// not JSON is the wrapper failing. flags go before the attempt, e.g.
// "-idle=30m".
func Spawn(exe, stateDir string, task, attempt int64, flags ...string) (int, error) {
	log, err := lockLog(LogPath(stateDir, task, attempt))
	if err != nil {
		return 0, err
	}
	defer log.Close()
	args := append([]string{"turn", "-state", stateDir, "-log-fd", "3"}, flags...)
	cmd := exec.Command(exe, append(args, strconv.FormatInt(attempt, 10))...)
	cmd.Stderr, cmd.ExtraFiles = log, []*os.File{log}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	go func() { _ = cmd.Wait() }() // reap it if this process outlives it
	return cmd.Process.Pid, nil
}

// Alive reports whether an attempt's wrapper is running, by trying the lock
// on its log. If the lock can be taken the wrapper is dead: an attempt it
// left without an outcome is ended as a crash, turn_ended is applied to its
// task, and what is left of its CLI is killed.
func Alive(ctx context.Context, s *store.Store, stateDir string, attempt int64) (bool, error) {
	var att store.Attempt
	err := s.Tx(ctx, func(x *store.Tx) (err error) {
		att, err = x.Attempt(attempt)
		return err
	})
	if err != nil || att.Ended != 0 {
		return false, err
	}
	log, err := os.Open(LogPath(stateDir, att.Task, attempt))
	if err == nil {
		defer log.Close()
		if syscall.Flock(int(log.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return true, nil
		}
		killOrphans(log)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return false, end(ctx, s, att, crash("the turn wrapper died before it recorded an outcome"))
}

// killOrphans kills the CLI's process group of a dead wrapper, named by the
// log's start line. A pid can be reused, so it does nothing unless that
// process is still in the session the wrapper recorded.
func killOrphans(log *os.File) {
	for r := bufio.NewReader(log); ; {
		data, err := r.ReadBytes('\n')
		var l Line
		if json.Unmarshal(data, &l) == nil && l.Start != nil {
			if sid, err := unix.Getsid(l.Start.CLI); l.Start.CLI > 1 && err == nil && sid == l.Start.SID {
				_ = syscall.Kill(-l.Start.CLI, syscall.SIGKILL)
			}
			return
		}
		if err != nil {
			return
		}
	}
}
