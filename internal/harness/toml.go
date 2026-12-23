package harness

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Codex and Grok keep their settings in TOML, with the comments of their users.
// Libraries write such a file anew and lose them, so the editor works on the lines:
// it only ever touches the tables of the bot's own server.

// statement is one line of TOML, or more when a value goes over several.
type statement struct {
	start, end   int // with the line break
	header       []string
	key          []string
	value, after int // where the value begins and ends
}

var errTOML = errors.New("not valid TOML")

// statements splits a file that the TOML library has read without complaint.
func statements(s []byte) ([]statement, error) {
	var out []statement
	i := 0
	if bytes.HasPrefix(s, bom) {
		i = len(bom)
	}
	for i < len(s) {
		st := statement{start: i}
		i = blanks(s, i)
		switch {
		case i == len(s) || s[i] == '\n' || s[i] == '\r' || s[i] == '#':
		case s[i] == '[':
			array := i+1 < len(s) && s[i+1] == '['
			i++
			if array {
				i++
			}
			key, n, err := dotted(s, i)
			if err != nil {
				return nil, err
			}
			i = n
			if array {
				// A list of tables is never ours. The mark keeps it from matching.
				key = append([]string{"[["}, key...)
			}
			st.header = key
		default:
			key, n, err := dotted(s, i)
			if err != nil || n >= len(s) || s[n] != '=' {
				return nil, errTOML
			}
			st.key = key
			st.value = blanks(s, n+1)
			i = st.value
			depth := 0
		value:
			for i < len(s) {
				switch c := s[i]; c {
				case '"', '\'':
					n, err := skipString(s, i)
					if err != nil {
						return nil, err
					}
					i = n
					st.after = i
					continue
				case '[', '{':
					depth++
				case ']', '}':
					depth--
				case '#':
					if depth == 0 {
						break value
					}
					for i < len(s) && s[i] != '\n' {
						i++
					}
					continue
				case '\n':
					if depth == 0 {
						break value
					}
				}
				if c := s[i]; c != ' ' && c != '\t' && c != '\r' && c != '\n' {
					st.after = i + 1
				}
				i++
			}
		}
		if n := bytes.IndexByte(s[i:], '\n'); n >= 0 {
			i += n + 1
		} else {
			i = len(s)
		}
		st.end = i
		out = append(out, st)
	}
	return out, nil
}

func blanks(s []byte, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// skipString returns where the string that starts at i ends.
func skipString(s []byte, i int) (int, error) {
	q := s[i]
	mark := []byte{q}
	if bytes.HasPrefix(s[i:], []byte{q, q, q}) {
		mark = []byte{q, q, q}
	}
	for i += len(mark); i < len(s); i++ {
		switch {
		case q == '"' && s[i] == '\\':
			i++
		case bytes.HasPrefix(s[i:], mark):
			i += len(mark)
			// Up to two quotes may stand right before the closing three.
			for len(mark) == 3 && i < len(s) && s[i] == q {
				i++
			}
			return i, nil
		}
	}
	return 0, errTOML
}

// dotted reads a key such as mcp_servers."a b".tools and returns what follows it.
func dotted(s []byte, i int) ([]string, int, error) {
	var key []string
	for {
		i = blanks(s, i)
		if i >= len(s) {
			return nil, 0, errTOML
		}
		if s[i] == '"' || s[i] == '\'' {
			n, err := skipString(s, i)
			if err != nil {
				return nil, 0, err
			}
			var v struct{ K string }
			if _, err := toml.Decode("k = "+string(s[i:n]), &v); err != nil {
				return nil, 0, errTOML
			}
			key, i = append(key, v.K), n
		} else {
			start := i
			for i < len(s) && (s[i] == '_' || s[i] == '-' || s[i]|0x20 >= 'a' && s[i]|0x20 <= 'z' || s[i] >= '0' && s[i] <= '9') {
				i++
			}
			if i == start {
				return nil, 0, errTOML
			}
			key = append(key, string(s[start:i]))
		}
		i = blanks(s, i)
		if i >= len(s) || s[i] != '.' {
			return key, i, nil
		}
		i++
	}
}

// decodeTOML reads a file into plain maps.
func decodeTOML(text []byte) (map[string]any, error) {
	m := map[string]any{}
	_, err := toml.Decode(string(bytes.TrimPrefix(text, bom)), &m)
	return m, err
}

func lookup(m map[string]any, path []string) (any, bool) {
	var v any = m
	for _, k := range path {
		in, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = in[k]; !ok {
			return nil, false
		}
	}
	return v, true
}

func tomlValue(v any) string {
	switch v := v.(type) {
	case []string:
		return list(v)
	case string:
		return quote(v)
	}
	return fmt.Sprint(v)
}

// section is a table: the statement of its header and the one after its last key.
func section(st []statement, path []string) (from, to int, ok bool) {
	for i, s := range st {
		if !slices.Equal(s.header, path) {
			continue
		}
		to = i + 1
		for j := i + 1; j < len(st) && st[j].header == nil; j++ {
			if st[j].key != nil {
				to = j + 1
			}
		}
		return i, to, true
	}
	return 0, 0, false
}

func under(header, path []string) bool {
	return len(header) >= len(path) && slices.Equal(header[:len(path)], path)
}

// putTOML gives the tables of the bot's server their values.
func putTOML(text []byte, tables []table) ([]byte, error) {
	before, err := decodeTOML(text)
	if err != nil {
		return nil, err
	}
	server := tables[0].path
	_, existed := lookup(before, server)
	eol := "\n"
	if bytes.Contains(text, []byte("\r\n")) {
		eol = "\r\n"
	}
	out := slices.Clone(text)
	if err := extendable(out, server); err != nil {
		return nil, err
	}
	for _, t := range tables {
		st, err := statements(out)
		if err != nil {
			return nil, err
		}
		from, to, ok := section(st, t.path)
		if !ok {
			if _, defined := lookup(before, t.path); defined {
				return nil, fmt.Errorf("%s is not written as a table of its own; change it by hand", strings.Join(t.path, "."))
			}
			block := "[" + strings.Join(t.path, ".") + "]" + eol
			fields := t.set
			if !existed {
				fields = append(slices.Clone(fields), t.add...)
			}
			for _, f := range fields {
				block += f.key + " = " + tomlValue(f.value) + eol
			}
			// It goes behind what there is of the server already, else to the end.
			at := len(out)
			for i := range st {
				if under(st[i].header, server) {
					_, to, _ := section(st, st[i].header)
					at = st[to-1].end
				}
			}
			head := slices.Clone(out[:at])
			if len(head) > 0 && !bytes.HasSuffix(head, []byte("\n")) {
				head = append(head, eol...)
			}
			if len(head) > 0 && !bytes.HasSuffix(head, []byte(eol+eol)) {
				head = append(head, eol...)
			}
			out = slices.Concat(head, []byte(block), out[at:])
			continue
		}
		for _, f := range t.set {
			st, err := statements(out)
			if err != nil {
				return nil, err
			}
			from, to, _ = section(st, t.path)
			i := slices.IndexFunc(st[from:to], func(s statement) bool { return slices.Equal(s.key, []string{f.key}) })
			if i >= 0 {
				s := st[from+i]
				var old struct{ K any }
				if _, err := toml.Decode("k = "+string(out[s.value:s.after]), &old); err == nil && reflect.DeepEqual(old.K, plainTOML(f.value)) {
					continue
				}
				out = slices.Concat(out[:s.value], []byte(tomlValue(f.value)), out[s.after:])
				continue
			}
			line := f.key + " = " + tomlValue(f.value) + eol
			at := st[to-1].end
			if !bytes.HasSuffix(out[:at], []byte("\n")) {
				line = eol + line
			}
			out = slices.Concat(out[:at], []byte(line), out[at:])
		}
	}
	return out, unchanged(before, out, server)
}

// extendable checks that no table above the server is written inline. TOML does not
// let such a table get another one below it, though the library here does.
func extendable(text []byte, server []string) error {
	st, err := statements(text)
	if err != nil {
		return err
	}
	var header []string
	for _, s := range st {
		if s.header != nil {
			header = s.header
			continue
		}
		path := slices.Concat(header, s.key)
		if s.key != nil && len(path) < len(server) && under(server, path) && text[s.value] == '{' {
			return fmt.Errorf("%s is written in one line; write it as tables, or add the server by hand", strings.Join(path, "."))
		}
	}
	return nil
}

func plainTOML(v any) any {
	if l, ok := v.([]string); ok {
		out := []any{}
		for _, s := range l {
			out = append(out, s)
		}
		return out
	}
	return v
}

// unchanged checks that the new text says the same as the old one but for one table.
func unchanged(before map[string]any, after []byte, path []string) error {
	now, err := decodeTOML(after)
	if err != nil {
		return fmt.Errorf("the change would break the file: %w", err)
	}
	old := clone(before)
	prune(old, path)
	now = clone(now)
	prune(now, path)
	if !reflect.DeepEqual(old, now) {
		return errors.New("the change would alter other settings, so nothing was written")
	}
	return nil
}

// clone copies the maps, so that prune leaves the original alone.
func clone(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		if in, ok := v.(map[string]any); ok {
			v = clone(in)
		}
		out[k] = v
	}
	return out
}

// dropTOML removes the server's table and the tables below it.
func dropTOML(text []byte, server []string) ([]byte, error) {
	before, err := decodeTOML(text)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(text)
	for {
		st, err := statements(out)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(st, func(s statement) bool { return under(s.header, server) })
		if i < 0 {
			break
		}
		from, to, _ := section(st, st[i].header)
		start, end := st[from].start, st[to-1].end
		if from > 0 && len(bytes.TrimSpace(out[st[from-1].start:st[from-1].end])) == 0 {
			start = st[from-1].start
		}
		out = slices.Concat(out[:start], out[end:])
	}
	now, err := decodeTOML(out)
	if err != nil {
		return nil, fmt.Errorf("the change would break the file: %w", err)
	}
	if _, left := lookup(now, server); left {
		return nil, fmt.Errorf("%s is not written as a table of its own; remove it by hand", strings.Join(server, "."))
	}
	return out, unchanged(before, out, server)
}
