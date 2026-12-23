package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Settings files of harnesses are JSON, often with comments and trailing commas, and
// people write them by hand. So they are never decoded and written again: the
// editor below finds the place in the text and changes only those bytes.

// node is one value and where it stands in the text.
type node struct {
	start, end int
	open       byte // '{', '[' or 0 for a single value
	children   []child
	value      any // of a single value
}

// child is a member of an object, or an item of a list.
type child struct {
	key string
	at  int // where the key, or the item, begins
	val *node
}

// data is the value without its formatting, to compare two documents.
func (n *node) data() any {
	switch n.open {
	case '{':
		m := map[string]any{}
		for _, c := range n.children {
			m[c.key] = c.val.data()
		}
		return m
	case '[':
		l := []any{}
		for _, c := range n.children {
			l = append(l, c.val.data())
		}
		return l
	}
	return n.value
}

// find returns the member of an object, or nil. It refuses a key that is there
// twice, because it is unclear which one the harness reads.
func (n *node) find(key string) (*child, int, error) {
	if n.open != '{' {
		return nil, 0, fmt.Errorf("there is no object where %q belongs", key)
	}
	var found *child
	at := 0
	for i := range n.children {
		if n.children[i].key == key {
			if found != nil {
				return nil, 0, fmt.Errorf("%q is in the file twice", key)
			}
			found, at = &n.children[i], i
		}
	}
	return found, at, nil
}

// get walks down a path. It returns nil when something on the way is missing.
func (n *node) get(path ...string) (*node, error) {
	for _, key := range path {
		if n == nil {
			return nil, nil
		}
		c, _, err := n.find(key)
		if err != nil || c == nil {
			return nil, err
		}
		n = c.val
	}
	return n, nil
}

type parser struct {
	s     []byte
	i     int
	json5 bool // also unquoted keys and single quotes
	depth int
}

var errParse = errors.New("not valid JSON")

// skip passes space and comments.
func (p *parser) skip() error {
	for p.i < len(p.s) {
		rest := p.s[p.i:]
		switch {
		case rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\n' || rest[0] == '\r':
			p.i++
		case bytes.HasPrefix(rest, []byte("//")):
			n := bytes.IndexByte(rest, '\n')
			if n < 0 {
				n = len(rest)
			}
			p.i += n
		case bytes.HasPrefix(rest, []byte("/*")):
			n := bytes.Index(rest[2:], []byte("*/"))
			if n < 0 {
				return errParse
			}
			p.i += n + 4
		default:
			return nil
		}
	}
	return nil
}

func (p *parser) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (p *parser) quoted() (string, error) {
	q, start := p.peek(), p.i
	for p.i++; p.i < len(p.s); p.i++ {
		switch p.s[p.i] {
		case '\\':
			p.i++
		case '\n':
			return "", errParse
		case q:
			p.i++
			raw := p.s[start:p.i]
			if q == '\'' {
				body := strings.ReplaceAll(string(raw[1:len(raw)-1]), `\'`, `'`)
				return body, nil
			}
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return "", errParse
			}
			return s, nil
		}
	}
	return "", errParse
}

// word reads a bare token: a number, true, false, null or, in JSON5, a key.
func (p *parser) word() string {
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune(" \t\r\n,:{}[]\"'/", rune(p.s[p.i])) {
		p.i++
	}
	return string(p.s[start:p.i])
}

func (p *parser) str() (string, error) {
	if p.peek() == '"' || p.json5 && p.peek() == '\'' {
		return p.quoted()
	}
	return "", errParse
}

func (p *parser) parse() (*node, error) {
	if err := p.skip(); err != nil {
		return nil, err
	}
	n := &node{start: p.i}
	switch c := p.peek(); {
	case c == '{' || c == '[':
		if p.depth++; p.depth > 100 {
			return nil, errParse
		}
		n.open = c
		closing := byte('}')
		if c == '[' {
			closing = ']'
		}
		p.i++
		for {
			if err := p.skip(); err != nil {
				return nil, err
			}
			if p.peek() == closing {
				break
			}
			member := child{at: p.i}
			if c == '{' {
				var err error
				if p.json5 && p.peek() != '"' && p.peek() != '\'' {
					if member.key = p.word(); !identifier(member.key) {
						err = errParse
					}
				} else {
					member.key, err = p.str()
				}
				if err != nil {
					return nil, err
				}
				if err := p.skip(); err != nil {
					return nil, err
				}
				if p.peek() != ':' {
					return nil, errParse
				}
				p.i++
			}
			v, err := p.parse()
			if err != nil {
				return nil, err
			}
			member.val = v
			n.children = append(n.children, member)
			if err := p.skip(); err != nil {
				return nil, err
			}
			if p.peek() == ',' {
				p.i++
			} else if p.peek() != closing {
				return nil, errParse
			}
		}
		p.i++
		p.depth--
	case c == '"' || p.json5 && c == '\'':
		s, err := p.quoted()
		if err != nil {
			return nil, err
		}
		n.value = s
	default:
		switch w := p.word(); {
		case w == "true" || w == "false":
			n.value = w == "true"
		case w == "null":
		case w != "" && json.Valid([]byte(w)):
			n.value = json.Number(w)
		default:
			return nil, errParse
		}
	}
	n.end = p.i
	return n, nil
}

func identifier(s string) bool {
	for i, r := range s {
		if !(r == '_' || r == '$' || unicode.IsLetter(r) || i > 0 && unicode.IsDigit(r)) {
			return false
		}
	}
	return s != ""
}

var bom = []byte("\xef\xbb\xbf")

// jsonDoc is a JSON file being edited.
type jsonDoc struct {
	text  []byte
	json5 bool
	root  *node // nil while the file holds no value
}

func readJSON(text []byte, json5 bool) (*jsonDoc, error) {
	d := &jsonDoc{text: slices.Clone(text), json5: json5}
	return d, d.parse()
}

func (d *jsonDoc) parse() error {
	p := &parser{s: d.text, json5: d.json5}
	if bytes.HasPrefix(d.text, bom) {
		p.i = len(bom)
	}
	d.root = nil
	if err := p.skip(); err != nil {
		return err
	}
	if p.i == len(p.s) {
		return nil
	}
	root, err := p.parse()
	if err != nil {
		return err
	}
	if err := p.skip(); err != nil || p.i != len(p.s) || root.open != '{' {
		return errParse
	}
	d.root = root
	return nil
}

func (d *jsonDoc) get(path ...string) (*node, error) { return d.root.get(path...) }

// splice replaces a range of the text and reads the file again.
func (d *jsonDoc) splice(from, to int, with string) error {
	d.text = slices.Concat(d.text[:from], []byte(with), d.text[to:])
	return d.parse()
}

// lineIndent is the space at the start of the line that holds a position.
func (d *jsonDoc) lineIndent(at int) string {
	start := bytes.LastIndexByte(d.text[:at], '\n') + 1
	end := start
	for end < len(d.text) && (d.text[end] == ' ' || d.text[end] == '\t') {
		end++
	}
	return string(d.text[start:end])
}

// unit is one step of indentation as this file does it.
func (d *jsonDoc) unit() string {
	if d.root != nil && len(d.root.children) > 0 {
		if in := d.lineIndent(d.root.children[0].at); in != "" {
			return in
		}
	}
	return "  "
}

func (d *jsonDoc) eol() string {
	if bytes.Contains(d.text, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// object keeps the order of the keys that are written.
type object []field

type field struct {
	key   string
	value any // string, bool, int, []string or object
}

// quote writes a string as JSON does, which TOML and YAML read the same way.
func quote(s string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func list(l []string) string {
	q := make([]string, len(l))
	for i, s := range l {
		q[i] = quote(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

func (d *jsonDoc) render(v any, indent string) string {
	switch v := v.(type) {
	case string:
		return quote(v)
	case []string:
		return list(v)
	case bool:
		return strconv.FormatBool(v)
	case int:
		return strconv.Itoa(v)
	case object:
		if len(v) == 0 {
			return "{}"
		}
		inner := indent + d.unit()
		lines := make([]string, len(v))
		for i, f := range v {
			lines[i] = inner + quote(f.key) + ": " + d.render(f.value, inner)
		}
		return "{" + d.eol() + strings.Join(lines, ","+d.eol()) + d.eol() + indent + "}"
	}
	panic(fmt.Sprintf("cannot write %T", v))
}

// nextComma returns where the comma after a position is, or -1.
func (d *jsonDoc) nextComma(from int) int {
	p := &parser{s: d.text, i: from}
	_ = p.skip()
	if p.peek() == ',' {
		return p.i
	}
	return -1
}

// insert adds a member or an item at the end of a container. make writes it for the
// indentation that it gets.
func (d *jsonDoc) insert(n *node, make func(indent string) string) error {
	closing := n.end - 1
	outer := d.lineIndent(n.start)
	indent := outer + d.unit()
	// tail is where the last thing inside ends, comments included.
	tail := closing
	for tail > n.start+1 && bytes.IndexByte([]byte(" \t\r\n"), d.text[tail-1]) >= 0 {
		tail--
	}
	if len(n.children) == 0 {
		text := d.eol() + indent + make(indent)
		if tail == n.start+1 {
			return d.splice(tail, closing, text+d.eol()+outer)
		}
		if !bytes.ContainsRune(d.text[tail:closing], '\n') {
			text += d.eol() + outer
		}
		return d.splice(tail, tail, text)
	}
	last := n.children[len(n.children)-1]
	comma := d.nextComma(last.val.end)
	if !bytes.ContainsRune(d.text[n.start:n.end], '\n') && n.open == '[' || !bytes.ContainsRune(d.text[n.start:n.end], '\n') && len(d.text[n.start:n.end]) < 60 {
		if comma >= 0 {
			return d.splice(comma+1, comma+1, " "+make(indent)+",")
		}
		return d.splice(last.val.end, last.val.end, ", "+make(indent))
	}
	if d.text[bytes.LastIndexByte(d.text[:last.at], '\n')+1+len(d.lineIndent(last.at))] == d.text[last.at] {
		indent = d.lineIndent(last.at)
	}
	text := d.eol() + indent + make(indent)
	if comma >= 0 {
		text += ","
	} else {
		d.text = slices.Concat(d.text[:last.val.end], []byte(","), d.text[last.val.end:])
		tail++
	}
	if !bytes.ContainsRune(d.text[tail:], '\n') {
		text += d.eol() + outer
	}
	return d.splice(tail, tail, text)
}

// set gives a path a value, and makes the objects on the way.
func (d *jsonDoc) set(value any, path ...string) error {
	if d.root == nil {
		text := d.text
		if len(bytes.TrimSpace(bytes.TrimPrefix(text, bom))) > 0 && !bytes.HasSuffix(text, []byte("\n")) {
			text = append(text, d.eol()...)
		}
		d.text = append(text, d.render(object{}, "")+d.eol()...)
		if err := d.parse(); err != nil {
			return err
		}
	}
	n := d.root
	for i, key := range path {
		c, _, err := n.find(key)
		if err != nil {
			return err
		}
		if c == nil {
			v := value
			for j := len(path) - 1; j > i; j-- {
				v = object{{path[j], v}}
			}
			return d.insert(n, func(indent string) string { return quote(key) + ": " + d.render(v, indent) })
		}
		if i == len(path)-1 {
			if reflect.DeepEqual(c.val.data(), plain(value)) {
				return nil
			}
			return d.splice(c.val.start, c.val.end, d.render(value, d.lineIndent(c.at)))
		}
		n = c.val
	}
	return nil
}

// plain is a value as node.data returns it.
func plain(v any) any {
	switch v := v.(type) {
	case []string:
		l := []any{}
		for _, s := range v {
			l = append(l, s)
		}
		return l
	case int:
		return json.Number(strconv.Itoa(v))
	case object:
		m := map[string]any{}
		for _, f := range v {
			m[f.key] = plain(f.value)
		}
		return m
	}
	return v
}

// drop takes out the child i of a container, with its comma.
func (d *jsonDoc) drop(n *node, i int) error {
	c := n.children[i]
	from, to := c.at, c.val.end
	comma := d.nextComma(to)
	if comma >= 0 {
		to = comma + 1
	}
	// Take the line with it when nothing else stands there.
	rest := bytes.TrimLeft(d.text[to:], " \t")
	if len(rest) == 0 || rest[0] == '\n' || rest[0] == '\r' {
		for from > n.start+1 && bytes.IndexByte([]byte(" \t\r\n"), d.text[from-1]) >= 0 {
			from--
		}
	} else if comma >= 0 {
		to = len(d.text) - len(rest)
	}
	d.text = slices.Concat(d.text[:from], d.text[to:])
	if comma < 0 && i > 0 {
		if before := d.nextComma(n.children[i-1].val.end); before >= 0 {
			d.text = slices.Concat(d.text[:before], d.text[before+1:])
		}
	}
	if len(n.children) == 1 {
		end := n.start + 1
		for end < len(d.text) && bytes.IndexByte([]byte(" \t\r\n"), d.text[end]) >= 0 {
			end++
		}
		if end < len(d.text) && (d.text[end] == '}' || d.text[end] == ']') {
			return d.splice(n.start+1, end, "")
		}
	}
	return d.parse()
}

// remove takes out the member at a path. The objects above it go too when they are
// empty then and keep says that they were not there before.
func (d *jsonDoc) remove(keep func(path []string) bool, path ...string) error {
	for i := len(path); i > 0; i-- {
		parent, err := d.get(path[:i-1]...)
		if err != nil || parent == nil {
			return err
		}
		c, at, err := parent.find(path[i-1])
		if err != nil || c == nil {
			return err
		}
		if i < len(path) && (len(c.val.children) > 0 || keep(path[:i]) || !d.bare(c.val)) {
			return nil
		}
		if err := d.drop(parent, at); err != nil {
			return err
		}
	}
	return nil
}

// bare says that an empty container holds no comment either.
func (d *jsonDoc) bare(n *node) bool {
	return n.open != 0 && len(bytes.TrimSpace(d.text[n.start+1:n.end-1])) == 0
}

// without is the data of the file with the values at some paths taken out, and with
// them the containers that are empty then.
func without(n *node, paths [][]string) any {
	if n == nil {
		return map[string]any{}
	}
	data := n.data().(map[string]any)
	for _, p := range paths {
		prune(data, p)
	}
	return data
}

func prune(m map[string]any, path []string) {
	if len(path) == 1 {
		delete(m, path[0])
		return
	}
	if in, ok := m[path[0]].(map[string]any); ok {
		prune(in, path[1:])
		if len(in) == 0 {
			delete(m, path[0])
		}
	}
}
