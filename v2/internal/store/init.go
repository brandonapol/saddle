package store

import (
	"bytes"
	"errors"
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
