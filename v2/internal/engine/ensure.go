package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

// Running reports whether an engine holds the lock of this state directory.
func Running(stateDir string) bool {
	f, err := store.OpenLock(stateDir)
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil
}

// Ensure makes sure an engine of this build is running, or about to be: it
// starts `saddle2 engine --foreground` detached, as its own session leader,
// when none holds the lock. When one of another build does, it sets
// engine_stop so that engine exits between ticks, and starts this build's to
// take the lock after it. Every command that changes state calls it. Nothing
// waits for the engine or talks to it: a command has already recorded what
// it wants in the database.
func Ensure(ctx context.Context, s *store.Store, stateDir, build string) error {
	wait := 5 * time.Second
	if Running(stateDir) {
		snap, err := s.Snapshot(ctx, 0)
		if err != nil {
			return err
		}
		if hb, ok := snap.Heartbeat(); !ok || hb.Build == build {
			return nil
		}
		wait = time.Minute
		if err := s.Tx(ctx, func(x *store.Tx) error { return x.Set(store.EngineStop, build, "saddle "+build) }); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "engine", "--foreground", "-state", stateDir, "-wait", wait.String())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }() // reap it if this process outlives it
	return nil
}

// Stop asks the engine to exit and waits until it has. With turns it then
// interrupts every running turn. Nothing is lost: the next engine carries
// on from the database, and clears the request when it starts.
func Stop(ctx context.Context, s *store.Store, stateDir string, turns bool) error {
	if err := s.Tx(ctx, func(x *store.Tx) error { return x.Set(store.EngineStop, "down", "down") }); err != nil {
		return err
	}
	for deadline := time.Now().Add(15 * time.Second); Running(stateDir); time.Sleep(20 * time.Millisecond) {
		if ctx.Err() != nil || time.Now().After(deadline) {
			return errors.New("the engine has not stopped yet; it exits after its current tick")
		}
	}
	if !turns {
		return nil
	}
	return s.Tx(ctx, func(x *store.Tx) error {
		running, err := x.Running()
		for _, a := range running {
			// The pid is the wrapper's only while it holds its log's lock.
			if alive, _ := probe(turn.LogPath(stateDir, a.Task, a.ID)); alive && a.PID > 0 {
				_ = syscall.Kill(a.PID, syscall.SIGTERM)
			}
		}
		return err
	})
}
