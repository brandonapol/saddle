# A daemon (`saddled`) with socket RPC and an event bus

- Rejected in: #5 (closed as not planned). Recorded in ADR 0005.

## The idea
`saddle up` starts a long-lived `saddled`; every command, hook and MCP server
talks to it over JSON-RPC on `.saddle/saddled.sock`, and it publishes events
to the TUI.

## Why not
It is one more process to start, find, upgrade and restart, and its crash
takes every command with it. Hooks and MCP servers are short processes the
agent's CLI starts; making each of them reach a daemon adds a failure mode
for no gain. SQLite in WAL mode already lets many processes share state
safely.

## What saddle does instead
Commands, the MCP server and the TUI read and write `.saddle/state.db`
directly and never talk to a daemon. Saddle v2
([ADR 0013](../docs/adr/0013-saddle-v2.md)) runs one `saddle engine` per repo
with no RPC and no socket: every command still succeeds when the engine is
down, the next command restarts it, and running turns are not its children. A
daemon that commands must reach is still out of scope.
