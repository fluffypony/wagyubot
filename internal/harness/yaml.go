package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Goose and Hermes keep their settings in YAML. The editor reads only as much of it
// as it needs to add a few lines under one key, and refuses a file that it does not
// follow: it never rewrites what is there.

var errYAML = errors.New("this YAML is laid out in a way that cannot be changed without breaking it; add the server by hand")

// yamlLine is one line with what matters about it.
type yamlLine struct {
	text   string // with the line break
	indent int
	empty  bool // blank or only a comment
	inside bool // goes on a quoted or bracketed value, or is part of a block of text
}

var blockText = regexp.MustCompile(`(^|:|-)\s+[|>][-+0-9]*\s*(#.*)?$`)

// yamlLines marks which lines belong to the structure and which to a value.
func yamlLines(text string) ([]yamlLine, error) {
	var out []yamlLine
	var quoteOpen byte
	depth, block, seen := 0, -1, false
	for _, raw := range strings.SplitAfter(text, "\n") {
		if raw == "" {
			continue
		}
		s := strings.TrimRight(raw, "\r\n")
		if len(out) == 0 {
			s = strings.TrimPrefix(s, string(bom))
		}
		trimmed := strings.TrimLeft(s, " ")
		l := yamlLine{text: raw, indent: len(s) - len(trimmed), empty: strings.TrimSpace(s) == "" || trimmed[0] == '#'}
		if block >= 0 && (strings.TrimSpace(s) == "" || l.indent > block) {
			l.inside, l.empty = true, false
			out = append(out, l)
			continue
		}
		block = -1
		if quoteOpen != 0 || depth > 0 {
			l.inside, l.empty = true, false
			if l.indent == 0 && strings.TrimSpace(s) != "" && s[0] != ']' && s[0] != '}' {
				return nil, errYAML
			}
		} else if !l.empty {
			switch {
			case strings.HasPrefix(trimmed, "\t"):
				return nil, errYAML
			case l.indent == 0 && (trimmed == "---" && seen || trimmed == "..." || strings.HasPrefix(trimmed, "%")):
				return nil, errYAML
			case l.indent == 0 && !seen && trimmed != "---" && strings.ContainsRune("{[-", rune(trimmed[0])):
				return nil, errYAML
			}
			seen = seen || trimmed != "---"
		}
		if !l.empty {
			start := !l.inside
			for i := 0; i < len(s); i++ {
				c := s[i]
				switch {
				case quoteOpen == '"' && c == '\\':
					i++
				case quoteOpen == '\'' && c == '\'' && i+1 < len(s) && s[i+1] == '\'':
					i++
				case quoteOpen != 0:
					if c == quoteOpen {
						quoteOpen = 0
					}
				case c == '#' && (i == 0 || s[i-1] == ' '):
					i = len(s)
				case (c == '"' || c == '\'') && opensValue(s[:i], depth, start):
					quoteOpen = c
				case (c == '[' || c == '{') && (depth > 0 || opensValue(s[:i], depth, start)):
					depth++
				case (c == ']' || c == '}') && depth > 0:
					depth--
				}
			}
			if quoteOpen == 0 && depth == 0 && blockText.MatchString(s) {
				block = l.indent
			}
		}
		out = append(out, l)
	}
	if quoteOpen != 0 || depth > 0 {
		return nil, errYAML
	}
	return out, nil
}

// opensValue says whether a quote or bracket here starts a value or a key, and is
// not just a letter of a plain one.
func opensValue(before string, depth int, lineStart bool) bool {
	t := strings.TrimRight(before, " ")
	if t == "" {
		return lineStart || depth > 0
	}
	spaced := len(t) < len(before)
	last := t[len(t)-1]
	return depth > 0 && (last == '[' || last == '{' || last == ',' || last == ':') ||
		spaced && (last == ':' || last == '?' || last == '-' && strings.TrimSpace(t[:len(t)-1]) == "")
}

var keyLine = regexp.MustCompile(`^(?:"([^"]*)"|'([^']*)'|([^\s#'"][^:#]*?)) *:(?:[ \t]+(.*?))?[ \t]*$`)

// key reads "name: value" at the given indentation. A comment is not part of the value.
func (l yamlLine) key(indent int) (name, value string, ok bool) {
	if l.empty || l.inside || l.indent != indent {
		return "", "", false
	}
	m := keyLine.FindStringSubmatch(strings.TrimRight(l.text[indent:], "\r\n"))
	if m == nil {
		return "", "", false
	}
	value = m[4]
	if strings.HasPrefix(value, "#") {
		value = ""
	} else if i := strings.Index(value, " #"); i >= 0 && !strings.ContainsAny(value, `"'`) {
		value = strings.TrimSpace(value[:i])
	}
	return m[1] + m[2] + m[3], value, true
}

// span is the lines of one key and everything below it: from, to.
func span(lines []yamlLine, from int) int {
	to := from + 1
	for i := from + 1; i < len(lines); i++ {
		l := lines[i]
		if l.empty {
			continue
		}
		// A list may stand at the same depth as its key.
		same := l.indent == lines[from].indent && strings.HasPrefix(strings.TrimLeft(l.text, " "), "- ")
		if !l.inside && l.indent <= lines[from].indent && !same {
			break
		}
		to = i + 1
	}
	return to
}

// find looks for a key among the lines of one depth and refuses a second one.
func find(lines []yamlLine, from, to, indent int, name string) (int, string, error) {
	at, value := -1, ""
	for i := from; i < to; i++ {
		if k, v, ok := lines[i].key(indent); ok && k == name {
			if at >= 0 {
				return 0, "", errYAML
			}
			at, value = i, v
		}
	}
	return at, value, nil
}

// yamlServer finds top: / name: in a file.
type yamlServer struct {
	lines       []yamlLine
	top, end    int // the top key and where its block ends; top is -1 without it
	value       string
	indent      int // of the servers
	server, out int // the server's lines; server is -1 without it
}

func readYAML(text []byte, path []string) (*yamlServer, error) {
	lines, err := yamlLines(string(text))
	if err != nil {
		return nil, err
	}
	y := &yamlServer{lines: lines, server: -1, indent: 2}
	if y.top, y.value, err = find(lines, 0, len(lines), 0, path[0]); err != nil || y.top < 0 {
		return y, err
	}
	y.end = span(lines, y.top)
	switch y.value {
	case "":
	case "{}", "null", "~":
		if y.end != y.top+1 {
			return nil, errYAML
		}
	default:
		return nil, errYAML
	}
	first := slices.IndexFunc(lines[y.top+1:y.end], func(l yamlLine) bool { return !l.empty })
	if first >= 0 {
		l := lines[y.top+1+first]
		y.indent = l.indent
		if l.indent == 0 || strings.HasPrefix(strings.TrimLeft(l.text, " "), "- ") {
			return nil, errYAML
		}
		for _, l := range lines[y.top+1 : y.end] {
			if !l.empty && !l.inside && l.indent < y.indent {
				return nil, errYAML
			}
		}
	}
	var value string
	if y.server, value, err = find(lines, y.top+1, y.end, y.indent, path[1]); err != nil {
		return nil, err
	}
	if y.server >= 0 {
		if value != "" {
			return nil, errYAML
		}
		y.out = span(lines, y.server)
	}
	return y, nil
}

// values reads the settings of the server.
func (y *yamlServer) values() map[string]any {
	m := map[string]any{}
	if y.server < 0 {
		return m
	}
	depth := 0
	for i := y.server + 1; i < y.out; i++ {
		if l := y.lines[i]; !l.empty && depth == 0 {
			depth = l.indent
		}
		name, value, ok := y.lines[i].key(depth)
		if !ok {
			continue
		}
		if value != "" {
			m[name] = scalar(value)
			continue
		}
		items := []any{}
		for _, l := range y.lines[i+1 : span(y.lines, i)] {
			if t := strings.TrimSpace(l.text); strings.HasPrefix(t, "- ") {
				items = append(items, scalar(strings.TrimSpace(t[2:])))
			}
		}
		m[name] = items
	}
	return m
}

func scalar(s string) any {
	switch {
	case strings.HasPrefix(s, "["):
		var l []any
		if json.Unmarshal([]byte(s), &l) == nil {
			return l
		}
		l = []any{}
		for _, x := range strings.Split(strings.Trim(s, "[]"), ",") {
			if x = strings.TrimSpace(x); x != "" {
				l = append(l, scalar(x))
			}
		}
		return l
	case strings.HasPrefix(s, `"`):
		var v string
		if json.Unmarshal([]byte(s), &v) == nil {
			return v
		}
	case strings.HasPrefix(s, "'") && len(s) > 1:
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	case s == "true" || s == "false":
		return s == "true"
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return s
}

func yamlValue(v any) string {
	switch v := v.(type) {
	case []string:
		return list(v)
	case string:
		return quote(v)
	}
	return fmt.Sprint(v)
}

func join(lines []yamlLine) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.text)
	}
	return b.String()
}

// splice puts text in place of the lines from..to.
func splice(lines []yamlLine, from, to int, text, eol string) []byte {
	head := join(lines[:from])
	if head != "" && !strings.HasSuffix(head, "\n") && text != "" {
		head += eol
	}
	return []byte(head + text + join(lines[to:]))
}

func putYAML(text []byte, t table) ([]byte, error) {
	eol := "\n"
	if strings.Contains(string(text), "\r\n") {
		eol = "\r\n"
	}
	y, err := readYAML(text, t.path)
	if err != nil {
		return nil, err
	}
	block := func(indent int, fields []field) string {
		pad := strings.Repeat(" ", indent)
		s := pad + t.path[1] + ":" + eol
		for _, f := range fields {
			s += pad + pad + f.key + ": " + yamlValue(f.value) + eol
		}
		return s
	}
	fields := append(slices.Clone(t.set), t.add...)
	switch {
	case y.top < 0:
		return splice(y.lines, len(y.lines), len(y.lines), t.path[0]+":"+eol+block(2, fields), eol), nil
	case y.value != "":
		line := y.lines[y.top].text
		i := strings.LastIndex(line, y.value)
		line = strings.TrimRight(line[:i], " ") + line[i+len(y.value):]
		if !strings.HasSuffix(line, "\n") {
			line += eol
		}
		return splice(y.lines, y.top, y.top+1, line+block(2, fields), eol), nil
	case y.server < 0:
		return splice(y.lines, y.end, y.end, block(y.indent, fields), eol), nil
	}
	have := y.values()
	same := true
	for _, f := range t.set {
		same = same && fmt.Sprint(have[f.key]) == fmt.Sprint(plainTOML(f.value))
	}
	if same {
		return text, nil
	}
	// Change the settings that differ and leave the others as they are.
	out := text
	for _, f := range t.set {
		y, err := readYAML(out, t.path)
		if err != nil {
			return nil, err
		}
		depth := 0
		for _, l := range y.lines[y.server+1 : y.out] {
			if !l.empty {
				depth = l.indent
				break
			}
		}
		if depth == 0 {
			depth = 2 * y.indent
		}
		line := strings.Repeat(" ", depth) + f.key + ": " + yamlValue(f.value) + eol
		at, _, err := find(y.lines, y.server+1, y.out, depth, f.key)
		if err != nil {
			return nil, err
		}
		if at < 0 {
			out = splice(y.lines, y.out, y.out, line, eol)
		} else {
			out = splice(y.lines, at, span(y.lines, at), line, eol)
		}
	}
	return out, nil
}

// dropYAML removes the server's lines. before is the file as it was before the bot
// first touched it, to give the key above it its old look back.
func dropYAML(text, before []byte, path []string) ([]byte, error) {
	y, err := readYAML(text, path)
	if err != nil || y.server < 0 {
		return text, err
	}
	rest := slices.Concat(y.lines[y.top+1:y.server], y.lines[y.out:y.end])
	if slices.ContainsFunc(rest, func(l yamlLine) bool { return !l.empty }) {
		return splice(y.lines, y.server, y.out, "", "\n"), nil
	}
	// The key above is empty now: as it was before, or gone.
	top := ""
	if before != nil {
		if old, err := readYAML(before, path); err == nil && old.top >= 0 {
			top = old.lines[old.top].text
		}
	}
	head := join(y.lines[:y.top]) + top + join(y.lines[y.top+1:y.server])
	return []byte(head + join(y.lines[y.out:])), nil
}
