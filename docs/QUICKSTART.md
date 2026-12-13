# Quickstart: point saddle at a repo

This takes a repo from nothing to a merged PR that an agent wrote. It
assumes GitHub and a repo you can push to. If you used saddle v1 in the
repo, step 2 also moves v1 out of the way; the README's
[Moving from v1](../README.md#moving-from-v1) says what that does.

## 1. Install

You need Go 1.27, git, `gh` (signed in: `gh auth status`) and at least one
signed-in agent CLI: `claude`, `codex`, `agy` (Antigravity) or `grok`.

```sh
git clone https://github.com/brandonapol/saddle && cd saddle
make install
saddle version
```

`make install` builds `$GOBIN/saddle` (usually `~/go/bin/saddle`) and, if
that directory is not on your `PATH`, adds one marked line to your shell's
config after backing it up. `make install NO_PATH=1` leaves the config alone
and prints the line instead.

To stay up to date: `make upgrade` in the saddle checkout. It fast-forwards
`main` from origin and reinstalls. A running engine hands over to the new
binary at the next saddle command; quit and restart `saddle up` yourself.

## 2. Initialize the repo

```sh
cd your-repo
saddle init
```

This creates `.saddle/` with a commented `config.toml` and adds `.saddle/`
to `.git/info/exclude`. It installs no hooks and changes no tracked file.

## 3. Set the config

Open `.saddle/config.toml`. Every key is there with its default. The ones
to set on day one:

```toml
[repo]
base = "main"
check = "make check"       # your repo's gate; run before each branch is pushed

[limits]
workers = 4                # tasks working at once

[route]                    # by the ticket's difficulty; first available wins
hard       = ["claude:opus", "codex:gpt-5.6-luna"]
standard   = ["claude:sonnet", "codex:gpt-5.6-luna"]
mechanical = ["codex:gpt-5.6-luna", "claude:haiku"]
```

- **`[repo] check`**: without it branches are pushed unchecked, and doctor
  warns.
- **`[route]`**: name a model for codex (`codex:<model>`). Codex's own
  default model is refused on some accounts, and a turn that names no model
  then fails every time. The model names above are examples: use ones your
  CLIs accept. With no `[route]` at all, any verified provider is used with
  its CLI's default model.
- **`[worktree] setup`**: a command run once in each fresh worktree, such as
  `npm ci`, if your check needs installed dependencies.
- **`[ci] required`**: set it to `"forge"` if the repo has no CI at all.
  Otherwise a PR on which no check ever reports waits forever.
- **`[notify]`**: `desktop = true` or a `webhook` URL, to be told when
  something needs you.

Saddle reads the file again whenever it changes. A file that does not parse
keeps the last good config, and `saddle status` shows the error.

## 4. Run the doctor

```sh
saddle doctor
```

It prints each preflight check as `ok`, `warn` or `fail`, with what it found
and a one-line fix: git, the checkout, `[repo] check`, disk, each agent CLI
(installed, signed in), `gh` and its scopes, that origin has the base branch
and accepts a push, and the repo's merge settings. It exits 1 when a check
fails. Fix what it names and run it again.

## 5. Your first task

Start the TUI in one terminal:

```sh
saddle up
```

Then give saddle work, any of these ways:

- **Type it.** In the chat (key `4`, or `tab`), tell the orchestrator what
  you want. It writes the task and spawns it. Or from a shell:

  ```sh
  saddle spawn --title "Fix the flaky test" --touches "internal/store/**" \
      fix TestSnapshot, which fails one run in ten
  ```

- **Approve a ticket.** Put the `saddle:ready` label on an open issue. The
  label must be applied by someone with write access. Then either
  `saddle spawn --ticket <number>`, or turn autopilot on and saddle takes
  approved tickets by itself while slots are free:

  ```sh
  saddle mode autopilot on
  ```

A ticket's body can carry these lines; all are optional:

```
Difficulty: standard (a well-scoped fix)
Touches: internal/store/**, docs/GLOSSARY.md
After: #12
Needs: images
```

`Difficulty` picks the route. Tasks whose `Touches` overlap do not run at
the same time. `After` waits until that issue's task has merged.

## 6. Watch it land

The board (key `1`) shows each task's state:

| State | Meaning |
|---|---|
| `ready` | waiting for a slot, a provider, a task it comes after, or a release |
| `working` | a turn is running, or saddle is checking and publishing the branch |
| `blocked` | waiting on an answer, or saddle stopped trying |
| `pr_open` | published; waiting on checks, a review, or its turn to merge |
| `merged` | on main. The only state that counts as done |
| `closed` | ended without merging |

When the worker finishes, saddle runs your check, rebases the branch onto
main, validates the PR against the repo's rules, pushes and opens the PR.
With automerge on (the default) it asks GitHub to merge when the repo's
rules are met. If CI goes red or the PR conflicts, the same task fixes it on
the same branch. You do not rebase, retarget or merge.

`saddle logs -f <task>` follows a task's turn. `saddle attach <task>` opens
the real agent CLI on its session if you want to look or type.

## 7. When it needs you

Key `3` in the TUI, or `saddle status`:

- a **question**: `saddle answer <id> <answer>`;
- a **PR that needs a review**: review it on GitHub;
- a task that is **`blocked: gave_up`** or **`blocked: turn_failed`**:
  `saddle logs <task>`, then `saddle retry <task>` or `saddle kill <task>`.

To have PRs wait for you instead of merging: `saddle mode automerge off`,
or `saddle hold <task>` for one task (`saddle release <task>` undoes it).

## 8. Stopping

- `saddle mode pause on`: no new turn starts; running ones finish.
- `saddle down`: stop the engine. Add `--turns` to stop running turns too.
- Quitting `saddle up` stops nothing: work continues.

State is `.saddle/state.db`. Any process can crash; the next command starts
the engine again and it carries on from the database.

## Optional

- **Your own session as the orchestrator**: `saddle connect claude` (or
  `codex`, `antigravity`, `grok`) writes an MCP entry and a skill into the repo;
  `saddle connect --remove claude` takes them out.
- **Loops**: `saddle loop add "look at the open PRs and fix what is red"
  --every 30m --until main-green` puts a prompt in the orchestrator's inbox
  on a schedule.
- **Infinite mode**: `saddle mode infinite on` wakes the orchestrator to
  find and file more work when autopilot runs dry. Set a budget first:
  `saddle mode budget.tasks 20`, or `[budget]` in the config.
- **Triage**: `saddle auth jev < key.txt` stores a key for Jev, a cheap
  model that decides whether a worker's question needs you at once.
- **Usage**: `saddle usage --since 5h` prints tokens and cost per task and
  provider.
