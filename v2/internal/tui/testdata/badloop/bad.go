// Package badloop is a fixture: an update loop that does everything the
// TUI's may not. TestLintCatchesABadLoop checks each line marked "caught".
package badloop

import (
	"context"
	"os"
	"os/exec"
	"time"

	_ "github.com/brandonapol/saddle/v2/internal/git"
	"github.com/brandonapol/saddle/v2/internal/store"
)

type Source interface {
	Snapshot(ctx context.Context, since int64) (store.Snapshot, error)
}

type pane interface{ Render() string }

type filePane struct{}

func (filePane) Render() string {
	b, _ := os.ReadFile("x") // caught: reached through the pane interface
	return string(b)
}

type Model struct {
	db    *store.Store
	src   Source
	panes []pane
}

func (m *Model) Init() { _ = exec.Command("git") } // caught

func (m *Model) Update() {
	m.helper()
	go func() {
		_ = m.db.Tx(context.Background(), func(tx *store.Tx) error { // caught: a closure is still the loop's code
			return tx.Set("k", "v", "me") // caught
		})
	}()
}

func (m *Model) helper() {
	_, _ = m.db.Snapshot(context.Background(), 0) // caught: reached through a helper
	time.Sleep(time.Second)                       // caught
}

func (m *Model) View() string {
	_, _ = m.src.Snapshot(context.Background(), 0) // caught: the store behind an interface
	return m.panes[0].Render() + m.title(store.Task{})
}

// Reading a snapshot's values is not calling the store.
func (m *Model) title(t store.Task) string { return t.Name() + time.Now().String() }

// Not reachable from Update, View or Init: not reported.
func (m *Model) reader() { _, _ = os.ReadFile("x") }
