// Package tui is the terminal UI: a reader of the database and attempt logs
// that does no I/O in its update loop.
//
// Three goroutines. The Reader watches the database and the selected task's
// log and sends the update loop immutable messages. The Model is the update
// loop: it changes State and draws frames from it, through Panes, and
// touches nothing else. The writer does the row writes the owner asks for,
// which panes return as Actions. A new screen is a new Pane: it needs no
// change to the reader or the update loop.
//
// The package writes no files and starts no processes. Tests hold it to
// its render budgets by counting operations (bench_test.go) and check by
// type that nothing the update loop can reach does I/O (app_lint_test.go).
package tui
