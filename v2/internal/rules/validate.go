package rules

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/forge"
)

// PR is what a worker wrote, as Validate reads it.
type PR struct {
	Title   string
	Body    string
	Commits []string // each commit's whole message, subject first
	Ticket  int64    // the ticket the task does; 0 for a task without one
}

// Violation is one rule a PR breaks.
type Violation struct {
	Rule   string // "template", "closes", "title", "commit" or "attribution"
	Source string // where the rule is written: a file, a config key, or "saddle"
	Detail string // what is wrong, in words the worker can act on
}

func (v Violation) String() string { return fmt.Sprintf("%s (%s): %s", v.Rule, v.Source, v.Detail) }

var (
	headingRe = regexp.MustCompile(`^#{1,6}\s+\S`)
	commentRe = regexp.MustCompile(`(?s)<!--.*?-->`)
)

// attributionRes match the lines that credit an AI tool. A human co-author
// is not one.
const aiNames = `(claude|anthropic|codex|openai|chatgpt|grok|x\.ai|copilot|gemini|cursor|aider|devin)`

var attributionRes = []*regexp.Regexp{
	regexp.MustCompile(`(?im)^\s*co-authored-by:.*\b` + aiNames + `\b.*$`),
	regexp.MustCompile(`(?im)^\s*claude-session:.*$`),
	regexp.MustCompile(`(?im)^.*\bgenerated (with|by) \[?` + aiNames + `\b.*$`),
}

// headings lists a template's heading lines, skipping fenced code.
func headings(text string) (out []string) {
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced && headingRe.MatchString(line) {
			out = append(out, line)
		}
	}
	return out
}

// followsTemplate checks a body's structure against one template: every
// heading present and in order, and none of the template's comments left.
func followsTemplate(t Template, body string) (out []Violation) {
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		lines = append(lines, strings.TrimSpace(line))
	}
	find := func(h string, from int) int {
		for i := from; i < len(lines); i++ {
			if lines[i] == h {
				return i
			}
		}
		return -1
	}
	pos, prev := 0, ""
	for _, h := range headings(t.Text) {
		switch i := find(h, pos); {
		case i >= 0:
			pos, prev = i+1, h
		case find(h, 0) >= 0:
			out = append(out, Violation{"template", t.Path, fmt.Sprintf("the heading %q is out of order: it belongs after %q", h, prev)})
		default:
			out = append(out, Violation{"template", t.Path, fmt.Sprintf("the heading %q is missing: keep every heading of the template, in its order", h)})
		}
	}
	for _, c := range commentRe.FindAllString(t.Text, -1) {
		if strings.Contains(body, c) {
			out = append(out, Violation{"template", t.Path, fmt.Sprintf("the template's comment %q is still in the body: replace it with your text", c)})
		}
	}
	return out
}

// Validate checks a PR's structure against the rules. It is pure: the same
// rules and PR always give the same violations, in the same order. It does
// not judge whether a ticked checklist box is true.
func Validate(r Rules, pr PR) (out []Violation) {
	if strings.TrimSpace(pr.Title) == "" {
		out = append(out, Violation{"title", "saddle", "the PR has no title"})
	} else if !matches(r.Title, pr.Title) {
		out = append(out, Violation{"title", r.Title.Source, fmt.Sprintf("the title %q does not match %s", pr.Title, r.Title.Pattern)})
	}
	// With several templates the body follows one; report against the one
	// it is closest to.
	var best []Violation
	for i, t := range r.Templates {
		if vs := followsTemplate(t, pr.Body); i == 0 || len(vs) < len(best) {
			best = vs
		}
	}
	out = append(out, best...)
	if pr.Ticket > 0 {
		closes := regexp.MustCompile(fmt.Sprintf(`(?i)\b(close[sd]?|fix(e[sd])?|resolve[sd]?):?\s+#%d\b`, pr.Ticket))
		if !closes.MatchString(commentRe.ReplaceAllString(pr.Body, "")) {
			out = append(out, Violation{"closes", "saddle", fmt.Sprintf("the body does not say \"Closes #%d\", so merging would leave the ticket open", pr.Ticket)})
		}
	}
	for _, msg := range pr.Commits {
		subject, _, _ := strings.Cut(msg, "\n")
		if !matches(r.Commit, subject) {
			out = append(out, Violation{"commit", r.Commit.Source, fmt.Sprintf("the commit subject %q does not match %s", subject, r.Commit.Pattern)})
		}
	}
	if r.Attribution == AttributionNone {
		texts := append([]string{pr.Body}, pr.Commits...)
		for i, text := range texts {
			where := "the PR body"
			if i > 0 {
				subject, _, _ := strings.Cut(text, "\n")
				where = fmt.Sprintf("the commit %q", subject)
			}
			for _, re := range attributionRes {
				for _, line := range re.FindAllString(text, -1) {
					out = append(out, Violation{"attribution", r.AttributionSource, fmt.Sprintf("%s credits an AI tool: remove the line %q", where, strings.TrimSpace(line))})
				}
			}
		}
	}
	return out
}

// matches reports whether s meets a convention. No convention, or one whose
// pattern does not compile (Load refuses those), is met by anything.
func matches(c Convention, s string) bool {
	re, err := regexp.Compile(c.Pattern)
	return c.Pattern == "" || err != nil || re.MatchString(s)
}

// Brief is the text put in every worker's brief: the rules Validate will
// check, the template itself, and how the PR will merge.
func Brief(r Rules) string {
	var b strings.Builder
	b.WriteString("## This repo's rules for your PR\n\nSaddle checks these when you finish. A PR that breaks one comes back to you with the rule named.\n\n")
	convention := func(what string, c Convention) {
		if c.Pattern != "" {
			fmt.Fprintf(&b, "- %s must match `%s` (%s).\n", what, c.Pattern, c.Source)
		}
	}
	convention("The PR title", r.Title)
	convention("Every commit subject", r.Commit)
	switch len(r.Templates) {
	case 0:
		b.WriteString("- The repo has no PR template. Say in the body what changed, why, and which tests cover it.\n")
	case 1:
		b.WriteString("- The PR body follows the template below: every heading kept, in its order, and each `<!-- comment -->` replaced by your text. Checklist boxes are yours to tick or answer truthfully.\n")
	default:
		b.WriteString("- The PR body follows one of the templates below, whichever fits the change: every heading kept, in its order, and each `<!-- comment -->` replaced by your text. Checklist boxes are yours to tick or answer truthfully.\n")
	}
	b.WriteString("- If your task has a ticket, the body says `Closes #<ticket number>`.\n")
	if r.Attribution == AttributionNone {
		fmt.Fprintf(&b, "- No AI attribution (%s): no `Co-Authored-By` trailer naming an AI tool, no `Claude-Session` trailer and no \"Generated with\" line, in any commit or in the PR body.\n", r.AttributionSource)
	}
	switch method := MergeMethod(r); {
	case method == forge.Squash && r.Repo.SquashTitle == "pr_title":
		b.WriteString("- The forge merges by squash: your PR title becomes the commit subject on base, so write it as one.\n")
	default:
		fmt.Fprintf(&b, "- The forge merges by %s. Saddle asks; you never merge.\n", method)
	}
	var waits []string
	if len(r.Repo.RequiredChecks) > 0 {
		waits = append(waits, "the checks "+strings.Join(r.Repo.RequiredChecks, ", "))
	}
	if r.Repo.Reviews > 0 {
		waits = append(waits, fmt.Sprintf("%d approving review(s)", r.Repo.Reviews))
	}
	if r.Repo.CodeOwners {
		waits = append(waits, "a code owner's review")
	}
	if len(waits) > 0 {
		fmt.Fprintf(&b, "- Before it merges the repo requires: %s.\n", strings.Join(waits, "; "))
	}
	for _, t := range r.Templates {
		fmt.Fprintf(&b, "\nTemplate `%s`:\n\n````markdown\n%s\n````\n", t.Path, strings.TrimRight(t.Text, "\n"))
	}
	return b.String()
}
