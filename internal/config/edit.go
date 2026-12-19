package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Kind is how a field's value is typed in: what Set does with the text.
type Kind int

// The kinds.
const (
	Text     Kind = iota // a string, quoted
	Duration             // a Go duration string, quoted
	Number               // as typed
	Switch               // true or false
	Choice               // one of Choices, quoted
	List                 // comma-separated strings, a TOML array
	Raw                  // a TOML value as typed, or else a string
)

// Field is one key of config.toml, as the editor shows it. Value and
// Default are TOML text; "" is none.
type Field struct {
	Key     string // e.g. orchestrator.provider
	Kind    Kind
	Choices []string // what a Choice may be
	Help    string   // its comment in the template
	Value   string   // as the file sets it
	Default string   // as the template sets it, which a missing line keeps
	float   bool
}

// choices are the values each enumerated key accepts besides unset, which
// parse also checks.
var choices = map[string][]string{
	"repo.attribution": {"none", "allowed"},
	"merge.method":     {"merge", "squash", "rebase"},
	"forge.cli":        {"gh", "glab", "none"},
	"infinite.approve": {"owner"},
}

var durations = []string{"turn.idle_timeout", "turn.grace", "forge.interval", "infinite.every", "questions.escalate_after", "limits.action_alert_after", "window"}

// Fields lists every key the template knows, in its order, with its value
// in text. The keys of [providers.claude] are repeated for every provider.
func Fields(text string) []Field {
	every := everyKey()
	md, _ := toml.Decode(every, &map[string]any{})
	c, _ := parse(text)
	providers := slices.Sorted(maps.Keys(c.Providers))
	lines, tmpl, all := strings.Split(text, "\n"), strings.Split(template, "\n"), strings.Split(every, "\n")
	var out []Field
	for _, k := range md.Keys() {
		parent := k[:len(k)-1]
		if len(parent) == 0 || header(all, k.String()) >= 0 || header(all, parent.String()) < 0 {
			continue // a table, or a key inside an inline table
		}
		names := []string{""}
		if k[0] == "providers" {
			names = providers
		}
		for _, name := range names {
			key := slices.Clone(k)
			if name != "" {
				key[1] = name
			}
			f := Field{Key: strings.Join(key, "."), Kind: Text}
			switch typ := md.Type(k...); {
			case f.Key == "ci.required" || typ == "Hash" || typ == "Datetime":
				f.Kind = Raw
			case typ == "Integer" || typ == "Float":
				f.Kind, f.float = Number, typ == "Float"
			case typ == "Bool":
				f.Kind, f.Choices = Switch, []string{"true", "false"}
			case typ == "Array":
				f.Kind = List
			case slices.Contains(durations, f.Key) || slices.Contains(durations, key[len(key)-1]) && key[0] == "providers":
				f.Kind = Duration
			case f.Key == "orchestrator.provider":
				f.Kind, f.Choices = Choice, providers
			case choices[f.Key] != nil:
				f.Kind, f.Choices = Choice, choices[f.Key]
			}
			sect, last := strings.Join(k[:len(k)-1], "."), k[len(k)-1]
			if i, example := find(tmpl, sect, last); i >= 0 {
				v, rest, _ := split(tmpl[i])
				f.Help = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), "#"))
				if !example {
					f.Default = v
				}
			}
			if i, example := find(lines, strings.Join(key[:len(key)-1], "."), last); i >= 0 && !example {
				f.Value, _, _ = split(lines[i])
			}
			out = append(out, f)
		}
	}
	// One provider's keys together, then the next's.
	slices.SortStableFunc(out, func(a, b Field) int {
		pa, pb := strings.HasPrefix(a.Key, "providers."), strings.HasPrefix(b.Key, "providers.")
		if !pa || !pb {
			return 0
		}
		return strings.Compare(strings.Split(a.Key, ".")[1], strings.Split(b.Key, ".")[1])
	})
	return out
}

// Input is the field's value as the owner types it, for Set: the file's,
// else the default.
func (f Field) Input() string {
	v := f.Value
	if v == "" {
		v = f.Default
	}
	var got map[string]any
	if _, err := toml.Decode("v = "+v, &got); err != nil {
		return v
	}
	switch x := got["v"].(type) {
	case string:
		return x
	case []any:
		var items []string
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return v
			}
			items = append(items, s)
		}
		return strings.Join(items, ", ")
	}
	return v
}

// Set returns text with key set to input, typed as its field's kind. It
// changes the key's line, keeping its comment, or turns on its example, or
// adds the line, and the section if there is none. It refuses a value that
// would not load.
func Set(text, key, input string) (string, error) {
	f, err := lookup(text, key)
	if err != nil {
		return "", err
	}
	value, err := f.format(input)
	if err != nil {
		return "", fmt.Errorf("%s = %s: %w", key, input, err)
	}
	cut := strings.LastIndex(key, ".")
	sect, name := key[:cut], key[cut+1:]
	lines := strings.Split(text, "\n")
	i, _ := find(lines, sect, name)
	switch {
	case i >= 0:
		old, rest, ok := split(lines[i])
		if !ok {
			return "", fmt.Errorf("%s's value spans lines in the file: edit it by hand", key)
		}
		head := strings.Replace(lines[i][:len(lines[i])-len(old)-len(rest)], "#", "", 1) // an example's "#" goes; a setting has none before its value
		lines[i] = head + value + rest
	case header(lines, sect) >= 0:
		at := header(lines, sect)
		for j := at + 1; j < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[j]), "["); j++ {
			if strings.TrimSpace(lines[j]) != "" {
				at = j
			}
		}
		lines = slices.Insert(lines, at+1, name+" = "+value)
	default:
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		lines = append(lines, "", "["+sect+"]", name+" = "+value, "")
	}
	out := strings.Join(lines, "\n")
	if _, err := parse(out); err != nil {
		return "", fmt.Errorf("%s = %s: %w", key, input, err)
	}
	return out, nil
}

// Unset returns text with key's line turned back into an example, so the
// default holds again. An unset key leaves text as it is.
func Unset(text, key string) (string, error) {
	if _, err := lookup(text, key); err != nil {
		return "", err
	}
	cut := strings.LastIndex(key, ".")
	lines := strings.Split(text, "\n")
	i, example := find(lines, key[:cut], key[cut+1:])
	if i < 0 || example {
		return text, nil
	}
	indent := len(lines[i]) - len(strings.TrimLeft(lines[i], " \t"))
	lines[i] = lines[i][:indent] + "#" + lines[i][indent:]
	out := strings.Join(lines, "\n")
	if _, err := parse(out); err != nil {
		return "", fmt.Errorf("unset %s: %w", key, err)
	}
	return out, nil
}

func lookup(text, key string) (Field, error) {
	fs := Fields(text)
	if i := slices.IndexFunc(fs, func(f Field) bool { return f.Key == key }); i >= 0 {
		return fs[i], nil
	}
	if strings.HasPrefix(key, "providers.") { // a provider the file does not name yet
		parts := strings.SplitN(key, ".", 3)
		if len(parts) == 3 {
			if f, err := lookup(text, "providers.claude."+parts[2]); err == nil {
				f.Key = key
				return f, nil
			}
		}
	}
	return Field{}, fmt.Errorf("there is no key %s; the nearest known key is %s", key, nearest(strings.Split(key, ".")))
}

// format turns what the owner typed into a TOML value of the field's kind.
func (f Field) format(input string) (string, error) {
	input = strings.TrimSpace(input)
	quote := func(v any) string {
		var b strings.Builder
		_ = toml.NewEncoder(&b).Encode(map[string]any{"v": v})
		return strings.TrimSuffix(strings.TrimPrefix(b.String(), "v = "), "\n")
	}
	switch f.Kind {
	case Number:
		if f.float && !strings.ContainsAny(input, ".eE") {
			input += ".0"
		}
		return input, nil
	case Switch:
		if input != "true" && input != "false" {
			return "", fmt.Errorf("want true or false")
		}
		return input, nil
	case List:
		items := []string{}
		for item := range strings.SplitSeq(input, ",") {
			if item = strings.TrimSpace(item); item != "" {
				items = append(items, item)
			}
		}
		return quote(items), nil
	case Raw:
		if _, err := toml.Decode("v = "+input, &map[string]any{}); err == nil {
			return input, nil
		}
	case Choice:
		if !slices.Contains(f.Choices, input) {
			return "", fmt.Errorf("want one of %q", f.Choices)
		}
	}
	return quote(input), nil
}

var sectionLine = regexp.MustCompile(`^\s*\[\s*([^\]]+?)\s*\]\s*(#.*)?$`)

// header is the index of section's [header] line in lines, or -1.
func header(lines []string, section string) int {
	return slices.IndexFunc(lines, func(l string) bool {
		m := sectionLine.FindStringSubmatch(l)
		return m != nil && m[1] == section
	})
}

// find is the index of name's line in section: its setting, else its "#"
// example, which example says. It is -1 when there is neither.
func find(lines []string, section, name string) (int, bool) {
	at := header(lines, section)
	if at < 0 {
		return -1, false
	}
	key := regexp.MustCompile(`^\s*(#?)` + regexp.QuoteMeta(name) + `\s*=`)
	ex := -1
	for i := at + 1; i < len(lines) && !sectionLine.MatchString(lines[i]); i++ {
		if m := key.FindStringSubmatch(lines[i]); m != nil && m[1] == "" {
			return i, false
		} else if m != nil && ex < 0 {
			ex = i
		}
	}
	return ex, ex >= 0
}

// split cuts a key line into its value and what follows it (space and a
// comment). ok is false when the value goes on past the line.
func split(line string) (value, rest string, ok bool) {
	eq := strings.Index(line, "=")
	start := eq + 1
	for start < len(line) && (line[start] == ' ' || line[start] == '\t') {
		start++
	}
	s := line[start:]
	depth, quote := 0, byte(0)
	for end := 0; end < len(s); end++ {
		c := s[end]
		switch {
		case quote != 0 && c == '\\' && quote == '"':
			end++
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
		case c == '"' || c == '\'':
			quote = c
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth--
		case c == '#' && depth == 0:
			v := strings.TrimRight(s[:end], " \t")
			return v, s[len(v):], true
		}
	}
	if quote != 0 || depth > 0 || strings.HasPrefix(s, `"""`) || strings.HasPrefix(s, "'''") {
		return s, "", false
	}
	v := strings.TrimRight(s, " \t")
	return v, s[len(v):], true
}
