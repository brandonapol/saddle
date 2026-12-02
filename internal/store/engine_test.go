package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// The machine's check slots: n takers hold one each, the next waits for a
// release, and a waiter whose context ends gives up.
func TestCheckSlotsAreSharedAndWaitedFor(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "checks")
	ctx := context.Background()
	first, err := CheckSlot(ctx, dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	second, err := CheckSlot(ctx, dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if slots, _ := filepath.Glob(filepath.Join(dir, "slot-*.lock")); len(slots) != 2 {
		t.Errorf("slot files = %v; want two numbered ones", slots)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := CheckSlot(short, dir, 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a third taker with both slots held got %v; want it to wait until its context ends", err)
	}
	got := make(chan error, 1)
	go func() {
		third, err := CheckSlot(ctx, dir, 2)
		if err == nil {
			third()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("a third taker did not wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	first()
	if err := <-got; err != nil {
		t.Fatalf("after a release the waiter got %v", err)
	}
	second()
}
