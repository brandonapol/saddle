// Package soak is the last check before v2 runs saddle's own development
// (#985). It has no code of its own: its tests run the real engine, store,
// state machine, turn wrapper and MCP server against the fake driver, the
// fake forge and a clock that only the test moves, take a seeded set of
// tickets with faults to their end, and check v2's invariants after every
// round. A failing seed prints itself; SOAK_SEED=n replays it, and
// SOAK_LONG=1 is the nightly run of a hundred tickets per seed.
package soak
