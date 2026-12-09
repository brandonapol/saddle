package store

// migrations are applied in order; PRAGMA user_version records how many have
// run. They are forward-only: never edit one that has shipped, add another.
var migrations = []string{schemaV1, schemaV2, schemaV3, schemaV4, schemaV5, schemaV6, schemaV7, schemaV8, schemaV9, schemaV10}

// schemaV10 gives a retry the time its run of failures began: how long an
// action has been failing, and the key that tells the owner once per run.
const schemaV10 = `ALTER TABLE retries ADD COLUMN since INTEGER NOT NULL DEFAULT 0`

// schemaV9 indexes the closed tasks that still have a worktree: the ones
// the engine has yet to clean up.
const schemaV9 = `CREATE INDEX tasks_cleanup ON tasks(id) WHERE state = 'closed' AND worktree <> ''`

// schemaV7: a ticket whose issue is labelled a bug, which autopilot takes first.
const schemaV7 = `ALTER TABLE tickets ADD COLUMN bug INTEGER NOT NULL DEFAULT 0`

// schemaV5: how a task's provider and model were chosen (core.Route's why).
const schemaV5 = `ALTER TABLE tasks ADD COLUMN why TEXT NOT NULL DEFAULT ''`

// schemaV6 indexes every inbox row by its task, for the orchestrator's
// conversation in the TUI.
const schemaV6 = `CREATE INDEX inbox_to ON inbox(to_task, id)`

// schemaV4: what a worker said when it called finish, kept for publishing,
// and the difficulty a task is routed by.
const schemaV4 = `
ALTER TABLE tasks ADD COLUMN difficulty TEXT NOT NULL DEFAULT '';
CREATE TABLE finishes(
  task INTEGER PRIMARY KEY REFERENCES tasks(id), status TEXT NOT NULL, summary TEXT NOT NULL,
  pr_title TEXT NOT NULL, pr_body TEXT NOT NULL, at INTEGER NOT NULL
);
`

// Times are Unix milliseconds. JSON columns hold arrays. A task's id is an
// integer shown as t<id>.
const schemaV1 = `
CREATE TABLE tasks(
  id           INTEGER PRIMARY KEY,
  ticket       TEXT NOT NULL DEFAULT '',
  title        TEXT NOT NULL,
  prompt       TEXT NOT NULL DEFAULT '',
  role         TEXT NOT NULL DEFAULT 'worker',
  state        TEXT NOT NULL,
  reason       TEXT NOT NULL DEFAULT '',
  since        INTEGER NOT NULL,
  provider     TEXT NOT NULL DEFAULT '',
  model        TEXT NOT NULL DEFAULT '',
  session      TEXT NOT NULL DEFAULT '',
  branch       TEXT NOT NULL DEFAULT '',
  worktree     TEXT NOT NULL DEFAULT '',
  pr           INTEGER NOT NULL DEFAULT 0,
  touches      TEXT NOT NULL DEFAULT '[]',
  after        TEXT NOT NULL DEFAULT '[]',
  fix_attempts INTEGER NOT NULL DEFAULT 0,
  held         INTEGER NOT NULL DEFAULT 0,
  created      INTEGER NOT NULL
);
CREATE INDEX tasks_live ON tasks(id) WHERE state NOT IN ('merged','closed');
CREATE INDEX tasks_ended ON tasks(since) WHERE state IN ('merged','closed');

CREATE TABLE attempts(
  id          INTEGER PRIMARY KEY,
  task        INTEGER NOT NULL REFERENCES tasks(id),
  provider    TEXT NOT NULL,
  model       TEXT NOT NULL DEFAULT '',
  argv        TEXT NOT NULL DEFAULT '[]',
  resume_argv TEXT NOT NULL DEFAULT '[]',
  pid         INTEGER NOT NULL DEFAULT 0,
  started     INTEGER NOT NULL,
  ended       INTEGER NOT NULL DEFAULT 0,
  outcome     TEXT NOT NULL DEFAULT '',
  detail      TEXT NOT NULL DEFAULT '',
  tokens_in   INTEGER NOT NULL DEFAULT 0,
  tokens_out  INTEGER NOT NULL DEFAULT 0,
  cost        REAL NOT NULL DEFAULT 0
);
CREATE INDEX attempts_task ON attempts(task, id);
CREATE INDEX attempts_running ON attempts(id) WHERE ended = 0;

CREATE TABLE inbox(
  id                INTEGER PRIMARY KEY,
  to_task           INTEGER NOT NULL REFERENCES tasks(id),
  sender            TEXT NOT NULL,
  kind              TEXT NOT NULL DEFAULT 'message',
  dedup             TEXT NOT NULL DEFAULT '',
  body              TEXT NOT NULL,
  created           INTEGER NOT NULL,
  delivered_attempt INTEGER
);
CREATE INDEX inbox_pending ON inbox(to_task, id) WHERE delivered_attempt IS NULL;
CREATE UNIQUE INDEX inbox_dedup ON inbox(to_task, dedup) WHERE dedup <> '';

CREATE TABLE questions(
  id          INTEGER PRIMARY KEY,
  task        INTEGER NOT NULL REFERENCES tasks(id),
  body        TEXT NOT NULL,
  options     TEXT NOT NULL DEFAULT '[]',
  asked       INTEGER NOT NULL,
  answer      TEXT,
  answered_by TEXT NOT NULL DEFAULT '',
  answered    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX questions_open ON questions(id) WHERE answer IS NULL;

CREATE TABLE tickets(
  forge_id    TEXT PRIMARY KEY,
  title       TEXT NOT NULL,
  body        TEXT NOT NULL DEFAULT '',
  approved_by TEXT NOT NULL DEFAULT '',
  difficulty  TEXT NOT NULL DEFAULT '',
  touches     TEXT NOT NULL DEFAULT '[]',
  after       TEXT NOT NULL DEFAULT '[]',
  needs       TEXT NOT NULL DEFAULT '[]',
  state       TEXT NOT NULL DEFAULT 'open',
  synced      INTEGER NOT NULL
);

CREATE TABLE prs(
  task      INTEGER PRIMARY KEY REFERENCES tasks(id),
  number    INTEGER NOT NULL,
  head_sha  TEXT NOT NULL DEFAULT '',
  state     TEXT NOT NULL DEFAULT '',
  checks    TEXT NOT NULL DEFAULT '',
  mergeable TEXT NOT NULL DEFAULT '',
  review    TEXT NOT NULL DEFAULT '',
  observed  INTEGER NOT NULL
);

CREATE TABLE settings(
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated    INTEGER NOT NULL,
  updated_by TEXT NOT NULL DEFAULT ''
);

CREATE TABLE loops(
  id       INTEGER PRIMARY KEY,
  prompt   TEXT NOT NULL,
  target   TEXT NOT NULL DEFAULT 'orchestrator',
  every_ms INTEGER NOT NULL,
  until    TEXT NOT NULL DEFAULT '',
  max_runs INTEGER NOT NULL DEFAULT 0,
  runs     INTEGER NOT NULL DEFAULT 0,
  next_at  INTEGER NOT NULL,
  ended    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE providers(
  name      TEXT PRIMARY KEY,
  available INTEGER NOT NULL DEFAULT 1,
  out_until INTEGER NOT NULL DEFAULT 0,
  detail    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE usage(
  minute     INTEGER NOT NULL,
  task       INTEGER NOT NULL,
  provider   TEXT NOT NULL,
  model      TEXT NOT NULL,
  tokens_in  INTEGER NOT NULL DEFAULT 0,
  tokens_out INTEGER NOT NULL DEFAULT 0,
  cost       REAL NOT NULL DEFAULT 0,
  PRIMARY KEY(minute, task, provider, model)
);

CREATE TABLE retries(
  key         TEXT PRIMARY KEY,
  inputs_hash TEXT NOT NULL,
  attempts    INTEGER NOT NULL DEFAULT 0,
  next_at     INTEGER NOT NULL,
  last_error  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE events(
  id   INTEGER PRIMARY KEY,
  ts   INTEGER NOT NULL,
  task INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL,
  data TEXT NOT NULL DEFAULT ''
);
CREATE INDEX events_ts ON events(ts);
`

// The session an attempt's usage was counted in, for a CLI that reports a
// session's running total (AddUsage).
const schemaV2 = `ALTER TABLE attempts ADD COLUMN session TEXT NOT NULL DEFAULT ''`

// schemaV3 gives a ticket the reason for its state, and indexes its tasks.
const schemaV3 = `
ALTER TABLE tickets ADD COLUMN reason TEXT NOT NULL DEFAULT '';
CREATE INDEX tasks_ticket ON tasks(ticket) WHERE ticket <> '';
`
