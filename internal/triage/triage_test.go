package triage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const secret = "jev-test-key-0123456789"

// home is an empty config directory and an environment with no key in it.
func home(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for k, v := range map[string]string{"XDG_CONFIG_HOME": dir, "JEV_TOKEN": "", "TYPESAFE_API_KEY": ""} {
		t.Setenv(k, v)
	}
	return dir
}

// JEV_TOKEN comes before TYPESAFE_API_KEY, and both before the file. The
// key is read each time, so a change is seen by the next call.
func TestTheKeyIsLookedUpInTheEnvironmentThenTheFile(t *testing.T) {
	dir := home(t)
	if key, source := Key(); key != "" || source != "" {
		t.Fatalf("with nothing set Key is %q from %q", key, source)
	}
	if Path() != filepath.Join(dir, "saddle", "credentials.toml") {
		t.Errorf("the file is %s", Path())
	}
	if err := Save("from-file"); err != nil {
		t.Fatal(err)
	}
	if key, source := Key(); key != "from-file" || source != "file" {
		t.Errorf("with a file Key is %q from %q", key, source)
	}
	t.Setenv("TYPESAFE_API_KEY", "from-typesafe")
	if key, source := Key(); key != "from-typesafe" || source != "env" {
		t.Errorf("with TYPESAFE_API_KEY Key is %q from %q", key, source)
	}
	t.Setenv("JEV_TOKEN", " from-jev\n")
	if key, source := Key(); key != "from-jev" || source != "env" {
		t.Errorf("with JEV_TOKEN Key is %q from %q", key, source)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", dir)
	if Path() != filepath.Join(dir, ".config", "saddle", "credentials.toml") {
		t.Errorf("without XDG_CONFIG_HOME the file is %s", Path())
	}
}

// The file is 0600 in a 0700 directory, replaced by a rename that leaves
// no temporary file, and Clear removes it, twice without complaint.
func TestTheCredentialsFileIsPrivateAndReplacedWhole(t *testing.T) {
	home(t)
	for _, key := range []string{"first", secret} {
		if err := Save(key); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(Path())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v, %v; want mode 0600", info.Mode(), err)
	}
	if dir, _ := os.Stat(filepath.Dir(Path())); dir.Mode().Perm() != 0o700 {
		t.Errorf("its directory is %v; want 0700", dir.Mode())
	}
	if names, _ := os.ReadDir(filepath.Dir(Path())); len(names) != 1 {
		t.Errorf("the directory holds %v; want only the file", names)
	}
	if data, _ := os.ReadFile(Path()); string(data) != "[jev]\n  token = \""+secret+"\"\n" {
		t.Errorf("the file is %q", data)
	}
	for range 2 {
		if err := Clear(); err != nil {
			t.Fatal(err)
		}
	}
	if key, source := Key(); key != "" || source != "" {
		t.Errorf("after Clear Key is %q from %q", key, source)
	}
}

// serve is Jev answering each request with the next of replies: a status
// and a body. It returns the client and the requests it got.
func serve(t *testing.T, replies ...func(http.ResponseWriter)) (HTTP, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := map[string]any{"path": r.Method + " " + r.URL.Path, "auth": r.Header.Get("Authorization")}
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		got = append(got, req)
		reply := replies[min(len(got), len(replies))-1]
		mu.Unlock()
		reply(w)
	}))
	t.Cleanup(srv.Close)
	return HTTP{BaseURL: srv.URL, Backoff: time.Millisecond, Timeout: 5 * time.Second}, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func status(code int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The request is the one the live API took, and the two answers in
// testdata are what it gave (jev-1.14.0, December 2026): a sure "owner" is
// the owner's, an unsure "orchestrator" is the default.
func TestOneCallAsksTheTypedQuestionAndReadsTheRecordedAnswers(t *testing.T) {
	h, got := serve(t, status(200, fixture(t, "owner.json")), status(200, fixture(t, "unsure.json")))
	d := Decide(context.Background(), h, secret, "Add a rate limiter", "May I drop the old uploads table?")
	if d != (Decision{Verdict: "owner", Route: Owner, Confidence: 1, Tokens: 444}) {
		t.Errorf("the sure answer came to %+v", d)
	}
	d = Decide(context.Background(), h, secret, "Add a rate limiter", "Reject or queue?\nOptions: reject | queue")
	if d != (Decision{Verdict: "orchestrator", Route: Orchestrator, Confidence: 0.1, Tokens: 450}) {
		t.Errorf("the unsure answer came to %+v", d)
	}
	req := got()[1]
	q, _ := req["questions"].(map[string]any)["route"].(map[string]any)
	if req["path"] != "POST /v1/systemone" || req["auth"] != "Bearer "+secret || req["model"] != "jev-latest" ||
		req["state"] != "A coding agent working alone on the task \"Add a rate limiter\" stopped to ask:\n\nReject or queue?\nOptions: reject | queue" ||
		q["type"] != "choice" || q["instructions"] != "Who has to answer this question from a coding agent?" || len(q["criteria"].(map[string]any)) != 2 {
		t.Errorf("the request was %+v", req)
	}
}

// "owner" below the confidence that makes it sure is the default route.
func TestAnUnsureOwnerIsTheDefaultRoute(t *testing.T) {
	for conf, want := range map[float64]string{0.59: Orchestrator, 0.6: Owner} {
		d := Decide(context.Background(), fakeJev{Answer{Choice: Owner, Confidence: conf}, nil}, secret, "t", "q")
		if d.Route != want || d.Verdict != Owner || d.Err != nil {
			t.Errorf("owner at %v came to %+v, want the route %s", conf, d, want)
		}
	}
}

type fakeJev struct {
	a   Answer
	err error
}

func (f fakeJev) Ask(context.Context, string, string, string, map[string]string) (Answer, int64, error) {
	return f.a, 7, f.err
}

// 429 and 529 are tried again, three tries in all. Any other failure is
// not: an HTTP error, an answer with no choice and a timeout each end the
// call, as the default route, with an error that does not hold the key.
func TestOnlyBusyAnswersAreRetriedAndEveryFailureIsTheDefaultRoute(t *testing.T) {
	h, got := serve(t, status(429, "slow down"), status(529, "overloaded"), status(200, fixture(t, "owner.json")))
	if d := Decide(context.Background(), h, secret, "t", "q"); d.Route != Owner || d.Err != nil || len(got()) != 3 {
		t.Errorf("busy twice, then an answer: %+v after %d requests", d, len(got()))
	}
	slow := func(w http.ResponseWriter) { time.Sleep(300 * time.Millisecond) }
	for name, c := range map[string]struct {
		reply    func(http.ResponseWriter)
		requests int
		want     string
	}{
		"always busy":  {status(429, "slow down"), 3, "jev answered 429 Too Many Requests: slow down"},
		"an error":     {status(500, "it broke, "+secret), 1, "jev answered 500 Internal Server Error: it broke, <key>"},
		"no choice":    {status(200, `{"answers":{},"usage":{"input_tokens":9}}`), 1, "jev's answer has no choice in it"},
		"not JSON":     {status(200, "<html>"), 1, "jev's answer has no choice in it: <html>"},
		"too slow":     {slow, 1, "Client.Timeout exceeded"},
		"unauthorised": {status(401, `{"error":"bad key"}`), 1, "jev answered 401 Unauthorized"},
	} {
		h, got := serve(t, c.reply)
		if name == "too slow" {
			h.Timeout = 20 * time.Millisecond
		}
		d := Decide(context.Background(), h, secret, "t", "q")
		if d.Route != Orchestrator || d.Err == nil || !strings.Contains(d.Err.Error(), c.want) || strings.Contains(d.Err.Error(), secret) || len(got()) != c.requests {
			t.Errorf("%s: %+v after %d requests; want the default route, an error with %q and %d requests", name, d, len(got()), c.want, c.requests)
		}
	}
	// A call that is cancelled while it waits to try again ends there.
	var asked atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	h, _ = serve(t, func(w http.ResponseWriter) {
		asked.Add(1)
		cancel()
		w.WriteHeader(529)
	})
	h.Backoff = time.Minute
	if d := Decide(ctx, h, secret, "t", "q"); !errors.Is(ctx.Err(), context.Canceled) || d.Err == nil || d.Route != Orchestrator || asked.Load() != 1 {
		t.Errorf("cancelled while backing off: %+v after %d requests", d, asked.Load())
	}
}
