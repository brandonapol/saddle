# Saddle architecture

Status: accepted ([ADR 0013](adr/0013-saddle-v2.md)), and the code on `main`
since the cutover (#986). Tracking epic: #955. "v2" is this design's name,
not a version number: it ships as v0.2.0, and v1 is the tag `v0.1.0`.

Saddle v2 is a harness of harnesses. One agent CLI (Claude Code, Codex,
Antigravity or Grok) is the orchestrator. It hands tasks to worker agents on
any of the four, each in its own git worktree, and saddle gets their work onto main as
one PR per task without anyone rebasing, retargeting or merging by hand.

v2 is a rewrite, not a refactor. v1 is about 120,000 lines of Go outside
tests, around 40 state files beside the database, five lock files and two
loop hosts. v2's budget is 20,000 lines, one database, one lock and one loop.

## What v2 keeps from v1

These are the things that make saddle worth using. Everything else is
negotiable.

1. **One parent agent.** You talk to one chat; it plans, spawns and reports.
2. **Any of four CLIs in either role.** Orchestrator and workers run on
   claude, codex, antigravity or grok, picked per task by difficulty and remaining quota.
3. **Isolation.** One task, one worktree, one branch, one PR (ADR 0012).
4. **Hands-off landing.** Nobody rebases by hand. A conflict or red CI goes
   back to the task that owns the branch. No model is ever the merger
   (ADR 0006).
5. **Approved work only.** Tickets enter through an explicit approval, and
   autopilot, infinite mode and loops keep the slots full from them.
6. **SQLite.** One file, any process can crash, restart reads the database.
7. **No latches.** Every blocked state has a self-service exit (#119).

## What v2 drops

| Dropped | Why | What covers the need |
|---|---|---|
| tmux workers and screen reading | Every state heuristic and timeout in ADR 0004's cluster C6 came from guessing at a screen | Headless turns with a typed result (below) |
| Hooks, path claims, symbol claims | Enforcement needs hooks, which only some CLIs have, and 546 unactioned `stack_warn` events show nobody acted on them | Schedule-time overlap on `Touches`, and fix in place |
| Stacked PRs, `after` on a branch | Retargets and `rebase --onto` are where the PR graph drifts from git | `after` waits for the merge; every PR targets main |
| Saddle's own merge queue and rebases | It re-implements the forge and bypasses repo rules | The forge merges: native auto-merge or merge queue |
| State files (`automerge.json`, `decisions.json`, …) | Shared tmp names, lost updates (#921), state nobody can query | Tables in `state.db` |
| Event-replayed status | Implicit state (#827) | One stored state per task, one transition function |
| `saddle up` hosting the loops | The TUI does I/O, so it is slow, and loops stop when it closes | One engine process; the TUI is a pure reader |
| Narrator, forecast, sentinel, planner DAG, runq, SRE mode, remote control, SSO, bridges, decision cards, checkpoints | Each is real work but none is the core loop | Out of v0.2.0. Each can return as a ticket against this design |

## Rules

A reviewer can check code against these.

1. **One store.** All state is rows in `.saddle/state.db`. The only other
   things saddle writes are worktrees, git refs, per-attempt log files
   (append-only) and one lock file. A test fails the build when a package
   other than `store` writes under `.saddle/`. One file is written outside
   the repo: `$XDG_CONFIG_HOME/saddle/credentials.toml` (default
   `~/.config/saddle/`), mode 0600, which holds the key for Jev and nothing
   else (see "Triage"). It is a secret, not state: no row, log, event or
   attempt file holds the key, and no command prints it.
2. **One state per task, stored.** A task's state is a column, changed only
   by `core.Transition`, in the same transaction as its event row. Nothing
   derives state by replaying events. Events are an audit log.
3. **Observe, plan, apply.** The engine reads the world (database, forge,
   processes), calls a pure `core.Plan(observation) []Action`, and applies
   each action idempotently. Facts the forge owns (PR open, merged, CI,
   mergeable) are read from the forge every time and cached only for display.
4. **No latch.** A failed action is a row in `retries` keyed by the action
   and a hash of its inputs. It backs off and resets when an input changes.
   A table test lists every non-terminal state and reason with its exits,
   one of which is always a command the owner or orchestrator can run.
5. **The forge merges.** Saddle opens a PR and asks the forge to merge it
   when the repo's rules are met. Saddle never merges, never posts a status
   and never rebases another task's branch locally.
6. **A worker is turns, not a terminal.** An agent runs as non-interactive
   invocations. A turn ends when the process exits. Saddle never reads a
   screen and never answers a prompt.
7. **The UI does no I/O in its update loop.** It never calls git, the forge
   or an agent CLI at all.
8. **Agents and the orchestrator are the same thing.** One driver contract
   and one runner serve both roles. The roles differ in tools and working
   directory.

## Processes

```
 you ── saddle up (TUI) ──────────────┐ reads state.db and attempt logs,
                                      │ writes inbox and settings rows
 your own agent CLI's session         │
   └─ saddle mcp --role orchestrator ─┤
                                      ▼
                          .saddle/state.db (SQLite, WAL)
                                      ▲
 saddle engine  (one per repo) ───────┤ observe → plan → apply
   ├─ forge (gh): one batched read per tick
   ├─ git: worktrees, fetch, push
   └─ starts ─▶ saddle turn <attempt>   (one per running turn, detached)
                   ├─ claude -p | codex exec | grok -p | saddle acp -- agy acp
                   │     in the worktree
                   │     └─ saddle mcp --role worker ────┘ finish, ask
                   └─ .saddle/logs/<task>/<attempt>.jsonl
```

- **`saddle engine`** is the only process that runs timers, talks to the
  forge, starts turns and pushes. It holds `.saddle/engine.lock` (a flock,
  so a dead engine never wedges the next). Any command that needs it starts
  it detached. It wakes on `PRAGMA data_version` changing, on a turn ending
  and on its forge poll interval.
- **`saddle turn <attempt>`** wraps one CLI invocation. It is its own
  session leader, so it outlives an engine restart. It writes the CLI's
  stream to the attempt's log, normalises it, and records the outcome in the
  database itself. It holds a flock on its log for as long as it runs: the
  engine learns that a turn died by taking that lock. The CLI leads its own
  process group, which the wrapper kills when the turn ends, so nothing an
  agent left in the background survives it. The files a driver asks for go
  in the attempt's directory beside the log, `logs/<task>/<attempt>/`.
- **`saddle mcp`** is a stdio MCP server started by an agent CLI. It reads
  its role, task and state directory from env (`SADDLE_ROLE`, `SADDLE_TASK`,
  `SADDLE_STATE`) and works on the database directly: every tool writes rows
  and returns, and none calls the forge, git or an agent.
- **`saddle up`** is the TUI: a reader with a few row writes.
- **`saddle <command>`** (spawn, message, answer, kill, retry, hold, mode,
  loop, status, logs, attach, doctor) writes rows and exits.

### Why this is not the daemon ADR 0005 rejected

ADR 0005 rejected a daemon because every command would depend on reaching it
over a socket, so its crash would take every command with it. Here no
process ever talks to the engine. Commands, the MCP server and the TUI read
and write SQLite; the engine notices. With the engine down every command
still succeeds, the intent is recorded, and the next command restarts it.
Running turns are not its children. v1 already has this process in two
versions (`saddle up` and `saddle plugin engine`) with `up.lock`,
`tui.lock`, `train.lock`, `engine.want` and `mod.alive` to keep them apart.
v2 has it once.

Upgrades: the engine records its build id. A newer binary that finds an
older engine sets `settings.engine_stop`; the engine exits between ticks and
the newer one takes the lock. Turns carry on.

### The engine's loop

In `internal/engine` and `internal/core/plan.go` (#968):

- **A tick** reads one snapshot of the database, probes the lock of each
  attempt that has no outcome, adds the last forge read and the time, and
  hands that observation to `core.Plan`. The engine wakes when the database
  changes, when one of its own actions finishes, and on a timer (the forge
  interval, the next retry, and every 5s while a turn runs, for a wrapper
  that died without writing anything).
- **`core.Plan(Observation) []Action`** is pure and remembers nothing. It
  decides from stored state what is left to do, at most one action per
  task, so a new engine plans exactly what the last one had not finished.
  It does not act on the effects `core.Transition` returns: those go to
  whichever process applied the event, which is often not the engine.
- **Apply.** Each action runs on its own goroutine under a deadline, one in
  flight per task. An apply function must be safe to run again after it was
  cut short anywhere, and must either change the state its action was
  planned from or fail. A failure, a recovered panic included, is the
  action's row in `retries` (key `<action>:t<task>`, a hash of the inputs
  it was planned from): it waits 1s, doubling to 5m, for as long as the
  inputs stay the same, and the row goes when it succeeds or is no longer
  planned.
- **The first actions.** `StartTurn` gives a ready task its slot, records
  the attempt with its messages in one transaction, and starts the wrapper
  only for an attempt whose log shows none ever ran. `CreateWorktree`
  calls `git.Repo.Create` and stores the result on the task's row, once.
  `CloseDeadAttempt` is `turn.Alive`. `Publish` is under "Publishing";
  `ObservePR`, `RequestMerge`, `CancelMerge`, `UpdateBranch`, `RetryFix` and
  `Unlabel` are under "Keeping PRs moving".
- **The inbox's actions** (#970). `Deliver` sends a blocked or published
  task that has undelivered messages back to work, with the `message`
  event; `StartTurn` then gives them to its turn. `Interrupt` sends SIGTERM
  to the wrapper of a running turn whose task was sent an interrupt, then
  makes the interrupt an ordinary message, so it is not planned twice.
  `NotifyOwner` sends the notifications that are due and adds their keys to
  `settings.notified`. See "Messages, questions and notifications" below.
- **`Triage`** (#992) asks Jev about one worker's question and writes the
  call and what it advised. See "Triage" below.
- **Adding an action** is a constant in `core.Dos`, a case in `core.Plan`,
  an apply function, and its row in the engine's `appliers` table. A test
  fails when an action has no apply function.
- **Stopping.** `settings.engine_stop` holds a build id (every engine but
  that build exits between ticks: how a newer binary takes over) or `down`
  (`saddle down`). An engine clears it when it starts, so it never keeps
  the next one out. `engine.Ensure` cannot order two builds, so "newer" is
  "the build of the command that ran last".

## Data model

```
tasks      id, ticket, title, prompt, role, state, reason, since,
           provider, model, session, branch, worktree, pr, touches (json),
           after (json), fix_attempts, held, created, difficulty, why
finishes   task, status, summary, pr_title, pr_body, at   -- the last `finish`
attempts   id, task, provider, model, argv, resume_argv, pid, started,
           ended, outcome, detail, tokens_in, tokens_out, cost, session
inbox      id, to_task, from, kind, body, created, delivered_attempt
questions  id, task, body, options (json), asked, answer, answered_by,
           triage              -- what triage advised; '' until Jev was asked
tickets    forge_id, title, body, approved_by, difficulty, touches,
           after, needs, state, reason, synced
prs        task, number, head_sha, state, checks, mergeable, review,
           observed            -- display cache; decisions re-read the forge
settings   key, value, updated, updated_by    -- autopilot, automerge, …
loops      id, prompt, target, every, until, max_runs, runs, next_at, ended
providers  name, available, out_until, detail
usage      minute, task, provider, model, tokens_in, tokens_out, cost
retries    key, inputs_hash, attempts, next_at, last_error
triage_calls  id, at, purpose, task, verdict, confidence, route,
           latency_ms, error, tokens_in        -- every call to Jev; a log
events     id, ts, task, kind, data           -- audit; never read for state
```

A task is identified by its id for life. A rebase changes a commit's hash
and nothing else about the task.

### Task states

| State | Meaning | Reasons | Exits |
|---|---|---|---|
| `ready` | waiting to start | `slot`, `after:<task>`, `overlap:<task>`, `no_provider`, `held`, `wake` (the orchestrator between turns) | a slot frees, the other task merges, a provider returns, `release`, `kill` |
| `working` | a turn is running or about to, or saddle is publishing its result | `new`, `message`, `unfinished`, `publishing`, `conflict`, `ci`, `check`, `rules` | the turn ends, `kill` |
| `blocked` | waiting on an answer | `question`, `gave_up`, `turn_failed`, `action_failed` | `answer`, `retry`, `kill` |
| `pr_open` | published | `checks`, `review`, `queue`, `conflict`, `ci` (its fix waits for a slot), `held` | merged, a slot for its fix (to `working`), PR closed, `kill` |
| `merged` | on main (terminal) | | |
| `closed` | ended without merging (terminal) | `killed`, `no_change`, `pr_closed` | `retry` reopens it |

Six states. `fixing`, `landed`, `queued`, `idle`, `parked`, `repairing`,
`needs_you` and `gave_up` are reasons on these, or gone.

## Agents: drivers and turns

A driver is data plus two functions. Four ship (claude, codex, grok,
antigravity) and a fake for tests.

```go
type Driver interface {
    Name() string
    Probe(ctx) (Info, error)            // installed, signed in, version
    Start(t Turn) Cmd                   // argv, env, files to write first
    Resume(t Turn, session string) Cmd
    Parse(line []byte) []Event          // text, tool, session, usage, error, end
    Classify(exit int, tail []Event) Outcome // ok, quota(reset), auth, crash, interrupted
}
```

A `Turn` names two directories: the worktree the CLI runs in, and the
attempt's own directory, where the files a `Cmd` asks for (an MCP config, for
example) are written, so nothing saddle generates lands in the worktree. A
stream normaliser wraps `Parse` and holds what every driver's stream obeys:
only those six events. A stream may carry several `end` events (a resumed
claude session prints an empty result first), and the last one decides.

| | claude | codex | grok | antigravity |
|---|---|---|---|---|
| start | `claude -p --output-format stream-json` | `codex exec --json --sandbox workspace-write` | `grok -p --output-format streaming-messages-json` | `saddle acp -- agy acp` |
| resume | `--resume <id>` | `codex exec resume <id>` | `-r <id>` | `saddle acp --session <id>` |
| MCP | `--mcp-config <file>` | generated `config.toml` | generated agent definition, `--agent <file>` | `--mcp <json>`, given to the session |
| unattended | allow and deny lists on the command line | sandbox flags | `--allow` / `--deny` | the bridge answers each permission request from `--allow` / `--deny` |

- **Antigravity runs behind a bridge.** `agy -p` reads MCP servers only from
  a file in the owner's home or in the workspace, so a turn could not be
  given saddle's server without writing in the worktree. Its ACP server
  (`agy acp`, the Agent Client Protocol: JSON-RPC on stdio) takes the
  servers, the working directory and the model per session, but ACP is a
  dialogue and a driver's command is one argv with a fixed stdin. So the
  driver's command is `saddle acp ... -- agy acp` (`internal/acp`): it opens
  or resumes the session, sends the prompt, answers what agy asks, and
  prints every line either side said, which is the stream the driver
  parses. It lives for one turn, writes no file and knows nothing of tasks.

- **Usage comes from the stream.** Each `usage` event is added to its
  attempt and to the `usage` row of that minute, task, provider and model
  (`store.AddUsage`). No transcript is read. A usage event marked `total`
  carries the session's running total, which is what codex prints on every
  turn: the store takes off what the attempts of that session already hold
  (`attempts.session`). A CLI that reports no cost is priced when the rows
  are read, from `[providers.<name>.price]`, and the figure is marked an
  estimate. `core.Window` sums a provider's quota period, the
  `[providers.<name>] window` that ends now, and gives its share of the
  provider's `budget`; `saddle usage` prints `core.Totals`, per task and
  provider.
- **A turn** is one invocation with one prompt. The first prompt is the task
  brief. Later prompts are the task's undelivered inbox rows.
- **A worker finishes by calling the MCP tool `finish`** with
  `status: done | no_change | blocked`, a summary, and for `done` the PR
  title and body. `ask` records a question and ends the turn as blocked. A
  turn that ends without either gets one follow-up turn saying so, then the
  task is `blocked: turn_failed`.
- **Messages arrive at turn boundaries.** To steer a running worker you send
  a message; it is delivered when the current turn ends, or at once with
  `--interrupt`, which stops the turn and resumes the session with it.
- **`saddle attach <task>`** suspends the TUI and opens the real CLI on the
  task's session in its worktree, for a human. Saddle starts no turn for a
  task while someone is attached. The marker is a settings row,
  `attached.t<id>`, holding the attaching process's pid and start time: it
  counts only while that process lives, so one left by a dead attach is
  ignored. A running turn is interrupted first, once the human agrees, and
  messages sent meanwhile wait in the inbox for the turn after the attach.
- **Permissions are decided before the turn.** Workers may edit and run
  commands inside their worktree and may not push. The orchestrator may run
  read-only git and `gh`, and may not edit files. Each driver says how its
  CLI spells that (`Driver.Permit`); the engine adds `[turn] idle_timeout`
  and `grace` and, last, `[providers.<name>] args`, and passes it all to
  `saddle turn` as `-arg`, `-allow`, `-deny` and `-env` flags
  (`Engine.turnFlags`).
  - **A push from inside a turn fails, whatever command spells it.** Every
    turn's environment carries git config (`GIT_CONFIG_COUNT`,
    `GIT_CONFIG_KEY_<n>`, `GIT_CONFIG_VALUE_<n>`, after any the owner's
    environment holds) that rewrites each URL of origin, for pushes only, to
    a path that does not exist and whose text says to call `finish`
    (`git.NoPush`). So `git -C . push`, `command git push`, a script and
    `git push <origin's url>` fail as `git push origin` does; fetch, commit
    and rebase are untouched; and a remote with another URL, such as a
    test's scratch origin, still takes a push. No hook is installed and no
    config file is written. The engine's own push runs outside any turn.
    It guards against habit, it is not a sandbox: unsetting the variables,
    `git -c remote.origin.pushurl=<url> push`, or pushing to another
    spelling of the URL (https for ssh, or the URL an `insteadOf` expands
    to) still pushes. `gh pr create` and `gh pr merge` are refused by the
    CLI's rules (claude, grok) or the missing network (codex) only: `gh`
    keeps the owner's token, which reading issues and PRs needs.
  - **claude**: `--permission-mode acceptEdits` (edits inside the worktree
    only), `Bash` allowed, and `git push`, `gh pr create` and `gh pr merge`
    denied by rule, which also catches `command git push` but not
    `git -C . push` or a script. Bash itself is not confined to the worktree.
    `--strict-mcp-config` is the default `[providers.claude] args`, so the
    owner's own MCP servers stay out; setting `args` replaces it.
  - **codex**: its sandbox is the permission. `--sandbox workspace-write`
    with `--add-dir` for what a commit in a worktree writes and no more
    (`git.CommitDirs`): the worktree's own git directory, which codex keeps
    read-only unless it is named, and the shared `objects`, `refs` and
    `logs`. The repo's `hooks` and `config` stay read-only, so a worker
    cannot plant a hook for the engine's git to run. The price: git cannot
    lock `packed-refs`, so a commit prints an `error:` line and succeeds,
    and deleting a branch fails. The sandbox has no network, so `gh` fails.
    The orchestrator gets a permission profile, everything read-only with
    the network on, so it reads git and `gh`; `--sandbox read-only` has no
    network. A sandbox alone holds neither role (#1025): when it refuses a
    write, codex asks for approval, and an owner whose own config has
    `approvals_reviewer = "auto_review"` has a reviewer that grants it,
    after which the command, or codex's file-edit tool, writes outside the
    sandbox: a real worker wrote a file in the main checkout that way. So
    every turn carries `approval_policy="never"`: a command's write outside
    what the sandbox allows fails as "Read-only file system", the edit
    tool's as "patch rejected", and a push that drops saddle's own guard
    cannot reach the network. Under "never" codex refuses an MCP tool that
    wants approval too, so the turn approves saddle's own
    (`mcp_servers.saddle.default_tools_approval_mode="approve"`). All of it
    is `-c` overrides; the owner's config is not written. The policy comes
    before `[providers.codex] args`, and codex reads the later `-c`, so an
    owner whose work needs an approval (a check that fetches from the
    network, say, which the sandbox refused before as it does now) sets
    `args = ["-c", 'approval_policy="on-request"']` and takes the reviewer
    back. Checked on real turns of codex-cli 0.172.0
    (`TestRealOrchestratorTurns`, `TestRealWorkerTurns`).
  - **grok**: the same rules as claude, not yet checked on a real turn.
  - **antigravity**: `agy acp` reads no rules for one session, so the
    bridge holds them, in agy's own spelling (`command(git push)`,
    `mcp(saddle/*)`, `write_file(*)`, `*`), and answers each permission
    request: a deny rule that matches any command of a line refuses it, and
    otherwise every command of the line needs an allow rule; a line with a
    redirect or a substitution needs a rule for every command. A turn
    cannot ask, so what no rule allows is refused. agy ends its turn at a
    refusal, as it does when its user says no, so the bridge prompts the
    session again, saying what was refused, up to five times: one turn of
    saddle's can be several of agy's, and each one's usage is added. A
    worker is allowed everything but `git push`, `gh pr create` and `gh pr
    merge`. agy never asks before an edit inside its workspace, so the
    orchestrator's session gets its attempt directory as the workspace:
    git and `gh` still read the repo from there, and an edit of a file of
    the repo is outside it, asked for and refused. What this does not hold:
    agy writes in the system's temp directory without asking, so a repo
    kept under it is not read-only to the orchestrator; an owner whose own
    agy settings approve every tool has nothing asked and so nothing
    refused; and the MCP servers of the owner's own agy config load beside
    saddle's. agy reports tokens when a prompt ends and no cost. Checked on
    real turns of agy 1.5.30 (`TestRealOrchestratorTurns`,
    `TestRealWorkerTurns`).
- **config.toml is read again when its mtime changes**, at the start of a
  tick. A file that does not load keeps the last good config, and the error
  is the `config_error` setting, which `status` shows.
- **`saddle config` edits config.toml by line**: `config.Set` changes a
  key's line, turns on its `#` example or adds it, so the file keeps its
  comments, and refuses text that would not load. `store.WriteConfig`
  writes it by a rename, and refuses when the file changed since it was
  read. The editor (`internal/tui/configedit`) does no I/O in its update
  loop: its save runs in a Cmd.
- Each driver has contract tests on recorded streams, and a canary runs one
  real turn per signed-in CLI, because their formats change: `make canary`
  (`SADDLE_CANARY=1`). It needs signed-in CLIs and spends quota, so it does
  not run in CI.

### Messages, questions and notifications

In `internal/core/inbox.go`, `internal/engine/deliver.go` and
`internal/store/inbox.go` (#970):

- **Once.** `startTurn` records the attempt and marks the task's undelivered
  messages as delivered by it in one transaction, and the wrapper's prompt
  is the rows that carry its attempt id. An engine that dies anywhere
  leaves either no attempt and the messages undelivered, or an attempt that
  owns them, which the next engine starts and does not make again.
- **A turn nobody read.** An attempt that ended as a crash with no pid
  recorded never started its CLI, so nothing read its prompt: the next
  turn of the task takes its messages back (`store.Requeue`). A CLI that
  did start is taken to have read its prompt, and is not told twice.
- **A turn that ended without `finish` or `ask`.** The engine puts a
  message saying so in the task's inbox in the transaction that records
  the follow-up attempt (`core.Unfinished`), unless that turn is another
  provider taking the task over, which is told that instead.
- **One cause, one message.** An engine message carries a key
  (`ci:<head sha>`, `conflict:<main sha>`); `store.Send` drops a second
  message to the same task with the same key, delivered or not.
- **The orchestrator's inbox.** A transition whose effects include
  `wake_orchestrator` (a task merged, closed or blocked) puts one row in
  the orchestrator's inbox in the same transaction, and `store.Ask` puts a
  worker's question there. That row is the wake: `Plan` starts a turn for an
  orchestrator that is `ready`, not held, and has undelivered messages. A
  held orchestrator is not woken, which is how an owner's own session
  (`saddle connect`, `wait`) keeps the inbox to itself.
- **Escalation is a time, not a state.** `core.OwnersAt` is when a question
  is the owner's: when it was asked for `ask_owner`, and `[questions]
  escalate_after` later for a worker's. The TUI and `status` compare it
  with the clock; an answer at any time ends it.
- **Notifications.** `core.Notices` lists what the owner is told of: each
  open question from the time it is theirs, and each task that is blocked on
  something other than a question (`gave_up`, `turn_failed`, `action_failed`). `NotifyOwner`
  sends each by `[notify] desktop` (`notify-send`, `osascript` on macOS)
  and `webhook` (a POST of `{"text": ...}`), then records its key. A send
  that fails is retried with the action's backoff; an engine that dies
  between a send and the record sends that one again.
- **The owner's commands.** `saddle message [--interrupt] <task> <body>`
  and `saddle answer <question> <answer>` call the orchestrator's `message`
  and `answer` tools as the owner.

### Triage

In `internal/triage`, `internal/engine/triage.go` and
`internal/store/triage.go` (#992). Jev is TypeSafe's decision model: it
picks one of the choices it is given and says how confident it is, for a
fraction of a cent.

- **What Jev decides.** One thing: who has to answer a worker's question.
  v1 also asked it what a terminal was showing; v2 has no terminal (rule
  6), and a turn ends with a typed outcome, so that purpose is gone. When
  a worker calls `ask`, the engine sends Jev the task's title, the question
  and its options, and asks: "Who has to answer this question from a coding
  agent?" The choices are `owner` (only the person who owns the project
  can: a product, scope, design, money or security decision, a secret or
  access, approval of something risky or irreversible) and `orchestrator`
  (another engineer who can read the ticket and the code can).
- **What the answer changes.** `owner` with a confidence of 0.6 or more
  (Jev's confidence is the margin between the choices) makes the question
  the owner's from when it was asked: `OwnersAt` returns that instead of
  `escalate_after` later, so the notification goes out at once. Nothing
  else changes. The question is still in the orchestrator's inbox and
  anyone may still answer it. `orchestrator`, or an unsure `owner`, is
  the default: what happens without Jev.
- **Advice, never a state.** The advice is a column on the question's row
  that `core.Plan` reads; no task's state or reason depends on it, and
  nothing waits for it. The call runs on no task's lane. With no key no
  call is planned. A call that fails (an HTTP error, a timeout, an answer
  that does not parse) is recorded as the default and is not tried
  again, so a failure costs a question nothing and Jev is asked once per
  question. Only 429 and 529 are retried, twice, inside the one call.
- **Every call is a row** in `triage_calls`, a failed one included, as v1
  did (#512): `saddle usage` adds a row for Jev with its calls, its input
  tokens and what they cost at list price. Prune drops old ones.
- **The key.** `saddle auth jev` reads it from stdin, or from a prompt that
  does not show it, and writes the credentials file through a temporary
  file and a rename; `--status` says whether one is set and where it comes
  from, `--clear` removes it. `triage.Key` looks in `JEV_TOKEN`, then
  `TYPESAFE_API_KEY`, then the file, each time it is needed: the engine is
  detached and long-lived, so it cannot count on a shell's environment,
  and a key stored while it runs is used by its next tick. Doctor says
  "Jev: on (file)", "on (env)" or "off", and off is not a failure.
- **What leaves the machine.** A question's text and its task's title go
  to `api.typesafe.ai`, and only once a key is set.

### The orchestrator

The orchestrator is a task with `role = orchestrator`, no worktree and the
orchestrator toolset. It runs the same way as a worker: the TUI's chat is its
inbox, and each message, question or finished task is a turn.

- **It is disposable.** Every turn's prompt starts with a short digest of
  current state from the database, so a fresh session on another CLI can take
  over at any time: quota failover, `/model`, or a crash. No conversation
  migration, no compaction emulation.
- **Bring your own session.** `saddle connect <cli>` installs the
  MCP server and a short brief into your own interactive CLI. That session
  then orchestrates with the same tools, and waits with the `wait` tool,
  which returns when something needs it. No bridges, plugin engine or mod.
- **Tools.** `status`, `tickets`, `spawn`, `message`, `answer`, `kill`,
  `retry`, `hold`, `release`, `mode`, `loop`, `ask_owner`, `wait`. Workers
  get `finish`, `ask` and `status`.

As built (#978):

- **The task is made on first use** (`store.Tx.Orchestrator`): by `saddle
  up`, by the owner's first `saddle message orchestrator ...`, by `saddle
  connect`, or by the first tool the owner's own session calls. Until it
  exists a task that ends has nobody to tell, and a worker's question goes
  to the owner when it escalates.
- **The brief** is one text, `internal/core/brief.md`, the same for every
  CLI and naming no provider. It is the task's prompt, so a new session
  reads it once; the engine sets it when a turn starts, with the repo's
  rules (`rules.Brief`) after it.
- **The digest** is `core.Digest`, a pure function of the tick's
  observation: modes, a budget that is reached, slots, providers that are out, each live task in one
  line, open questions and whose they are, and the tasks that changed state
  since the orchestrator's last turn started. Each list is cut to a fixed
  count, so it is under 60 lines whatever the database holds. `startTurn`
  writes it as an inbox row of kind `digest` in the transaction that
  records the attempt, and the wrapper puts it first in the prompt. The row
  before it is deleted, and the chat does not show digests.
- **Wakes are batched by the inbox.** While a turn runs, `Plan` plans
  nothing for the orchestrator; when it ends, every undelivered row is one
  turn's prompt. Infinite mode's standing prompt is such a row, so it is
  batched with the rest.
- **Its role is read-only**, through each driver's `Permit`, like any
  turn's. On claude it has no Edit, Write or NotebookEdit tool and only the
  read-only git and `gh` commands are allowed; on codex everything is
  read-only and nothing is approved; on antigravity the bridge allows the
  read-only git and `gh` commands and refuses every edit. A real turn on
  each reads with git and
  `gh`, has its writes refused, and spawns a task for each piece of work
  the owner names.
- **A turn that was cut short gives its messages back.** When a turn ends
  as `quota`, `crash`, `timeout` or `auth`, the next turn's transaction
  makes its messages undelivered again (`store.Tx.Reread`), because the
  session that read them may be gone. The digest says a message may be a
  repeat.
- **Failover.** `[orchestrator] provider` and `model` head a route list of
  the orchestrator's own, followed by `[route] standard` (or every provider
  when there is none), and `core.Route` picks from it afresh each turn. So
  a turn after a quota outcome runs on the next provider in a new session,
  the orchestrator goes back when its provider returns, and a change to the
  config takes effect on the next turn, with no restart: the engine reads
  `config.toml` again when it changes. With `[orchestrator]` unset it is
  routed like a standard task and stays where its session is.
- **`saddle connect <cli>`** writes two things into the repo and nothing
  outside it: the CLI's MCP entry for `saddle mcp` with `SADDLE_ROLE =
  orchestrator` and the state directory, and the brief as a skill.

  | | MCP entry | Skill | The owner then |
  |---|---|---|---|
  | claude | `.mcp.json` | `.claude/skills/saddle/SKILL.md` | approves the server when claude asks |
  | codex | `.codex/config.toml` | `.agents/skills/saddle/SKILL.md` | trusts the project: codex reads a project's config only then |
  | grok | `.grok/config.toml` | `.grok/skills/saddle/SKILL.md` | trusts the folder |
  | antigravity | `.agents/mcp_config.json` | `.agents/skills/saddle/SKILL.md` | trusts the folder |

  In a TOML config the entry is a marked block at the end; in a JSON one
  (`.mcp.json`, `.agents/mcp_config.json`) it is the `saddle` key of
  `mcpServers`, and the file is written again as indented JSON. codex and
  antigravity read the same skill file, so `--remove` of one leaves it
  while the other is still connected. `connect --remove` takes out the entry
  and the skill, then
  removes a config that holds nothing else and the directories above the two
  that are left empty. It keeps no record of which directories it made, so
  an empty directory that was there before connect goes too. The same skill
  and MCP entry are packaged for Claude Code in `plugin/`.
- **The owner's own session** is an orchestrator that names no task
  (`SADDLE_TASK` unset). Every tool it calls sets `settings.connected` to
  five minutes ahead, and a `wait` to the length of the wait more. `Plan`
  starts no orchestrator turn before that time, so the session takes the
  messages with `wait`; when it has been quiet for five minutes, or has
  gone, the engine's own orchestrator has them.

### Choosing a provider

One function, `core.Route(task, providers, routes, now)`, used by every path
that starts a turn. It takes the ticket's difficulty (hard, standard,
mechanical) and `Needs`, a table in config mapping each difficulty to an
ordered list of `provider:model`, and which providers are available. In
order:

1. A provider named on the spawn wins, verified or not. While it is out the
   task waits (`ready: no_provider`); it is never moved to another.
2. A task that was routed before stays on that provider, where its session
   is, while the provider has quota.
3. Otherwise the first entry of the difficulty's list whose provider is
   verified (`[providers.<name>] verified`), is not out, and has every
   capability in `Needs`. The list's order decides, not how busy a provider
   is. A difficulty with no list uses the standard list. With no list at
   all, every provider is equal and the one with the fewest running turns
   is taken.

The provider, the model and a phrase saying why ("codex: first in the
standard list with quota, 1 turn running") are stored on the task
(`tasks.why`) when its turn starts.

A provider is marked out when a turn's outcome is `quota`, until the reset
the CLI reported, or for one hour when it reported none. A reset time that
has passed makes it available again with no write. A row that is out with no
reset time stays out until something marks it available: that is for an
`auth` outcome and `doctor`, which v2 does not have yet, so nothing writes
such a row today. A task whose provider goes out mid-work is routed again on
its next turn: it keeps its worktree, starts a new session with its brief,
and gets a message saying it is taking over a branch and to read `git log`.
When every verified provider is out and a task waits for one, the engine
records the first reset time once in `settings.providers_out`.

## From ticket to main

```
ticket (approved) ─▶ ready ─▶ working ─▶ finish(done)
                                           │ check, rebase, validate
                                           ▼
            merged ◀── forge merges ◀── pr_open
                                           │ red CI or conflict
                                           └────▶ working (same task,
                                                  same branch, same PR)
```

### Intake: approved tickets only

A ticket enters when an open issue carries the approval label
(`saddle:ready`) **and** the label was applied by someone with write access
to the repo, read from the issue's timeline (#462). An issue an outsider
opens, or labels, is never read into a prompt. The orchestrator's `spawn`
with a prompt the owner typed in chat is approved by that. Tickets carry
`Difficulty`, `Touches` (path globs; `Claims` is read as an alias), `After`
and `Needs`.

`tickets.Sync` applies the rule on every pass, to every open issue that
carries the label, and writes the `tickets` table:

- The label's **last adder** must have write access. If not, or if the
  lookup fails, the ticket is `unapproved` and its row holds no title and no
  body. Removing the label and adding it again is a new approval, by whoever
  added it.
- The stored text is the text someone with write access left. The forge says
  who edited a body last, not when, so a body last edited by someone without
  write access is not approved the first time saddle sees it; after
  approval, such an edit is ignored and the approved text stays. In both
  cases someone with write access approves the new text by editing it.
- Only an `open` ticket's title and body go into a prompt. Comments are
  never read.
- A ticket whose task merged is `done` and its issue is closed. One whose
  task ended closed is offered again after a backoff, twice, then labelled
  `needs-human` with one comment; removing that label starts the count
  again. `After` an issue with no task waits for that issue to close.

### Scheduling

A `ready` task starts when a slot is free, a provider is available, every
`after` task is **merged**, and no `working` or `pr_open` task has
overlapping `Touches`. Overlap is advisory and checked only here: no hook
enforces it. A task with no `Touches` is assumed to overlap nothing.

`core.Schedule` decides it, oldest task first, and `core.Plan` applies it.
The first thing that stops a task is its reason, in this order: `held`,
`after:<task>`, `overlap:<task>`, `no_provider`, `slot`. The reason is
stored only when it changes. A task that waits holds nothing: a younger task
that can run starts, and the older one starts on the first tick after what
it waited for is gone, ahead of every younger task. Of two ready tasks that
overlap, the older starts and the younger waits for it.

Every turn the scheduler starts takes a slot, a PR's fix too (#1055). A
red or conflicting PR's task waits in `pr_open: ci` or `pr_open: conflict`,
and fixes go ahead of `ready` tasks, oldest PR first: the PR nearest the
front is rebased first, and the ones behind it rebase onto it once it
merges, instead of every PR rebasing onto the same base at once and all but
one conflicting again. A waiting fix that the next forge read finds no
longer needed (someone else rebased it, or the PR went green) is dropped.
Two turns take no slot: the orchestrator's, and one that a message or an
answer starts, so the owner and the orchestrator are not kept waiting
behind fixes. The digest's "Slots: N of M working" says so when those turns
put N over M. `StartTurn` counts the working tasks again in the transaction
that grants the slot, so a start planned before another took the last slot
waits.

An `after` task that ended `closed` no longer blocks, and the task that
came after it is told, in a message with its first turn, that the other did
not merge. The slot count is `[limits] workers`, or `settings.workers` when
that is set to a number above zero, which takes effect on the next tick.

When a worker finishes, saddle records the files its branch changed. If
they overlap another open PR's files, the two are ordered oldest first and
the newer waits (`pr_open: queue`).

### Publishing

On `finish(done)` the engine, in the task's worktree:

1. Runs the repo's check command (`[repo] check`), at most `[limits] checks`
   at once across the machine. Red goes back to the worker as a message.
2. Fetches and rebases the branch onto `origin/main`. A conflict is aborted
   and goes back to the worker, who rebases in its own worktree.
3. Validates the PR title and body the worker wrote against the repo's
   rules (below). A failure goes back to the worker with the rule named.
4. Pushes with `--force-with-lease` and opens the PR, or updates it.
5. If auto-merge is on and the task isn't held, asks the forge to merge when
   ready (`gh pr merge --auto`, which joins the merge queue where the repo
   has one). Where base requires no checks, see "Asking for the merge".

Steps 1 to 4 are the `Publish` action (`engine/publish.go`):

- **Before step 1** it refuses a worktree with uncommitted or untracked
  work (`working: check`, with `git status`'s lines as the message): the
  check and the push are of commits. The `finish` tool does not do this
  itself, because it runs in a database transaction and calls no git. A
  branch that changed no file is `closed: no_change`, here and again after
  the rebase.
- **A step that fails because of the branch** moves the task to `working`
  with the reason (`check`, `conflict`, `rules`) and puts the message in
  its inbox, in one transaction; nothing is pushed. Any other failure (git,
  the forge, a check the machine killed or that ran out of disk) is the
  action's error: it is retried with backoff and the worker hears nothing.
- **The check** holds one of `[limits] checks` slots, each a flock on a
  numbered file under the user's state directory
  (`$XDG_STATE_HOME/saddle/checks`, else `~/.local/state/saddle/checks`),
  shared by every repo's engine on the machine. A tree that passed is not
  checked again: `settings` keeps a hash of the command and the tree for
  the last 50 that passed.
- **It can be cut short anywhere and run again.** A rebased branch rebases
  to itself, pushing a pushed branch does nothing, and the PR is looked for
  by its branch among the open PRs before one is opened, so a crash after
  the PR was opened and before its number was stored opens no second one.
  A task whose stored PR is no longer open gets no new PR: one saddle
  knows is closed, because the task was closed and then retried, is opened
  again (`Forge.ReopenPR`).
- **The rules reach the worker** as a message from saddle in its first
  turn: `rules.Brief` and the number of the ticket its PR must close.

### Repo rules

While the forge does not answer, the rules cached in settings serve, so an
engine restarted during an outage still starts turns: the `rules_cached`
setting holds the forge's error, `status` shows it, and each call asks the
forge again until it has answered.

`rules.Load` reads, once per engine start and when the files change: the PR
template, the merge methods the repo allows and its squash title and message
settings, required checks and reviews from branch protection and rulesets, and the commit
convention if the repo declares one. The attribution rule is `[repo]
attribution`: unset means `none`, so no AI footer or trailer, and saddle does
not read the repo's prose to decide otherwise. A repo that wants the credit
sets `allowed`. The rules reach the worker in its brief, and
`rules.Validate` checks the result deterministically: every template heading
present and in order, no template comment left in, the title matches the
convention, no forbidden trailer or footer. A `none` turn also tells the CLI
to drop its own attribution (claude: `--settings`), so the model does not
add the footer itself.

Because the forge performs the merge, the repo's merge method, its
squash-commit template, required checks, required reviews and CODEOWNERS
apply without saddle modelling them. A PR that waits on a human review sits
in `pr_open: review` and the TUI lists it under "needs you".

### Keeping PRs moving

Each forge interval the engine reads every open saddle PR in one forge
query, with base's own checks and, from git, the files each branch changed
(`engine/merge.go`). `core.Plan` decides from that read alone
(`core/merge.go`), for each task with a PR:

- **No longer open**: the PR is read by itself. **Merged**: the task's
  worktree and local branch are removed, then the task is `merged`
  (`tickets.Sync` closes the ticket's issue if the forge did not). **Closed
  unmerged**: `closed: pr_closed`, and what "A closed task" below says.
- **Conflicting**: `working: conflict`, with the files that conflict (from
  an in-memory merge: no branch is touched) and how to rebase.
- **A red check that counts**: `working: ci`, with each failed check, its
  link and the end of its log as the message. When every failed check is
  named in `[ci] flaky` they are rerun first, once per head.
- **Checks running**: `pr_open: checks`. **Green**: `pr_open: review` while
  a person must act (a required review, a draft, or automerge is off and
  the merge is the owner's), else `pr_open: queue`: it waits for the forge,
  for its turn, or for an older PR.
- **Behind main and the repo requires up to date**: the oldest green PR only
  is updated (`gh pr update-branch --rebase`), and no other until that one
  merges or goes red. Updating one at a time avoids re-running CI on every
  PR each time main moves. With a merge queue the forge does this and
  saddle does nothing.
- **The merge queue removed it for failed checks**: `working: ci`, as for
  a red check, with the checks that failed on base with the PR merged in and
  the end of their logs. They may be green on the PR's own head, which was
  tested against an older base. The rejection stands until something is
  pushed to the PR or someone queues it again, and saddle asks for no merge
  while it does. GitHub only: a GitLab merge train's removal is not read.
- **Its files overlap an older open saddle PR**: no merge is asked for
  until the older one has merged or closed, or its task gave up.

Which checks count is `[ci] required`: the names it lists (one that has
not reported yet is pending), else the checks the forge requires, from
classic branch protection and from rulesets, else, where the forge requires
none, every check on the PR. `[ci] required = "forge"` means only what the
forge requires, even when that is nothing.

#### Asking for the merge

Saddle never merges by itself, never uses `--admin` and never posts a
status. With automerge on and the task not held it asks the forge, in one
of three ways:

- **The forge requires checks**: auto-merge is asked for as soon as the PR
  is open, with the PR's head and `rules.MergeMethod`. The forge holds the
  PR until its rules are met.
- **A merge queue**: the same request queues the PR. Saddle updates nothing.
  A PR the queue removed for failed checks is not queued again until it
  changes, except once per head when `[ci] flaky` names every failed check.
- **Base requires no checks** (and `[ci] required` is not `"forge"`):
  auto-merge would merge at once, before CI ran. Saddle waits until every
  check that counts has passed on two reads in a row (one read can fall
  between two jobs of one CI run), then asks for a plain merge of that
  head. A PR on which no check ever reports waits: a repo with no CI at all
  sets `[ci] required = "forge"`.

Turning automerge off, or `hold`, takes an auto-merge request back.

Nothing is remembered about what saddle asked or expected. Each action that
changes the forge, publishing included, forgets the last read; the forge is
read again at once and nothing is decided about any PR until it has been.
A PR someone merges, closes, retargets or pushes to by hand is what the
next read sees. A task with a PR starts each turn by taking its branch from
origin (`git.Repo.Adopt`), before its attempt is recorded. Adopt never
rebases: a clean worktree on a commit saddle pushed, or saw on origin, moves
to origin's head, so a branch the forge rebased, or someone pushed to or
rewrote, is what the worker fixes and what the next push replaces. A
worktree with commits origin never had, or uncommitted work, is left as it
is and the worker is sent a message with both heads (#1051).

An action for a task that fails `[limits] action_failures` times in a row
(5; 0 = never) with the same inputs, and is one of `start_turn`,
`create_worktree` or `publish`, gives the task's slot back: the task is
`blocked: action_failed`, an event names the action and its last error, the
owner is told, and `retry` sends it back to work.

#### A closed task

A task that ends `closed` (`killed`, `no_change`, `pr_closed`) leaves
nothing behind on the machine (`engine/cleanup.go`, #1029). `CleanUp` is
planned from stored state, a closed task whose row still names a worktree
or any ended task whose turn still runs, so a new engine finishes what the
last one began:

- The running turn is stopped (SIGTERM to its wrapper), and the rest waits
  until it has: the action fails and is due again.
- A killed task's PR gets one comment, saying `saddle retry` reopens it,
  and is closed (`Forge.ClosePR`). A PR someone else closed is left as it
  is, and the PR of a task that finished `no_change` is left open.
- The worktree and the local branch are removed, and the row's worktree is
  cleared. The branch on origin stays. So `kill` takes no `--clean`: there
  is nothing left to clean.

`retry` of a closed task picks up where it stopped. Its worktree is made
again from its branch on origin, with its commits, or from fresh base when
the branch never got there. That its PR is closed is recorded in the `prs`
row when the task closes; while the task is not published that row keeps
the forge's "closed" from closing it again, and publishing reopens the PR.
A task never has two PRs.

#### Fix in place

A red or conflicting PR goes back to the task that owns it, on the same
branch and the same PR (`engine/fix.go`, `core/fix.go`), when a slot is
free (see Scheduling). Nothing else is held, frozen or respawned for it. A
held task's PR gets no fix until it is released.

- The message is written in the transaction that moves the task, with a
  key for its cause (`ci:<head>`, `conflict:<base's head>`): one cause is
  said once. It waits, undelivered, with the fix for its slot.
- The task resumes its own session. If the turn that resumed it crashed,
  the provider may no longer have it: the next turn is a new session in the
  same worktree, given the brief, the messages of the crashed turn and a
  pointer to `git log`.
- `fix_attempts` counts fixes per PR; a green PR or `retry` resets it. Past
  `[merge] fix_attempts` (default 2) the task is `blocked: gave_up`: the PR
  gets one comment naming what failed and the `needs-human` label, and the
  owner is told once. `saddle retry <task>` sends it back to work and
  saddle takes the label off; taking the label off does the same.
- While the checks that count are red on main itself, no fix starts and
  saddle asks for no merge and no update. It says so once and resumes by
  itself when main is green.

### Locks a dead git left

An engine that stops sends its git commands SIGTERM, and git takes its
locks with it. One killed outright leaves `index.lock` in a task's
worktree, and every later command there would fail with "File exists".
When a command fails on such a lock, the lock is older than a minute and
no git of this engine is running in that worktree, the lock is removed and
the command run once more (`git.staleLock`). A lock in the main checkout
is the owner's and is never touched.

### What this does about merge conflicts

Parallel work on one codebase cannot be made conflict-free. v2 makes
conflicts rare and never yours:

- Tasks whose declared paths overlap don't run at the same time; the second
  is cut from a main that already has the first.
- Every branch is cut from fresh `origin/main` and every PR targets main, so
  no PR can carry another task's commits and none needs retargeting.
- An undeclared overlap conflicts once, on the newer PR, and that task's own
  agent, which knows the code, fixes it on the same branch.
- Files that are generated (`[merge] regenerate`, for example
  `go.sum = "go mod tidy"`) are regenerated, never merged.

The cost against v1: a task that depends on another waits for it to merge
instead of stacking on it. With auto-merge on, that wait is one CI run.

## Modes

All are rows in `settings`, changed from the TUI, the CLI or the `mode` tool.

`saddle mode <name> on|off|<value>` writes the row and an event that says
who changed it. `status` prints each mode's value, who set it and when, and
what it is waiting for.

- **automerge** (on by default): step 5 of publishing. Off, PRs wait for you.
- **autopilot**: the engine turns approved tickets into tasks while slots
  are free. No model is involved. The engine syncs the tickets every fourth
  forge interval. Each tick, `core.Autopilot` takes the ready tickets, bugs
  (the label `bug`) first and then the oldest, and makes a task with the
  `spawn` tool for each while a slot is free: a ready or working worker has
  a slot, and a ticket whose Touches overlap a live task's waits. Its last
  decision ("3 ready, 2 waiting on overlap, 4 waiting for a slot") is stored
  in `settings` for status.
- **infinite**: when autopilot has nothing ready and no worker is ready or
  working, the orchestrator is woken to find the next work in the tracker
  and file tickets: a standing prompt is put in its inbox, at most once per
  `[infinite] every`, and half as often after each wake since which no task
  was made, down to once in sixteen `every`. Turning infinite mode on is the
  approval for tickets it files, unless `[infinite] approve = "owner"`: then
  the prompt has it label them `saddle:proposed`, and they wait for the
  owner to add the approval label. It stops at the budget and while paused.
  With no orchestrator task it does nothing, and status says so.
- **pause**: no turn starts; running turns finish.
- **loops**: `loop add "<prompt>" --every 30m [--to t14] [--until merged:#12]
  [--max 20]` queues that prompt to the orchestrator (or a task) on a
  schedule: at once, then every interval. `FireLoop` is one action for all
  loops. A loop whose last message its target has not been given yet does
  not run, so messages never stack up behind a busy agent, and no loop runs
  while pause or the budget has stopped turns. `--until` is read from the observation in
  `Plan`: `merged:<task|#issue>` and `closed:#issue` (an issue is known by
  its row in `tickets`, where done means its task merged or it was closed),
  `main-green` (the `base.checks` setting is `green`; unset is not green),
  `idle` (no open ticket without a task, and no worker ready or working) or
  `time:<RFC 3339>`. A loop that ends says why in a `loop_ended` event and
  to the owner, the way `[notify]` names.
- **budget**: `[budget]` stops starting turns past a share of a provider's
  window, a wall-clock time or a task count. Stopped is a setting, not a
  latch: raise the budget and work resumes. Each of the three is also a
  setting (`budget.share`, `budget.until`, `budget.tasks`) that wins over
  the config; `off` is no budget. Past `until` no turn starts. A provider
  past `share` is routed around as if it were out, until its window moves
  on. At `tasks` autopilot makes no more tasks: the count is of the tasks
  made from tickets since the setting was written, or, when the number
  comes from the config, since autopilot was last turned on: this autopilot
  run may make that many. The owner is told once per budget reached, by
  `notify_owner`,
  with the command that raises it.

## TUI

The TUI is a client of the database and the attempt logs.

- One reader goroutine checks `PRAGMA data_version` every 50 ms and, when it
  moved, runs a few indexed, bounded queries and sends the update loop one
  immutable snapshot. It follows the selected attempt's log by size. It
  keeps an event cursor; a gap means re-read everything.
- The update loop handles keys and swaps snapshots. It does no I/O. A user
  action is a row write on a second goroutine.
- Rendering is from the snapshot. Lists render visible rows only. Each row
  and each chat or log line is rendered once and cached by its version and
  the width. Bubble Tea v2 and Lip Gloss v2.
- Budgets, checked in CI by counting operations rather than timing: a
  keypress renders one frame and no query; a frame with 50 tasks and a
  10,000-line log renders only visible rows; first frame needs no network.
- The native CLI is one key away (`attach`) instead of an embedded terminal
  emulator.

In `internal/tui` (#983):

- `Reader` is the reader goroutine. It sends a `SnapshotMsg` at once and
  after each change, and a `LogMsg` with the lines appended to the selected
  task's newest attempt log. A snapshot always holds the whole current
  state, so after a gap the reader only restarts its cursor and re-reads
  the log; `State.Gaps` tells anything built up from events to start again.
- `Model` is the update loop. It owns `State`, which is all a frame is
  drawn from. A screen is a list of `Pane`s: each draws from `State` and
  returns `Action`s (message, answer, command, mode) as data. The writer
  goroutine does each action in one transaction and sends back a
  `ResultMsg`.
- `internal/tui/render` has the three caches: `List` (rows on screen, by
  version, width and selected), `Log` (a ring of lines, each drawn when
  first on screen) and `Memo` (once per id per width, for Markdown). Each
  counts what it draws, which is how the render budgets are tested.
- A test type-checks the package and walks every function reachable from
  `Model`'s `Update`, `View` and `Init`, through every pane: none may call
  the store or use `os`, `net` or `database/sql`. Nothing under
  `internal/tui` may import `os/exec`, `forge`, `git` or `driver`.
- `saddle up --trace <file>` writes one line per frame: the messages it
  took in and the microseconds spent handling them and drawing.

In `internal/tui/views` (#984), built from the TUI design canvas:

- `Screen` is the one pane. It draws the whole terminal: a header (the
  repo, base's CI, the numbered views, the needs-you count, the engine's
  heartbeat), the view, the modes strip and one line of keys. From 100
  columns two panes show side by side (the board and the chat, or a compact
  board and the detail); under that one shows at a time and the chat is
  view 4.
- The views are the board (live tasks grouped by state, then today's merged
  and closed ones, collapsed), the detail (a task's facts and its log by
  turn), needs you (a card per open question, per PR that waits for a
  review and per task that gave up or failed) and the chat (the
  orchestrator's inbox and its log, merged by time).
- `Phrase` turns a state, a reason and the PR's cached checks into the
  words a row shows ("after t13 merges", "fixing red CI on #1002"). No view
  prints a raw reason.
- The key map (`tui.Keys`) is one table: the views look keys up in it and
  the help overlay is drawn from it. Every colour comes from one
  `tui.Theme`; `NO_COLOR` draws with none, and each state has a glyph and a
  word besides its colour.
- The reader makes log lines readable before it sends them
  (`views.Readable`), follows the orchestrator's log besides the selected
  task's, and sends the time once a second so that ages grow. For display
  only, a snapshot also carries the live tasks' PRs (`prs`), their turns
  counted, the orchestrator's last 100 inbox rows and each provider's
  usage per minute for the last 24 hours.
- A write the owner asks for runs the same tool the command line runs
  (`mcp.Do` as the owner). `enter` (attach) and `o` (open the PR) call
  functions the TUI is given; until `saddle attach` exists (#981) they say
  they are not available.
- `-` and `+` write the `workers` setting the scheduler reads; unset or
  zero, the strip shows `[limits] workers`.
- Shown but not yet written by anything: base's CI (the setting
  `base.checks`) and the `prs` cache.

## The soak

`internal/soak` (#985) is tests only. One harness runs the real engine,
store, state machine, turn wrapper and MCP server against the fake driver,
the fake forge, real git in a temp directory and a clock that only the
harness moves, and takes a seeded set of approved tickets to their end with
autopilot on.

- **A scenario** is generated from a seed: the repo's merge rules (required
  checks, required up to date, a merge queue, or no required checks), whether
  a review is required, the slots, how often the owner retries a blocked
  task, and one fault per ticket dealt from a fixed deck, so three seeds of
  ten tickets deal every fault. The faults: a turn that crashes, hangs, hits
  quota, loses auth, ends without `finish`, has its wrapper killed, asks a
  question, finishes with uncommitted work, breaks the repo's rules or its
  check, or leaves a process behind; CI that is red once, flaky, or red past
  the fix cap; a PR merged or pushed to by hand; two tickets that write one
  file neither declares; overlapping `Touches`; `After`. Beside them the
  engine is killed at seeded steps, the forge times out, its rate limit runs
  low, main goes red and the database is held by another writer. The owner
  kills a task mid-turn, or once its PR is open and then retries it; a PR
  is closed by hand; a worker finishes `no_change`. The engine is restarted
  each time the forge goes down, and dies mid-publish leaving `index.lock`
  in the worktree, as a git killed outright does.
- **A round**: the harness waits until no turn will end by itself and the
  engine has made a tick, from a read later than the harness's last write,
  with nothing in flight and nothing to launch (`Options.Tick`). It checks
  the invariants, lets the owner and the world act (answers, retries, CI
  verdicts, reviews, pushes by hand), and moves the clock one forge
  interval on. No sleep stands in for an event.
- **The fake forge merges for real**: a merge is a squash onto main in the
  bare origin (`fake.Forge.Lands`), an update is a rebase there, and whether
  a PR conflicts is a merge in memory, so the conflicts are git's.
- **Invariants, each round**: the audit log replayed through
  `core.Transition` is legal at every step and ends at each task's stored
  state; a task has at most one running attempt and one PR, a ticket at
  most one live task; a PR targets main and carries only its own task's
  commits; no worktree belongs to a task that is merged or closed; no task
  sits longer than 20 minutes in a state that is not terminal without a
  retry, an open question or a reason that is still true; no action is
  applied over and over with the clock stopped.
- **The end**: every ticket is merged, or blocked because its faults
  outlast the owner's patience, with the reason those faults give, or waits
  behind such a one.
- A failure prints its seed and the command that replays it.
  `make check` runs three seeds of ten tickets. The nightly run is
  `make soak`, which is
  `SOAK_LONG=1 go test -race -timeout 60m -run TestSoak ./internal/soak`:
  five seeds of a hundred tickets (`SOAK_SEEDS`, `SOAK_FROM`,
  `SOAK_TICKETS` change that; `SOAK_SEED=n` runs one seed).
- A fault left out, with the bug that keeps it out, goes in the `skipped`
  table in `scenario_test.go`. It is empty.

## Code layout

```
                         module github.com/brandonapol/saddle
  cmd/saddle/            main: the build id, and the files the owner names
  internal/store/        schema, migrations, every SQL statement
  internal/core/         Transition, Plan, Route: pure, no I/O
  internal/config/       one typed read of config.toml, and the line edits `saddle config` makes; no I/O but the read
  internal/engine/       observe, apply, timers, the lock
  internal/driver/       claude, codex, grok, antigravity, fake; stream normaliser
  internal/acp/          `saddle acp`: one turn's dialogue with an ACP agent
  internal/turn/         the turn wrapper
  internal/git/          worktrees, fetch, rebase, push
  internal/forge/        GitHub over gh, fake forge
  internal/rules/        repo rules and PR validation
  internal/tickets/      intake and parsing
  internal/mcp/          the MCP server, both toolsets
  internal/triage/       Jev: its key, one HTTP call, who answers a question
  internal/connect/      `saddle connect`: an agent CLI's MCP entry and skill
  internal/tui/          the reader, the update loop, views and render caches; configedit is `saddle config`
  internal/cli/          the commands
  internal/guard/        tests only: the size budget and who may write files
  internal/soak/         tests only: the whole of v2 against the fakes
  plugin/                the Claude Code plugin: the skill and the MCP entry
```

Until the cutover (#986) v2 lived beside v1 in `v2/`, as its own module,
with its own binary and state directory, so v1 could build it. At the
cutover it took v1's names, `saddle` and `.saddle/`, and v1's tree was
deleted from `main`; it is at the tag `v0.1.0`. A checkout v1 set up is handled by `init` and
`doctor`, not by an import: `init` moves v1's state directory aside and
removes its git hooks, `doctor` reports what is left (the hooks, the
directory, the branch `saddle/integration`), and v2 never opens v1's
database. Its branches and worktrees are reported and left alone.

## Ideas taken from elsewhere

- **herdr**: the UI is a client of state another process owns; render is
  pure and hidden things cost nothing; a benchmark at 1 and many panes; a
  lost event means re-snapshot; store the resume command per worker.
- **sandcastle, Copilot coding agent**: one invocation per attempt, and
  watch-and-fix on the same PR.
- **Gas Town, workmux, ccmanager**: a provider is a small table of command,
  flags and capabilities; a setup step for fresh worktrees.
- **Merge-queue practice**: the queue owns the rebase; serialise only on
  overlapping paths; identity belongs to the task, not the commit.

## Open questions for the owner

1. No stacked PRs in v0.2.0: `after` waits for the merge. Acceptable?
2. Infinite mode files and approves its own tickets by default. Or `owner`?
3. GitHub only at v0.2.0 (the forge interface stays). GitLab later?
   Answered in #1040: GitLab is in, over `glab` (ADR 0001, docs/gitlab.md).
4. Gemini and opencode drivers are out of v0.2.0. Wanted sooner?
