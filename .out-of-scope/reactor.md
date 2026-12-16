# A single-goroutine reactor making every scheduling decision

- Rejected in: #45 (closed as not planned, descoped with #5). Recorded in
  `docs/backlog-audit.md` (at the tag `v0.1.0`) and ADR 0005.

## The idea
One event loop receives every input (hook events, git deltas, MCP calls,
train transitions, timers) and makes every scheduling decision, so decisions
are totally ordered and replayable.

## Why not
It needs one process that sees every input, which is the daemon of #5.
Without a daemon, inputs arrive in many short processes.

## What saddle does instead
Commands, the MCP server and the TUI read and write `.saddle/state.db`
directly, with no RPC or event bus to a central process. One `saddle engine`
per repo wakes on SQLite changes and forge polls, runs a pure
`core.Plan(observation)` over stored state, and applies idempotent actions.
See [ADR 0013](../docs/adr/0013-saddle-v2.md).
