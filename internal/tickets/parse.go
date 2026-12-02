package tickets

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Fields is what a ticket's body says about how to run it.
type Fields struct {
	Difficulty string   // hard, standard or mechanical; "" when the body names none
	Touches    []string // path globs; a Claims line is read as Touches
	After      []int64  // issue numbers
	Needs      []string // capabilities, lower case
	Provider   string   // "" unless the body pins one
}

// keys maps the name on a line or heading, lower case, to the field it sets.
var keys = map[string]string{"claims": "touches", "touches": "touches", "difficulty": "difficulty", "after": "after",
	"needs": "needs", "provider": "provider"}

var (
	// keyLine is "After: #12", "**Difficulty: hard (why).**" or "**Claims:** a/**".
	keyLine  = regexp.MustCompile(`(?i)^\s*\**(difficulty|touches|claims|after|needs|provider)\**\s*:\**(.*)$`)
	heading  = regexp.MustCompile(`^\s*#{1,6}\s+(.*)$`)
	bullet   = regexp.MustCompile(`^\s*[-*+]\s+(.*)$`)
	level    = regexp.MustCompile(`(?i)\b(hard|standard|mechanical)\b`)
	issueRef = regexp.MustCompile(`#(\d+)`)
)

// Parse reads Difficulty, Touches (or Claims), After, Needs and Provider from
// a ticket body. Each may be a "Key: value" line, a "Key:" line followed by a
// bullet list, or the "### Key" section an issue form renders. The last one
// in the body wins. Code blocks and every other line (v1's "Model scope") are skipped.
func Parse(body string) Fields {
	raw := map[string]string{}
	key, section, fenced := "", false, false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced, key = !fenced, ""
			continue
		}
		if fenced {
			continue
		}
		if m := keyLine.FindStringSubmatch(line); m != nil {
			key, section = keys[strings.ToLower(strings.TrimSpace(m[1]))], false
			raw[key] = m[2]
			if strings.TrimSpace(m[2]) != "" {
				key = "" // the value was on the line; no list follows
			}
		} else if m := heading.FindStringSubmatch(line); m != nil {
			if key, section = keys[strings.ToLower(strings.TrimSpace(m[1]))], true; key != "" {
				raw[key] = ""
			}
		} else if m := bullet.FindStringSubmatch(line); key != "" && m != nil {
			raw[key] += "\n" + m[1]
		} else if section && key != "" {
			raw[key] += "\n" + line
		} else {
			key = "" // a list after "Key:" ends at the first line that isn't a bullet
		}
	}
	f := Fields{
		Difficulty: strings.ToLower(level.FindString(raw["difficulty"])),
		Touches:    list(raw["touches"]),
		Needs:      list(strings.ToLower(raw["needs"])),
	}
	for _, m := range issueRef.FindAllStringSubmatch(raw["after"], -1) {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && !slices.Contains(f.After, n) {
			f.After = append(f.After, n)
		}
	}
	if p := list(strings.ToLower(raw["provider"])); len(p) > 0 {
		f.Provider = p[0]
	}
	return f
}

// list splits a value on commas and white space. An issue form's empty field
// ("_No response_") is no values.
func list(s string) []string {
	if strings.Contains(strings.ToLower(s), "_no response_") {
		return nil
	}
	var out []string
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if w = strings.Trim(w, "`"); w != "" && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}
