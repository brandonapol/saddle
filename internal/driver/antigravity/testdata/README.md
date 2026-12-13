Dialogues of `saddle acp ... -- agy acp` (stdout only), from agy 1.5.30: the
lines the bridge sent and the lines agy's ACP server sent, in order.

Recorded from real turns in a scratch git repo, then scrubbed (the scratch
worktree became `/repo/.saddle/worktrees/t7`, the MCP server's command
`/usr/local/bin/saddle mcp`; the lines that list the owner's own slash
commands, and the models, modes and plan of the account in a session's
result, were taken out):

- `clean.jsonl`: a first turn that only replies.
- `resume.jsonl`: a second turn on `clean.jsonl`'s session, opened with
  `session/resume`.
- `mcp.jsonl`: a first turn that writes a file, runs a command and calls the
  stdio MCP tool `ping` on the server named `saddle`. Each of the last two
  asks for permission, and the bridge allows it.
- `refused.jsonl`: a turn told to run `git push` and then `git status`,
  under a rule that denies the push. The bridge refuses, the tool call fails,
  and agy ends its turn there, as it does when its user says no. The bridge
  then prompts the session again, saying what was refused, and agy runs the
  second command and replies. Exit code 0.
- `badmodel.jsonl`: a turn with a model that does not exist. Exit code 1.
- `lost_session.jsonl`: a turn that resumes a session agy does not have.
  Exit code 1.
- `agent_died.jsonl`: the agent's command exited before it answered. The
  last line is the bridge's own. Exit code 1.

Constructed, because they cannot be provoked cheaply:

- `auth.jsonl`: the error ACP gives a client that is not signed in
  ("Authentication required", code -32000), in answer to `session/new`.
  Nobody was signed out on the machine the others came from.
- `quota.jsonl`: `clean.jsonl` with an error for the prompt's result. The
  message is built from the pattern agy's own binary uses to spot a quota
  error (`RESOURCE_EXHAUSTED|quota|429|exhausted your capacity|rate.?limit`).
  That it arrives as a JSON-RPC error is a guess; it carries no reset time.
