# Agent notes for saddle

## Commits and PRs
- Do not add Claude (or any AI) as a co-author. No `Co-Authored-By: Claude …`
  trailer, no `Claude-Session:` trailer. Commit messages are plain.
- No AI attribution in a PR either: no "Generated with Claude Code" line or
  the like in a PR's title or body. `.claude/settings.json` sets
  `attribution.commit` and `attribution.pr` to `""` to enforce both.
- Commit subjects and PR titles are
  [Conventional Commits](https://www.conventionalcommits.org):
  `type(scope)!: subject`, where the scope and the `!` (a breaking change) are
  optional and the type is one of `feat`, `fix`, `docs`, `style`, `refactor`,
  `perf`, `test`, `build`, `ci`, `chore`, `revert`. An issue or PR number goes
  at the end: `fix(store): close the rows (#12)`. The `conventional` check
  runs `scripts/conventional.sh` on every PR's title and commits, and
  `.commitlintrc.json` tells saddle's own tasks the same. Check a branch by
  hand with `scripts/conventional.sh origin/main..HEAD`.

## Workflow
- `make check` runs gofmt, `go mod tidy`, vet, the race tests (the short soak
  and the guards are tests among them), the scripts' tests and golangci-lint,
  the same checks CI runs. It must pass before you push.
- `make install` rebuilds `~/go/bin/saddle`, which the engine and its turns
  run. `make upgrade` fast-forwards `main` first. Run `make` alone to list
  every target.
- `make soak` is the long soak the nightly runs (ten minutes or more on a
  fast machine). `make canary` runs real turns on the signed-in agent CLIs and spends
  quota; it cannot run in CI, so run it when you change a driver or what a
  turn is permitted to do.
- Branch off `main`. Don't commit to it directly.

## Words and decisions
Read these before designing or filing a ticket, so you don't re-litigate what
is settled:
- `docs/GLOSSARY.md`: one meaning per word, with the synonyms to avoid and the
  state each maps to. It ends with the words saddle no longer uses ("landed",
  "stack", "layer", "parked", "repair", "claim", "train", ...): if you need
  one, the design has probably drifted. A new term, or an old word in a new
  sense, goes into the glossary in the same PR (a test checks that every
  command is in it).
- `docs/adr/`: accepted decisions. ADR 0013 (`docs/ARCHITECTURE.md`) is the
  design this code follows; only ADRs 0001, 0006 (read their "As it stands in
  v2" top sections only) and 0013 are active. Every other ADR describes v1
  (`v0.1.0`) and is marked superseded — skip them unless reversing a settled
  decision. A change that reverses an accepted ADR, or that `docs/adr/README.md`
  says needs one, gets an ADR first.
- `.out-of-scope/`: ideas already rejected, with the reason and the issue.
  Answer that reason in a new issue before proposing one again.

## Layout
See `docs/ARCHITECTURE.md`, "Code layout" and "Rules". `internal/core` is
pure: the task state machine (`Transition`), the plan (`Plan`) and routing,
with no I/O. `internal/store` owns `.saddle/state.db` and every SQL
statement. `internal/engine` observes, plans and applies. The CLI
(`internal/cli`), the MCP server (`internal/mcp`) and the TUI
(`internal/tui`) are thin layers that read and write rows.

`internal/guard` holds the rules as tests: at most 20,000 Go lines outside
tests, and only the packages it lists may write files. `internal/forge` has
the test that only it runs `gh`. Don't raise a budget or add to a list to
get a change in; say so in the ticket and ask.

## Getting unstuck
Saddle's top goal is to get work done, not to gum up the system and need
constant human intervention.
- Agents and the orchestrator may hand-fix things so work keeps moving: edit
  `.saddle/state.db` (back it up first), recreate branches, spawn a worker to
  do a repair, re-land work as fresh PRs. This includes overriding "don't use
  git or a worker" style rules when a tool is stuck and the owner has not
  forbidden it.
- Every hand fix must be followed up in the same session by (1) a regression
  test that reproduces the failure, written failing-first, and (2) a GitHub
  issue designing a better system so the hand fix is never needed again.
  Record the exact fix in the issue.
- Never leave the tool in a state where only manual intervention can unblock
  it. Any guard, sentinel or freeze that blocks work must offer a self-service
  escape hatch (see #119).
- Tell the user what you did in one or two sentences.

## Testing
- When you find something that does not work right, write a failing test that
  reproduces it first, then fix it. New behavior ships with tests. Name the
  covering tests in your PR description or done summary.
- Tests use the fake driver, the fake forge and real git in a temp directory.
  The soak (`internal/soak`) runs the whole of saddle against them; a failure
  prints its seed and the command that replays it.
