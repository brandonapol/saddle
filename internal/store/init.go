package store

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Init makes the state directory dir for `init`: the directory, config.toml
// holding config unless one is already there, and a line
// in the repo's .git/info/exclude so git never sees the directory. It
// installs no hooks. A dir that is not at the top of a git checkout gets no
// exclude line.
func Init(dir, config string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "config.toml"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(config)
		err = errors.Join(err, f.Close())
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return exclude(dir)
}

// exclude adds dir to .git/info/exclude of the checkout it is at the top of.
func exclude(dir string) error {
	info := filepath.Join(filepath.Dir(dir), ".git", "info")
	if fi, err := os.Stat(filepath.Dir(info)); err != nil || !fi.IsDir() {
		return nil
	}
	line := "/" + filepath.Base(dir) + "/\n"
	old, _ := os.ReadFile(filepath.Join(info, "exclude"))
	if bytes.Contains(append([]byte("\n"), old...), []byte("\n"+line)) {
		return nil
	}
	if len(old) > 0 && !bytes.HasSuffix(old, []byte("\n")) {
		line = "\n" + line
	}
	if err := os.MkdirAll(info, 0o755); err != nil {
		return err
	}
	x, err := os.OpenFile(filepath.Join(info, "exclude"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = x.WriteString(line)
	return errors.Join(err, x.Close())
}

// appID is PRAGMA application_id in a database this version made ("SDL2").
// v1 never set one, so its state.db reads 0.
const appID = 0x53444C32

// Foreign says what dir's state.db is when this version did not make it:
// v1's. It is "" when there is none or it is this version's: it carries
// appID, or it is empty, or it was made before appID and has the attempts
// table, which v1 never had. It only reads.
func Foreign(dir string) (string, error) {
	path := filepath.Join(dir, DBFile)
	if _, err := os.Stat(path); err != nil {
		return "", nil
	}
	r, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return "", err
	}
	defer r.Close()
	var id, version, tables, ours int
	err = r.QueryRow(`SELECT (SELECT * FROM pragma_application_id), (SELECT * FROM pragma_user_version),
		count(*), count(*) FILTER (WHERE name = 'attempts') FROM sqlite_master`).Scan(&id, &version, &tables, &ours)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if id == appID || tables == 0 || ours > 0 {
		return "", nil
	}
	return fmt.Sprintf("v1's state.db (schema %d), not this version's", version), nil
}

// SetAside moves v1's state directory dir, whole, to dir.v1, for `init`, and
// says what it did, a line each. A dir that is not v1's is left alone. It
// deletes nothing, and stops when dir.v1 is already there.
func SetAside(dir string) ([]string, error) {
	what, err := Foreign(dir)
	if what == "" || err != nil {
		return nil, err
	}
	aside := dir + ".v1"
	if _, err := os.Lstat(aside); err == nil {
		return nil, fmt.Errorf("%s holds %s, and %s is already there: move one of them out of the way, then run init again", dir, what, aside)
	}
	if err := os.Rename(dir, aside); err != nil {
		return nil, err
	}
	did := []string{fmt.Sprintf("moved %s to %s: it holds %s, and is kept whole", dir, aside, what)}
	if kept, _ := os.ReadDir(filepath.Join(aside, "worktrees")); len(kept) > 0 {
		did = append(did, fmt.Sprintf("left alone: v1's %d worktrees moved with it; `git worktree prune` forgets them, `git worktree repair %s/worktrees/*` keeps them", len(kept), aside))
	}
	return did, exclude(aside)
}

// WriteConfig replaces dir's config.toml with text, for `saddle config`, by
// a rename so the engine never reads half of it. It refuses when the file no
// longer holds old, what the editor started from ("" for no file), so an
// edit made meanwhile is not lost.
func WriteConfig(dir, old, text string) error {
	path := filepath.Join(dir, "config.toml")
	now, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if string(now) != old {
		return fmt.Errorf("%s changed since it was read: open it again", path)
	}
	f, err := os.CreateTemp(dir, "config.toml.tmp*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	err = errors.Join(err, f.Chmod(0o600), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
