Streams of `codex exec --json` (stdout only), from codex-cli 0.172.0.

Recorded from real turns in a scratch git repo, then scrubbed (the scratch
directory became `/scratch`; cf-ray and request ids were zeroed):

- `clean.jsonl`: a first turn that only replies.
- `mcp.jsonl`: a first turn that runs a shell command and calls the stdio MCP
  tool `finish` on a server named `saddle`.
- `resume.jsonl`: a second turn on `mcp.jsonl`'s session, started with
  `codex exec ... resume <id> -`. It changes a file and calls `finish`.
- `auth.jsonl`: a turn with `CODEX_HOME` pointing at an empty directory, so
  the CLI is signed out. Exit code 1.
- `badmodel.jsonl`: a turn with a model that does not exist. Exit code 1.

Constructed, because it cannot be provoked cheaply:

- `quota.jsonl`: the shape of a real failed turn (`error`, then
  `turn.failed`), with the usage-limit message whose parts are in the CLI's
  binary. The time format after "try again at" is not in the binary as a
  string and was not observed: it is a best reading of codex's source. A
  format the driver does not know gives a quota outcome with no reset time.
