// Package turn is the detached wrapper that runs one turn of an agent CLI,
// writes its log and records its outcome. It may write attempt log files and
// the files a driver asks for, all under <state>/logs/.
//
// The engine starts a wrapper with Spawn and never waits for it: the wrapper
// leads its own session, so it and its CLI outlive the engine. It holds an
// exclusive flock on the attempt's log for as long as it lives, which is how
// Alive tells a running turn from a dead one. SIGTERM to the wrapper
// interrupts its turn.
//
// It uses process groups, sessions and flock, so it runs on Linux and macOS
// only.
package turn
