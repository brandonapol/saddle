# Saddle glossary

One meaning per word. This is the vocabulary of the design
([ARCHITECTURE.md](ARCHITECTURE.md), [ADR 0013](adr/0013-saddle-v2.md)),
which calls itself v2. v1's glossary is at the tag `v0.1.0`; the words of
its that are gone are listed at the end.

## Things

- **ticket**: a unit of approved work, usually a GitHub issue carrying the
  approval label, applied by someone with write access. Not "issue" (any
  issue) and not "task". A ticket is `open` (approved), `unapproved` (it
  carries the label, but not from someone with write access; none of its
  text is stored), `needs-human` (its tasks ended closed three times) or
  `done` (its task merged or its issue closed).
- **offer**: list a ticket as ready to be made a task.
- **task**: saddle's record of doing one ticket, or one prompt the owner
  typed. It has one worktree, one branch and at most one PR for life, and
  one stored state. Identified by its id (`t14`), never by a commit.
- **turn**: one non-interactive run of an agent CLI with one prompt. It
  ends when the process exits.
- **attempt**: saddle's record of one turn: the command, the process, the
  log file, the outcome and the tokens used.
- **agent**: a model session doing a task, on one provider. Either a worker
  or the orchestrator.
- **worker**: an agent that changes code in a task's worktree. It ends its
  work by calling `finish` or `ask`.
- **orchestrator**: the one agent the owner talks to. It plans, spawns
  tasks and answers workers. It edits no files and is disposable: any
  session can take over from the digest.
- **digest**: the short summary of current state that starts every
  orchestrator turn.
- **brief**: what an agent's session is told first. A worker's is its
  task's prompt; the orchestrator's is one text, the same on every CLI.
- **own session**: the owner's interactive agent CLI, connected with
  `saddle connect` and acting as the orchestrator. While it is **active**
  (it called a tool in the last five minutes) saddle starts no orchestrator
  turn of its own.
- **driver**: the code that knows how to start, resume and read one agent
  CLI. Not "adapter" or "harness".
- **stream event**: one thing a driver read from a turn's output:
  `session`, `text`, `tool`, `usage`, `error` or `end`. A line the driver
  does not know is kept raw in the attempt's log and is no stream event.
  Not a row of the `events` audit log.
- **outcome**: how a turn ended: `ok`, `quota` (with the reset time if the
  CLI gave one), `auth`, `crash`, `timeout` or `interrupted`. `ok` says the
  CLI ran and exited, not that the worker finished.
- **provider**: whose CLI and quota a turn runs on: `claude`, `codex`,
  `grok` or `antigravity` (Google's `agy`). A provider is *available* or *out* (until a reset time, which is
  an hour after a `quota` outcome that gave none).
- **usage**: the tokens and dollars a provider's CLI reported in its
  stream, kept per minute, task, provider and model. An **estimate** is a
  cost priced from config because the CLI reported none.
- **quota period**: the length of time a provider's quota is counted over
  (`[providers.<name>] window`, 5h unless set). Saddle counts the one that
  ends now. Not "window", except as that config key.
- **engine**: the one process per repo that observes, plans and applies.
  Nothing talks to it; it reads the database. Not a daemon in ADR 0005's
  sense: no command depends on reaching it.
- **owner**: the human running saddle.
- **forge**: the git host. GitHub at v0.2.0.
- **base**: the branch every task is cut from and every PR targets (main).

## The engine

- **tick**: one pass of the engine: observe, plan, apply.
- **observation**: what one tick read: the database, which turns are
  running, the forge's open PRs and the time. The plan is decided from it
  alone.
- **action**: one thing the plan says to do, such as start a turn or create
  a worktree. Applying one twice changes nothing more. Not an "effect",
  which is what a transition says must follow it.
- **preflight**: what `doctor` finds out about the machine, the repo and
  the forge: a list of **preflight checks**, each `ok`, `warn` or `fail`,
  with what was found and a one-line fix. The engine runs it once, in the
  background, when it starts; the last one is the settings row `doctor`,
  and status shows what is not ok. Its provider checks write each
  provider's row: a CLI that is not signed in is out. Not the repo's
  check, and not a check on a PR.
- **heartbeat**: the engine's record of its last tick (when, how long, its
  build and pid), for status and the TUI.

## Talking to agents

- **inbox**: the queue of messages for an agent. The only way anything
  reaches one. Delivered at the start of its next turn.
- **message**: one inbox row, from the owner, the orchestrator or the
  engine.
- **interrupt**: stop the running turn so a message is delivered now.
- **question**: something an agent asked with `ask` or `ask_owner`. It
  goes to the orchestrator first, then to the owner. It has an **answer**.
- **escalate**: a worker's question becomes the owner's because the
  orchestrator left it unanswered for `[questions] escalate_after`. It is a
  time on the question's row; nothing is set when it passes.
- **triage**: asking Jev, a cheap decision model, who has to answer a
  worker's question. A sure "owner" makes the question the owner's at
  once instead of after `escalate_after`. It is advice: without a key, or
  when the call fails, nothing changes. Not a state, and not a judgment
  of a task's work. What it advised, `owner` or `orchestrator`, is on
  the question's row; `triage_calls` logs every call.
- **notification**: what tells the owner, outside saddle, of a question
  that is theirs or a task that is blocked: `[notify] desktop` and
  `webhook`. Sent once for each.
- **attach**: open the real CLI on a task's session, for a human. No turn
  starts for that task meanwhile.
- **wake**: start an orchestrator turn because something needs it: there
  is a message in its inbox.

## Scheduling and landing

- **`Touches`**: the path globs a ticket says it will change. Used only by
  the scheduler. Nothing enforces it. (`Claims` is read as an alias.)
- **overlap**: two tasks' `Touches`, or two PRs' changed files, share a
  path. Overlapping tasks don't run together; overlapping PRs merge oldest
  first.
- **`after`**: a task that waits until another has *merged*. Never a
  stacked branch.
- **slot**: room for one running worker. Every turn the scheduler starts
  takes one, a PR's fix too; the orchestrator's turns and a turn a message
  or an answer starts do not.
- **route**: choose a provider and model for a task from its difficulty.
- **check**: the repo's own gate command (`make check`), run before a
  branch is pushed. CI's results are **checks** on the PR.
- **checks that count**: the checks on a PR, or on base's head, that saddle
  goes by: the names in `[ci] required`, else the ones the forge requires,
  else, where it requires none, all of them. A red one sends the PR back
  to its task.
- **check slot**: room for one running check on the machine, across every
  repo: `[limits] checks` of them. Not a **slot**, which is a worker's.
- **publish**: check, rebase onto base, validate against the repo's rules,
  push, open or update the PR.
- **repo rules**: what the repo wrote down about PRs, commits and merging:
  the PR template, conventions, attribution, merge method, required checks
  and reviews.
- **fix in place**: red CI or a conflict goes back to the same task, on the
  same branch and PR. The fix waits for a slot in `pr_open` with the reason
  `ci` or `conflict` (the same reasons the fix's turn then has in
  `working`), ahead of new work, oldest PR first.
- **merged**: the PR is in base. Only this counts as done. The forge does
  it; saddle asks: for auto-merge, or, where base requires no checks, for a
  plain merge once the checks that count have passed.
- **update**: have the forge bring a PR that is behind base up to date.
  Saddle asks for one PR at a time, and never rebases a branch itself to
  do it.
- **held**: the owner or orchestrator said not to start a task, or not to
  merge its PR, until **released**.
- **retry**: a failed action waiting to run again with backoff. Also the
  command that sends a blocked or closed task back to work: a closed task
  gets its worktree again from its branch on origin, and its PR is
  reopened when it publishes. A run of failures with the same inputs
  writes one `action_failed` event on its first failure (the key and the
  error), so the error outlives the retry row; and when it has lasted
  `[limits] action_alert_after` the owner is told once and the
  orchestrator is woken once. The digest and `status` list the failing
  actions, and a task that is working with no turn running says so
  (`no turn: start_turn failing 36 times`).
- **clean up**: what the engine does for a task that ended: stop its turn,
  and for a closed one remove the worktree and local branch and close a
  killed task's PR.

## Modes

- **automerge**: saddle asks the forge to merge each PR when its rules are
  met.
- **autopilot**: the engine turns approved tickets into tasks while slots
  are free.
- **infinite mode**: when autopilot runs dry, the orchestrator is woken to
  find and file more work.
- **loop**: a prompt put in an agent's inbox on a schedule, until a
  condition. A **run** is one time it does so. A loop is active until it
  ends: its condition is true, it has run its `--max` times, the task it is
  for ended, or it was stopped. `idle` is only the name of one condition
  (no ready tickets and nothing running), not a state.
- **budget**: a limit past which no new turn starts: a time
  (`budget.until`), a count of tasks autopilot makes (`budget.tasks`) or a
  share of a provider's window (`budget.share`). Each is a setting; with
  none, `[budget]` in the config. Raising one resumes work.
- **proposed**: a ticket infinite mode filed under
  `[infinite] approve = "owner"`. It carries `saddle:proposed` and is not
  approved until the owner adds the approval label.
- **pause**: start no turns; running ones finish.

## The TUI

- **snapshot**: everything the TUI and `status` show, read from the
  database in one transaction. It is a value: nothing in it changes after
  it is read. The TUI draws only from the latest one.
- **pane**: one region of the TUI's screen, such as the task list or a
  log. Under 80 columns one pane shows at a time.
- **view**: what the body of the screen shows, chosen by its number: the
  board, the detail, needs you, and, under 100 columns, the chat.
- **board**: the view that lists every live task grouped by state, with
  today's merged and closed tasks collapsed below.
- **detail**: the view of the selected task: its facts and its log by turn.
- **needs you**: the view of what waits on the owner, and the count of it
  in the header: open questions, PRs that wait for a review, and tasks
  `blocked: gave_up`, `blocked: turn_failed` or `blocked: action_failed`. It is a view, not a state.
- **card**: one thing in needs you, with the keys that settle it.
- **chat**: the orchestrator's conversation: what the owner sent it and
  what it said and did, with a box to type in. Sending is an inbox row.
- **modes strip**: the line that shows each mode with its key, the slots
  and each provider's usage of its quota period.
- **key map**: the one table of keys. The views look keys up in it and the
  help overlay is drawn from it.
- **theme**: the one value every colour comes from.
- **phrase**: a task's state and reason in plain words, as a row shows it
  ("after t13 merges"). The TUI never shows a raw reason.
- **frame**: one drawing of the whole screen.
- **render budget**: the most operations (frames, calls into the store,
  rows and log lines drawn) one event in the TUI may cost. Tests check it
  by counting, never by timing. Not "budget" alone, which is the limit on
  turns.
- **trace**: the per-frame timings `saddle up --trace <file>` writes, for
  measuring a real run.

## Testing

- **soak**: the test that runs the whole of v2 against the fake driver, the
  fake forge and a fake clock, and takes a seeded set of tickets to their
  end. Not "integration test", which is any test of two packages.
- **seed**: the number a soak's scenario is generated from. The same seed
  is the same tickets, faults and repo rules.
- **fault**: one thing the soak makes go wrong for a ticket or for the
  world: a turn that hangs, red CI, a PR merged by hand, the engine killed.
- **round**: one step of the soak: everything comes to rest, the invariants
  are checked, the world acts, and the fake clock moves on. Not a tick,
  which is the engine's.

## Commands

Every command writes rows and exits; none talks to the engine. One that
changes something calls the function its MCP tool calls, then makes sure an
engine is running. Each takes `--state <dir>`; without it the state
directory is `.saddle/` at the top of the repo, found from any directory
inside it.

- **`saddle init`**: create the state directory with a commented
  `config.toml`, and add it to `.git/info/exclude`. It installs no hooks.
  In a checkout v1 set up it first moves v1's state directory aside, whole,
  to `<name>.v1/` (it stops if that is taken), removes the git hooks v1
  wrote, and puts back each hook of the repo's that v1 kept at
  `<hook>.pre-saddle`, printing a line for each. A state directory is v1's
  when its `state.db` is not this version's: v2's carries
  `PRAGMA application_id` 0x53444C32. A hook is v1's when its second line
  starts `# saddle refguard:`. Every other command refuses on v1's state
  directory, in one line that names `init`.
- **`saddle up`**: show the TUI.
- **`saddle down`**: stop the engine, and with `--turns` the running turns.
  The next command that changes something starts the engine again.
- **`saddle status`**: print one snapshot: modes, the heartbeat, each live
  task with its state, reason and how long, open questions, and retries
  with their last error. `--json` gives the same.
- **`saddle spawn`**: create a task from an approved ticket or a prompt.
- **`saddle message`**: put a message in a task's inbox; `--interrupt`
  stops its running turn to deliver it.
- **`saddle answer`**: answer an open question by its id.
- **`saddle kill`**: stop a task for good: its turn is stopped, its
  worktree and local branch removed, its PR closed with a comment. There
  is no `--clean`: nothing is left to clean. `saddle retry` undoes it.
- **`saddle retry`**, **`saddle hold`**, **`saddle release`**: see retry
  and held, above.
- **`saddle mode`**: turn a mode on or off, or set a budget.
- **`saddle config`**: edit `config.toml` in a screen that lists every key
  with its value and help; `saddle config <key> [<value>]` prints or sets
  one, `--unset` turns it back to its default. An edit keeps the file's
  comments and is refused when the file would not load; the engine reads
  the saved file at its next tick.
- **`saddle loop`**: start (`add`), list or stop a loop.
- **`saddle logs`**: print the log of a task's newest attempt as text;
  `-f` follows it until the turn ends.
- **`saddle attach`**: attach to a task's session.
- **`saddle usage`**: print usage per task and provider, and Jev's calls.
- **`saddle auth`**: `saddle auth jev` stores the key for triage in the
  owner's config directory, outside the repo; `--status` says whether one
  is set, `--clear` removes it. It never prints the key.
- **`saddle doctor`**: print the preflight: what is not set up to work.
  It exits 1 when a preflight check fails. It changes neither the repo nor
  the forge.
- **`saddle connect`**: give the owner's own agent session the
  orchestrator's MCP tools and the brief, as files in the repo;
  `--remove` takes them out.
- **`saddle engine`**: make sure the engine is running; `--foreground` is
  the engine itself.
- **`saddle turn`**: run one attempt's turn. The engine starts it; nobody
  types it.
- **`saddle acp`**: hold one turn's dialogue with an agent CLI that speaks
  the Agent Client Protocol, which is how an antigravity turn runs. A
  driver's command starts it; nobody types it.
- **`saddle mcp`**: the MCP server an agent's CLI starts, for the role and
  task its environment names.
- **`saddle states`**: print the task states and the transition table.
- **`saddle version`**: print the binary's build id.

## Task states

A task is in exactly one state, with a reason.

| State | Meaning | Reasons |
|---|---|---|
| `ready` | waiting to start | `slot`, `after:<task>`, `overlap:<task>`, `no_provider`, `held`, `wake` (the orchestrator between turns) |
| `working` | a turn is running or about to, or saddle is publishing its result | `new`, `message`, `unfinished`, `publishing`, `conflict`, `ci`, `check`, `rules` |
| `blocked` | waiting on an answer | `question`, `gave_up`, `turn_failed`, `action_failed` |
| `pr_open` | published, not merged | `checks`, `review`, `queue`, `conflict`, `ci`, `held` |
| `merged` | on base; terminal | |
| `closed` | ended without merging; terminal | `killed`, `no_change`, `pr_closed` |

Once #959 lands, this table is generated from the transition table
(`saddle states`).

## Words v2 does not use

landed, layer, stack, restack, repair, train, integration branch, claim,
sentinel, parked, idle, needs_you, decision card, narrator, harness,
adapter, window. If you need one, the design has probably drifted: check
ADR 0013 first.
