// Package triage asks TypeSafe's Jev, a cheap decision model that gives
// typed answers with a confidence, who has to answer a worker's question:
// the owner now, or the orchestrator. Its answer is advice. With no key, or
// when the call fails, a question is the owner's when it is without Jev.
package triage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	Purpose      = "question"     // what a call is for: the only one
	Owner        = "owner"        // the question is the owner's now
	Orchestrator = "orchestrator" // the default: the owner's after [questions] escalate_after
	// Sure is the least confidence at which "owner" is taken. Jev's
	// confidence is the margin between the choices: 0.6 is 80% to 20%.
	Sure = 0.6
	// InputUSDPerMillion is Jev's list price per million input tokens;
	// output is free (docs.typesafe.ai/models).
	InputUSDPerMillion = 0.042
	instructions       = "Who has to answer this question from a coding agent?"
)

var criteria = map[string]string{
	Owner: "Only the person who owns the project can answer: it asks for a product, scope, design, money or security decision, " +
		"for a secret or access, or for approval of something risky or irreversible.",
	Orchestrator: "Another engineer who can read the ticket and the code can answer: it is about how to do the work, " +
		"what the code or the ticket already says, or which ordinary technical option to take.",
}

// Answer is Jev's answer to one choice question.
type Answer struct {
	Choice     string  `json:"choice"`
	Confidence float64 `json:"confidence"`
}

// Jev answers one choice question about state, with the key it is given
// for that call, and says how many input tokens the call was billed.
type Jev interface {
	Ask(ctx context.Context, key, state, instructions string, criteria map[string]string) (Answer, int64, error)
}

// Decision is what one call came to. Route is Owner only for a sure
// "owner": an unsure answer and a failed call are both Orchestrator.
type Decision struct {
	Verdict, Route string
	Confidence     float64
	Tokens         int64
	Err            error
}

// Decide asks who has to answer the question a worker asked while on the
// task with this title. The key is in no part of what it returns.
func Decide(ctx context.Context, j Jev, key, title, question string) Decision {
	state := fmt.Sprintf("A coding agent working alone on the task %q stopped to ask:\n\n%s", title, question)
	a, tokens, err := j.Ask(ctx, key, state, instructions, criteria)
	d := Decision{Verdict: a.Choice, Route: Orchestrator, Confidence: a.Confidence, Tokens: tokens}
	if err != nil {
		d.Err = fmt.Errorf("%s", strings.ReplaceAll(err.Error(), key, "<key>"))
	} else if a.Choice == Owner && a.Confidence >= Sure {
		d.Route = Owner
	}
	return d
}

// HTTP is Jev over its API. The zero value is the real one.
type HTTP struct {
	BaseURL string        // "" is https://api.typesafe.ai
	Timeout time.Duration // of one request; 0 is 8s
	Backoff time.Duration // before the second try, doubling; 0 is 500ms
}

// Ask is one call to /v1/systemone, tried up to three times while Jev
// answers 429 or 529. Nothing else is retried.
func (h HTTP) Ask(ctx context.Context, key, state, instructions string, criteria map[string]string) (Answer, int64, error) {
	body, _ := json.Marshal(map[string]any{"state": state, "model": "jev-latest",
		"questions": map[string]any{"route": map[string]any{"type": "choice", "instructions": instructions, "criteria": criteria}}})
	client := http.Client{Timeout: cmp.Or(h.Timeout, 8*time.Second)}
	for try, wait := 1, cmp.Or(h.Backoff, 500*time.Millisecond); ; try, wait = try+1, wait*2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cmp.Or(h.BaseURL, "https://api.typesafe.ai")+"/v1/systemone", bytes.NewReader(body))
		if err != nil {
			return Answer{}, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return Answer{}, 0, err
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if busy := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 529; busy && try < 3 {
			select {
			case <-ctx.Done():
				return Answer{}, 0, ctx.Err()
			case <-time.After(wait):
				continue
			}
		}
		var out struct {
			Answers map[string]Answer
			Usage   struct {
				InputTokens int64 `json:"input_tokens"`
			}
		}
		if resp.StatusCode != http.StatusOK {
			return Answer{}, 0, fmt.Errorf("jev answered %s: %.200s", resp.Status, strings.TrimSpace(string(b)))
		} else if err := json.Unmarshal(b, &out); err != nil || out.Answers["route"].Choice == "" {
			return Answer{}, out.Usage.InputTokens, fmt.Errorf("jev's answer has no choice in it: %.200s", b)
		}
		return out.Answers["route"], out.Usage.InputTokens, nil
	}
}
