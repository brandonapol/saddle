package triage

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Path is the credentials file: $XDG_CONFIG_HOME/saddle/credentials.toml,
// with ~/.config for an unset XDG_CONFIG_HOME. It is the one file saddle
// writes outside a repo, so that a detached engine, which has no shell
// environment to count on, still has the key. It holds [jev] token.
func Path() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(cmp.Or(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config")), "saddle", "credentials.toml")
}

// Key is Jev's key and where it came from: "env" (JEV_TOKEN, then
// TYPESAFE_API_KEY), "file", or "" when there is none. Nothing keeps it:
// each call reads it again, so a key set while the engine runs is used.
func Key() (key, source string) {
	var file map[string]map[string]string
	if key = strings.TrimSpace(cmp.Or(os.Getenv("JEV_TOKEN"), os.Getenv("TYPESAFE_API_KEY"))); key != "" {
		return key, "env"
	} else if _, err := toml.DecodeFile(Path(), &file); err == nil && file["jev"]["token"] != "" {
		return file["jev"]["token"], "file"
	}
	return "", ""
}

// Save stores the key in the credentials file, mode 0600, through a
// temporary file and a rename: no reader sees half a file.
func Save(key string) error {
	_ = os.MkdirAll(filepath.Dir(Path()), 0o700)                      // CreateTemp says why, if it could not
	tmp, err := os.CreateTemp(filepath.Dir(Path()), ".credentials-*") // made 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	err = toml.NewEncoder(tmp).Encode(map[string]map[string]string{"jev": {"token": key}})
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), Path())
}

// Clear removes the stored key. The file holds nothing else.
func Clear() error {
	if err := os.Remove(Path()); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
