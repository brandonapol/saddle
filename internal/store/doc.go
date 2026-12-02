// Package store owns Saddle's database: the schema, migrations and every SQL
// statement. It is the only package that writes under the state directory,
// apart from turn (attempt logs) and git (worktrees).
package store

// StateDir is the directory, under the repo root, that holds all of Saddle's
// state.
const StateDir = ".saddle"

// V1StateDir is where v1 kept its state: the same name, since the cutover
// (#986). `init` moves v1's aside (SetAside), and Foreign tells the two apart
// by the database, never by the name.
const V1StateDir = ".saddle"
