package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/triage"
)

const jevKey = "jev-test-key-0123456789"

// authed runs `saddle2 auth` with stdin and returns the exit code and
// everything it printed, to either stream.
func authed(stdin string, args ...string) (int, string) {
	var out bytes.Buffer
	code := Main(append([]string{"auth"}, args...), Env{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &out, Build: "test"})
	return code, out.String()
}

// `auth jev` stores the key it reads from stdin in a 0600 file under the
// config directory, --status says where the key comes from, --clear
// removes it, and nothing any of them prints holds the key. None needs a repo.
func TestAuthJevStoresReportsAndClearsTheKeyWithoutPrintingIt(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Chdir(t.TempDir()) // not a git checkout
	var printed string
	step := func(want string, stdin string, args ...string) {
		t.Helper()
		code, out := authed(stdin, args...)
		if printed += out; code != 0 || !strings.Contains(out, want) {
			t.Errorf("auth %v: exit %d, printed %q; want %q", args, code, out, want)
		}
	}
	step("Jev is off: no key is set.", "", "jev", "--status")
	step("Jev is on: its key is in "+triage.Path()+".", jevKey+"\n", "jev")
	if info, err := os.Stat(triage.Path()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the credentials file is %v, %v; want mode 0600", info, err)
	}
	if key, source := triage.Key(); key != jevKey || source != "file" {
		t.Errorf("the stored key is %q from %q", key, source)
	}
	step("Jev is on: its key is in "+triage.Path()+".", "", "--status", "jev")
	t.Setenv("JEV_TOKEN", jevKey+"-env")
	step("Jev is on: its key is in the environment", "", "jev", "--status")
	step("Jev is on: its key is in the environment", "", "jev", "--clear") // the stored one goes; the environment's stays
	t.Setenv("JEV_TOKEN", "")
	step("Jev is off", "", "jev", "--status")
	if _, err := os.Stat(triage.Path()); !os.IsNotExist(err) {
		t.Errorf("after --clear the file is still there: %v", err)
	}
	for _, bad := range [][]string{{"jev"}, {}, {"openai"}} { // no key on stdin; nothing named; not something saddle keeps
		code, out := authed(" \n", bad...)
		if printed += out; code == 0 || strings.Contains(out, "Jev is on") {
			t.Errorf("auth %v with an empty stdin: exit %d, printed %q", bad, code, out)
		}
	}
	if strings.Contains(printed, jevKey) {
		t.Errorf("a command printed the key:\n%s", printed)
	}
}

// Doctor says where Jev's key comes from, and that is never a failure.
// Usage has a row for Jev's calls, priced at its list price.
func TestDoctorAndUsageReportJev(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := newMachine(t)
	if c := m.doctor(t, 0)["Jev"]; c.Status != "ok" || !strings.HasPrefix(c.Detail, "off: ") {
		t.Errorf("with no key the check is %+v", c)
	}
	if err := triage.Save(jevKey); err != nil {
		t.Fatal(err)
	}
	if c := m.doctor(t, 0)["Jev"]; c.Status != "ok" || c.Detail != "on (file)" {
		t.Errorf("with a stored key the check is %+v", c)
	}
	t.Setenv("TYPESAFE_API_KEY", jevKey)
	if c := m.doctor(t, 0)["Jev"]; c.Status != "ok" || c.Detail != "on (env)" {
		t.Errorf("with a key in the environment the check is %+v", c)
	}
	if out := ok(t, "usage", "--state", m.state); strings.Contains(out, "Jev") {
		t.Errorf("with no calls usage printed %q", out)
	}
	s := open(t, m.state)
	err := s.Tx(context.Background(), func(x *store.Tx) error {
		for _, tokens := range []int64{444, 450, 0} { // the third failed before Jev counted anything
			if err := x.Triaged(0, store.TriageCall{Purpose: "question", TokensIn: tokens}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := ok(t, "usage", "--state", m.state)
	if !strings.Contains(out, "Jev") || strings.Join(strings.Fields(out[strings.Index(out, "Jev"):]), " ") != "Jev triage 894 3 calls ~$0.000038" {
		t.Errorf("usage printed %q", out)
	}
	if data, _ := os.ReadFile(filepath.Join(m.state, "state.db")); bytes.Contains(data, []byte(jevKey)) || strings.Contains(out, jevKey) {
		t.Error("the key is in state.db or in what usage printed")
	}
}
