# saddle

Saddle runs several coding agents on one repo at once. Each piece of work is
a task: one agent (Claude Code, Codex, Antigravity or Grok) in its own git
worktree, on its own branch, with one PR. Saddle starts the agents, checks and publishes
their branches, sends red CI and conflicts back to the agent that wrote
them, and asks the forge to merge, so nobody rebases or merges by hand.

This is the rewrite, first tagged **v0.2.0**. The design calls it "v2"
([ADR 0013](docs/adr/0013-saddle-v2.md)); that is the design's name, not a
version number. The saddle before it (tmux workers, hooks, claims, the merge
train, stacked PRs) is at the tag `v0.1.0`. If you used that one, read
[Moving from v1](#moving-from-v1).

- Quickstart: [docs/QUICKSTART.md](docs/QUICKSTART.md)
- Architecture: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- Vocabulary: [docs/GLOSSARY.md](docs/GLOSSARY.md)
- Decisions: [docs/adr/](docs/adr/README.md), and what was rejected in
  [.out-of-scope/](.out-of-scope/README.md)
- Versions: [docs/VERSIONING.md](docs/VERSIONING.md)

## Install

You need Go 1.27, git, the CLI of your git host, signed in (`gh` for GitHub,
`glab` for GitLab: [docs/gitlab.md](docs/gitlab.md)), and at least one
agent CLI that is signed in: `claude`, `codex`, `agy` (Antigravity) or
`grok`.

```sh
git clone https://github.com/brandonapol/saddle && cd saddle
make install        # builds $GOBIN/saddle (usually ~/go/bin/saddle)
saddle version      # saddle v0.2.0, or v0.1.0-123-gabc1234 between tags
```

`make upgrade` fast-forwards `main` and reinstalls. `make` alone lists every
target.

## First run in a repo

```sh
cd your-repo
saddle init         # creates .saddle/ with a commented config.toml
$EDITOR .saddle/config.toml
saddle doctor       # what is not set up to work, each with its fix
saddle up           # the TUI
```

`init` writes nothing to the repo that git sees: `.saddle/` goes into
`.git/info/exclude`, and no hook is installed. In `.saddle/config.toml`, set
at least these two things:

```toml
[repo]
check = "make check"     # run before a task's branch is pushed; unset = pushed unchecked

[route]                  # difficulty = provider:model, tried in order
hard       = ["claude:opus", "codex:gpt-5.6-luna"]
standard   = ["claude:sonnet", "codex:gpt-5.6-luna"]
mechanical = ["codex:gpt-5.6-luna", "claude:haiku"]
```

Name a model for codex. With none, codex uses its own default, which some
accounts are refused, and every turn on it then fails. Use model names your
own CLIs accept. The file lists every other key with its default; saddle
reads it again whenever it changes.

## Commands

| Command | What it does |
|---|---|
| `saddle up` | The TUI: the board of tasks, a task's detail and log, what needs you, and the chat with the orchestrator. |
| `saddle status` | The same as text: modes, the engine's heartbeat, live tasks, open questions, failing actions. `--json` too. |
| `saddle spawn` | Create a task from an approved ticket (`--ticket 123`) or from a prompt you type. |
| `saddle message`, `saddle answer` | Send a task's agent a message; answer a question by its id. |
| `saddle retry`, `saddle hold`, `saddle release`, `saddle kill` | Send a blocked or closed task back to work; keep a task from starting or its PR from merging; undo that; stop a task for good. |
| `saddle mode` | Turn `automerge`, `autopilot`, `infinite` or `pause` on or off, or set a budget. |
| `saddle logs`, `saddle attach` | Read a task's newest turn; open the real CLI on its session. |
| `saddle connect` | Make your own claude, codex, antigravity or grok session this repo's orchestrator. |
| `saddle doctor` | The preflight. Exits 1 when a check fails. |
| `saddle down` | Stop the engine. The next command that changes something starts it again. |

`saddle help` lists the rest (`loop`, `usage`, `auth`, `states`, `version`),
and `saddle <command> --help` shows flags and an example. Every command
writes rows to `.saddle/state.db` and exits; one engine process per repo
reads them and does the work. Nothing breaks when the engine is down.

## How work flows

```
ticket (saddle:ready) ─▶ ready ─▶ working ─▶ finish
                                               │ check, rebase, validate, push
                                               ▼
                merged ◀── the forge merges ◀── pr_open
                                               │ red CI or a conflict
                                               └──▶ working (same task,
                                                    same branch, same PR)
```

1. **A ticket is approved.** An open GitHub issue gets the `saddle:ready`
   label from someone with write access. Its body may say `Difficulty:`
   (hard, standard or mechanical), `Touches:` (the path globs it will
   change), `After: #12` and `Needs:`. An issue labelled by anyone else is
   never read into a prompt.
2. **It becomes a task.** With `saddle mode autopilot on` the engine makes a
   task for each approved ticket while a slot is free. Or you ask for one:
   `saddle spawn --ticket 123`, or tell the orchestrator in the chat.
3. **A worker does it.** The task gets a worktree and a branch cut from
   fresh `origin/main`, and an agent picked by its difficulty from
   `[route]`. Two tasks whose `Touches` overlap do not run together, and a
   task that is `After` another waits until that one has merged.
4. **Saddle publishes it.** When the worker calls `finish`, saddle runs
   `[repo] check`, rebases onto main, checks the PR title and body against
   the repo's rules (the PR template, conventions, attribution), pushes, and
   opens the PR. Anything that fails goes back to the same worker.
5. **The forge merges it.** With automerge on (the default), saddle asks
   GitHub for auto-merge or the merge queue. Saddle never merges by itself.
   Red CI or a conflict sends the PR back to the task that owns it, on the
   same branch. Merged into main is the only state that counts as done.

## When something needs you

`saddle up` has a "needs you" view (key `3`) and a count in its header;
`saddle status` prints the same things. `[notify]` in the config sends a
desktop notification or a webhook, once for each.

- **A question.** A worker asked something and the orchestrator passed it
  to you, or left it for `[questions] escalate_after`. Answer with
  `saddle answer <id> <your answer>`.
- **A PR waits for a review**, because the repo requires one or automerge is
  off. Review and merge it on GitHub as you would any PR.
- **A task is `blocked: gave_up`** (its PR was still red after
  `[merge] fix_attempts` fixes) **or `blocked: turn_failed`**. Read
  `saddle logs <task>`, then `saddle retry <task>`, with a `saddle message`
  first if it needs telling something, or `saddle kill <task>`.
- **Something saddle itself cannot do** (a push refused, the forge down) is
  retried with backoff and listed under failing actions in status, with the
  last error. `saddle doctor` usually names the fix.

Every blocked state has an exit you can run yourself. To stop everything:
`saddle mode pause on` starts no new turn, and `saddle down --turns` stops
the engine and the running turns.

## The orchestrator

One agent is the orchestrator: it plans, spawns tasks, answers workers'
questions and tells you what you need to know. It edits no files. Talk to
it in the chat pane of `saddle up`, or make your own session the
orchestrator with `saddle connect claude` (or `codex`, `antigravity`,
`grok`), which
writes an MCP entry and a skill into the repo. For Claude Code there is
also a plugin with the same two things:

```
/plugin marketplace add brandonapol/saddle
/plugin install saddle@saddle
```

## Moving from v1

The rewrite shares no state with v1 and imports none. Finish or close v1's
tasks first if you can.

- `make upgrade` in your saddle checkout installs the rewrite as `saddle`.
- In each repo where you used v1, run `saddle init`. It moves v1's
  `.saddle/` aside, whole, to `.saddle.v1/`, removes the git hooks v1
  installed (`pre-commit`, `pre-push`, `reference-transaction`, found by
  their marker) and puts back the repo's own hooks that v1 had kept as
  `<hook>.pre-saddle`. It prints a line for each thing it moved, removed
  and restored. Then it creates a fresh `.saddle/`. A second `init` changes
  nothing.
- Do that straight after the upgrade. v1's hooks call `saddle refguard`,
  which the new binary does not have, so until `init` has removed them git
  refuses commits, pushes and anything else that moves a ref in that repo.
- Until you run `init` there, every other saddle command refuses in one
  line that says to run it. Nothing of v1's is migrated or deleted.
- `saddle doctor` then reports what is left: the branch `saddle/integration`
  (delete it with `git branch -D saddle/integration` when you no longer
  want it) and anything else it finds.
- v1's worktrees move with `.saddle.v1/`; `git worktree prune` forgets
  them. Delete `.saddle.v1/` when you are sure you want nothing from it.
- To go back to v1: `git checkout v0.1.0 && make install` in the saddle
  checkout. Then, in the repo, `saddle down --turns` first, move the new
  `.saddle/` out of the way, `mv .saddle.v1 .saddle`, and run v1's
  `saddle init`, which installs its hooks again.

Words that changed meaning or went away are listed at the end of
[the glossary](docs/GLOSSARY.md).

## What is not in this version

- **Stacked PRs.** Every PR targets main. A task that depends on another
  waits for it to merge.
- **Git hosts other than GitHub and GitLab.** Each is one more
  implementation of the forge interface (ADR 0001).
- **Grok, until verified.** The driver is in, but it has not been checked
  against a signed-in CLI (#1000), so saddle does not route to it unless a
  task names it.
- **v1's machinery**: tmux workers and screen reading, hooks and path or
  symbol claims, saddle's own merge train and rebases, the state files
  beside the database, the narrator, forecast, sentinel, planner, `saddle
  run` (runq), SRE mode, remote control, SSO and decision cards. The table
  "What v2 drops" in [the architecture](docs/ARCHITECTURE.md) says what
  covers each need now.

## Working on saddle

`make check` runs what CI runs: gofmt, `go mod tidy`, vet, the race tests
(with a short soak and the guards that hold the code to 20,000 lines
outside tests and its state to one database), the scripts' tests and
golangci-lint. `make soak` is the long soak the nightly runs. `make canary`
runs real turns on your signed-in CLIs and spends quota. See
[AGENTS.md](AGENTS.md).
