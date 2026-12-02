# Versioning saddle

Saddle is built from source. A version is an annotated `vX.Y.Z` git tag on
`main`, with a `CHANGELOG.md` section for it. There are no prebuilt binaries:
install with `make install` from a checkout.

Only the owner tags. Agents never push tags.

## Versions so far

- **v0.1.0** is saddle v1: tmux workers, hooks and claims, the merge train
  and stacked PRs. Its tree is no longer on `main`; the tag keeps it.
- **v0.2.0** is the first tag of the rewrite (the design
  [ADR 0013](adr/0013-saddle-v2.md) calls "v2"; that is the design's name,
  not a version). It is a different program under the same name, so its
  changelog section lists the rewrite under **Breaking changes**: the
  commands, the config keys, the MCP tools and the schema all changed, the
  hook protocol is gone, and no v1 state is read or migrated. `saddle init`
  moves a v1 `.saddle/` aside to `.saddle.v1/` (see the README, "Moving from
  v1"). The Go module is still `github.com/brandonapol/saddle`, with no `/v2`
  suffix: that suffix belongs to a v2.x tag, which this is not.

## Versioning policy

Saddle uses [SemVer](https://semver.org). Tags are `vMAJOR.MINOR.PATCH`,
with no prerelease suffix.

These are saddle's public interface, so they decide the bump:

| Surface | Examples |
| --- | --- |
| CLI | command names, flags, exit codes, `--json` output fields (`internal/cli`) |
| Config keys | `.saddle/config.toml` sections and keys, their defaults (`internal/config`) |
| MCP tools | the worker's and the orchestrator's tool names, parameters and results (`internal/mcp`) |
| state.db schema | `PRAGMA user_version`, the number of migrations in `internal/store` |

v1's fifth surface, the Claude Code hook protocol, is gone: saddle installs
and runs no hooks.

| Bump | When |
| --- | --- |
| **Major** | Something above is removed or changes incompatibly: a flag or config key is dropped or renamed, a `--json` field changes type, an MCP tool loses a parameter, or a state.db migration can't be read by the previous version. |
| **Minor** | New behaviour that stays compatible: new commands, flags, config keys, MCP tools or optional parameters, and **any state.db schema change** (new migrations). |
| **Patch** | Bug fixes, docs and performance, with no schema change and nothing above added or removed. |

While saddle is at 0.x, a minor bump may also carry breaking changes. They are
always listed under **Breaking changes** in the changelog. Label the PR
`breaking`, or put `!` before the colon in its title (`feat!: ...`).

A schema change is never a patch. An older binary refuses a newer database
("state.db was created by a newer saddle; upgrade this binary") and changes
nothing in it, so going back to an older version means restoring a backup
(see [Migrations](#migrations)).

## What a binary knows about itself

`make install` stamps the version with `-ldflags`, from `git describe`:

```console
$ saddle version
saddle v0.2.0
```

A build from an untagged commit reports a git description such as
`v0.2.0-3-gabc1234`, with `-dirty` for uncommitted changes, or the commit
when there is no tag. It never claims a tagged version. A binary built
without `make` (plain `go build`) reports the commit Go recorded.

This string is also the binary's build id. The engine records it in its
heartbeat, which `saddle status` prints, and a command run from a different
build asks the running engine to hand over.

Changed from v1: the output is `saddle <version>`, not the version alone,
and there is no `saddle version --long` or `--json`. The commit is in the
description, and the schema number is in `PRAGMA user_version` of
`.saddle/state.db`.

## Tagging a version

You need a clean checkout of `main` that matches `origin/main`.

1. **Write the changelog.**

   ```sh
   make changelog VERSION=0.2.0     # = scripts/changelog.sh --version v0.2.0 --write
   ```

   This lists the PRs merged into `main` since the previous `v*` tag (all of
   them when there is none) with `gh`, and groups them by label, falling
   back to the conventional prefix in the title:

   | Section | Labels | Prefixes |
   | --- | --- | --- |
   | Breaking changes | `breaking` | `type!:` |
   | Features | `enhancement`, `feature` | `feat:` |
   | Fixes | `bug`, `fix` | `fix:` |
   | Performance | `performance`, `perf` | `perf:` |
   | Documentation | `documentation`, `docs` | `docs:` |
   | Build and CI | `ci`, `build`, `dependencies` | `ci:`, `build:` |
   | Other changes | anything else | |

   Prefixes like `fix(store):`, `store:` or `v2:` are removed from each
   entry. AI co-author trailers and "Generated with" lines never appear in
   the notes. Edit the section if it needs editing, then get it onto `main`
   through a normal PR.

   For v0.2.0, write the **Breaking changes** entry by hand: the rewrite
   came in as many PRs, none labelled `breaking`.

2. **Tag it** once that PR has merged and `make check` passes on `main`:

   ```sh
   git tag -a v0.2.0 -m v0.2.0 && git push origin v0.2.0
   ```

   `scripts/changelog.sh --extract v0.2.0` prints the tag's section, for
   notes elsewhere. Never move a pushed tag. Tag a patch version instead.

## Upgrading

From a checkout, `make upgrade` fast-forwards `main` from origin and
reinstalls (off `main`, it just reinstalls the checkout). It refuses with
uncommitted changes on `main`.

### Migrations

`internal/store` applies migrations whenever a binary opens `state.db`. Before
it migrates a database that an older binary wrote, it copies the database to
`state.db.bak-schema<N>-<time>` beside it.

To go back to an older binary across a schema change, run
`saddle down --turns`, install the older version, and copy that backup over
`.saddle/state.db`. An older binary can't read a newer schema.

### Version skew

The engine keeps the binary it started with and records its build id. A
command that changes something, run from a different build, asks the running
engine to stop between ticks and starts its own; running turns carry on. So
after `make upgrade` the next such command moves the engine to the new
binary. `saddle up` keeps the binary it started with until you quit and run
it again.
