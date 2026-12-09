# Fixtures for the claude driver

Streams of `claude` 2.1.333 (`claude --version`), one JSON line per line, as
`claude -p --output-format stream-json --verbose` printed them on stdout.

| File | What | Exit | Source |
|---|---|---|---|
| `clean.jsonl` | "Reply with the single word ok" | 0 | recorded |
| `mcp.jsonl` | calls `finish` on a stdio MCP server named `saddle` | 0 | recorded |
| `resume.jsonl` | a second turn on `mcp.jsonl`'s session, with `--resume` | 0 | recorded |
| `auth.jsonl` | a turn with an empty `CLAUDE_CONFIG_DIR`, so signed out | 1 | recorded |
| `quota.jsonl` | a usage limit | 1 | constructed |

The recorded turns ran in an empty git repository with
`--model haiku --mcp-config <file> --allowedTools mcp__saddle --disallowedTools 'Bash(git push:*)'`
and the prompt on stdin.

Scrubbed after recording: home and temp directory paths, the login's expiry
time, and thinking signatures. The `init` line listed the recording machine's
own plugins, skills, agents, slash commands and MCP servers; those lists are
emptied, and `tools` and `mcp_servers` keep only the built-in tools and the
`saddle` server. Nothing else is changed.

`quota.jsonl` is not a recording: a usage limit cannot be provoked cheaply.
It is `auth.jsonl` with the session id replaced, the assistant line's `error`
set to `rate_limit` and its text to a usage-limit message, the result line's
`api_error_status` set to 429, and a `rate_limit_event` line added whose
`status` is `rejected`. The `rate_limit_event` shape is the one the recorded
turns print with `status: allowed`. Replace it with a recording when a real
limit is hit.

`resume_unfinished.jsonl` is a trimmed recording of a resumed turn (claude
2.1.333) whose session had left a background task: the CLI reports the task
stopped, prints a `result` line with an empty result, prints a second `init`
and only then starts the real turn. Kept: the task notification, both
`init` lines, the empty `result` and one tool call. Its last line, the real
turn's `result`, is built from `resume.jsonl`'s (the recorded turn was killed
by the wrapper before it printed one). Paths scrubbed.
