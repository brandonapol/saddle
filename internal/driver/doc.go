// Package driver is the contract for running one agent CLI turn and reading
// its stream: the Driver interface, the stream events and the normaliser
// that reads them, and the registry. The antigravity, claude, codex and grok
// drivers live below it, with a fake for tests and the contract suite they
// all pass (drivertest).
package driver
