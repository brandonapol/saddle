# ADR 0013: Saddle v2 is one engine over SQLite, headless turns, and the forge as the merger

- Status: Accepted (the owner's decision to cut over, #986)
- Issue: #955. Supersedes ADR 0002, ADR 0004, ADR 0005, ADR 0009, ADR 0010
  and ADR 0012, and with 0012 what it had superseded (ADR 0003, 0007, 0008,
  0011). Carries forward the principles of 0002 (any provider in either role)
  and 0004 (reconcile against the forge; no failure latches), bends 0005,
  accepts 0010 in a stronger form, and removes 0012's `after` stacking.
  Keeps ADR 0001 and ADR 0006.

## Context

v1 works but costs too much to keep working. It is about 120,000 lines
outside tests. State lives in the database, in roughly 40 JSON files beside
it, and in status derived by replaying events (#827, #921, #925). Two
processes can host the loops, kept apart by five lock files. Workers are
terminals whose state is guessed from the screen (ADR 0010's context). The
TUI hosts the loops and does I/O every second, so it is slow. Saddle
performs merges itself, so it has to model each repo rule and misses some
(#753).

The full design is `docs/ARCHITECTURE.md` (`docs/v2/ARCHITECTURE.md` until the
cutover, #986).

## Decision

1. All state is rows in `.saddle/state.db`. No state files.
2. A task has one stored state out of six (`ready`, `working`, `blocked`,
   `pr_open`, `merged`, `closed`) with a reason, changed only by one pure
   transition function.
3. One `saddle engine` per repo observes, plans with a pure function and
   applies idempotent actions. No process talks to it: every command, MCP
   server and the TUI read and write SQLite, and the engine notices.
4. Agents run as headless turns, one process per turn, on a single driver
   contract for claude, codex, grok and antigravity (#1066). A worker ends by
   calling the `finish` or `ask` MCP tool. Saddle reads no screen and runs no
   hooks.
5. The orchestrator is an agent like any other and is disposable: every
   turn starts from a digest of the database.
6. Every branch is cut from main and every PR targets main. `after` means
   "start once that task has merged".
7. The forge merges. Saddle opens the PR, validates it against the repo's
   rules, and asks for auto-merge or the merge queue.
8. Path claims become `Touches`, used only by the scheduler.
9. The TUI is a reader of the database and the logs, with no I/O in its
   update loop.

## Alternatives considered

- **Keep refactoring v1.** ADR 0012 and #827 do this. They remove the worst
  of the PR graph but leave the state files, both loop hosts, tmux and the
  TUI's I/O.
- **No engine: let the TUI or each command host the loops (ADR 0005).** That
  is v1. The loops stop when the TUI closes and the TUI can't be fast.
- **A daemon with socket RPC (`.out-of-scope/daemon.md`).** Still rejected.
  The engine has no RPC, and nothing fails when it is down.
- **Interactive agents in PTYs with screen manifests, as herdr does.** It
  suits a human driving many agents. Unattended, a turn with a typed result
  needs no detection at all.
- **Keep stacked PRs for `after`.** It keeps retargets and `rebase --onto`,
  which is where git and the forge drift apart. Waiting costs one CI run.
- **Rewrite in Rust for the TUI.** The slowness is I/O and re-rendering in
  the update loop, not Go.

## Consequences

- Dependent tasks run one after another, not stacked.
- Two tasks can edit the same file if neither declared it; the newer PR's
  agent fixes the conflict.
- A human can't type into a running worker. They message it or `attach`.
- Narrator, forecast, sentinel, planner view, runq, SRE mode, remote
  control, SSO, and the gemini and opencode drivers are not in 2.0. (GitLab
  returned in #1040, and antigravity joined in #1066.)
- v1 keeps shipping from the repo root until v2, in `v2/`, can build itself.
  (Done in #986: the rewrite is the repo, it ships as v0.2.0, and v1 is the
  tag `v0.1.0`. "v2" stays the name of this design.)
