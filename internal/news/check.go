package news

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// A sample is what the tests read in place of the source: a few items with little text,
// so that the repository holds no copy of what a publisher wrote.
const (
	sampleItems = 5
	sampleText  = 200
)

var weightNames = []string{"nothing", "worth knowing", "serious", "critical"}

// Check tries one source for whoever adds or reviews it: it asks twice, shows what the
// bot would make of each item, and writes a sample beside the files. It is what
// go run ./cmd/source runs.
func Check(ctx context.Context, file string, w io.Writer) error {
	return check(ctx, file, w, 2*time.Second)
}

func check(ctx context.Context, file string, w io.Writer, pause time.Duration) error {
	folder := filepath.Dir(file)
	list, err := load(os.DirFS(folder))
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(s source) bool { return s.file+".toml" == filepath.Base(file) })
	if i < 0 {
		return fmt.Errorf("%s is not the file of a source", file)
	}
	f := newFeed(list[i])
	f.client.CheckRedirect = func(req *http.Request, _ []*http.Request) error {
		return fmt.Errorf("the address moved to %s: if that is the publisher's own, put it into url", req.URL)
	}
	look := func() ([]byte, []item, error) {
		body, _, _, err := f.fetch(ctx, "generic-client/1")
		if err == nil && body == nil {
			err = errors.New("the source sent nothing")
		}
		if err != nil || f.flag != nil {
			return body, nil, err
		}
		items, err := f.read(&f.source, body)
		return body, items, err
	}

	fmt.Fprintf(w, "%s: %s\n", f.name, f.url)
	body, items, err := look()
	if err != nil {
		return err
	}
	if f.flag != nil {
		closed, err := f.flag(body)
		if err != nil {
			return err
		}
		if closed == "" {
			closed = "nothing"
		}
		fmt.Fprintf(w, "Closed for Monero: %s.\n", closed)
	}
	// A channel may give several posts one title, such as a weekly one.
	ids := map[string][]string{}
	var bad error
	for _, it := range items {
		if bad == nil {
			bad = f.unfit(it)
		}
		title := it.title
		if title == "" {
			title, _, _ = strings.Cut(it.body, "\n")
		}
		at := "no time            "
		if !it.at.IsZero() {
			at = it.at.UTC().Format("2006-01-02 15:04:05")
		}
		about := f.about
		if it.about != "" {
			about = it.about
		}
		j := rate(about, it.title, it.body)
		fmt.Fprintf(w, "%s  %-19s %-13s %.100s\n", at, j.kind, weightNames[j.weight], title)
		ids[title] = append(ids[title], f.id(it.guid))
	}
	if bad != nil {
		return bad
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(pause):
	}
	_, again, err := look()
	if err != nil {
		return fmt.Errorf("the second look: %w", err)
	}
	same := 0
	for _, it := range again {
		title := it.title
		if title == "" {
			title, _, _ = strings.Cut(it.body, "\n")
		}
		if known, ok := ids[title]; ok {
			if !slices.Contains(known, f.id(it.guid)) {
				return fmt.Errorf("the ID of %q changed from one look to the next: the bot would take it for news each time", title)
			}
			same++
		}
	}
	if len(items) > 0 && same == 0 {
		return errors.New("the second look shows none of the items of the first one")
	}

	sample, err := cut(f.source, body)
	if err != nil {
		return err
	}
	out := filepath.Join(folder, "testdata", f.file+"."+f.ext)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(out, sample, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "The IDs stayed the same. Wrote %s (%d bytes).\n", out, len(sample))
	return nil
}

// unfit says what is wrong when the [json] of a source reads what the bot cannot use.
// Nothing else would show it: the source would look alive and never count.
func (s *source) unfit(it item) error {
	switch {
	case s.format != "json":
		return nil
	case it.at.Year() < 2015:
		return fmt.Errorf("an item reads as of %s: time must name a field in milliseconds or RFC 3339, not in seconds", it.at.UTC().Format("2006-01-02"))
	case s.paths.Link != "" && s.link(it.url) == "":
		return fmt.Errorf("link gives %q, which is not kept: it must be an https address of the publisher, so name another field or write a pattern such as https://www.example.com/a/{id}", it.url)
	}
	return nil
}

// cut makes a sample of an answer. It keeps the form of the answer, so that the tests
// read what the source really sends.
func cut(s source, body []byte) ([]byte, error) {
	switch s.format {
	case "feed", "releases":
		return cutFeed(body), nil
	case "telegram":
		return cutPosts(body, s.channel())
	}
	v, err := decodeJSON(body)
	if err != nil {
		return nil, err
	}
	switch s.format {
	case "json":
		var fields [][]string
		for _, p := range []string{s.paths.ID, s.paths.Title, s.paths.Text, s.paths.Link, s.paths.Time} {
			if strings.Contains(p, "://") {
				for _, in := range placeholder.FindAllString(p, -1) {
					fields = append(fields, keys(in[1:len(in)-1]))
				}
			} else if p != "" {
				fields = append(fields, keys(p))
			}
		}
		left := sampleItems
		v = cutList(v, keys(s.paths.Items), fields, &left)
	case "statuspage":
		v = cutIncidents(v)
	case "bitfinex-posts":
		rows, _ := v.([]any)
		rows = rows[:min(len(rows), sampleItems)]
		for _, r := range rows {
			if row, ok := r.([]any); ok {
				for i := range row {
					row[i] = cutValue(row[i])
				}
			}
		}
		v = rows
	case "bitfinex": // a list of every coin: Monero and a few others
		lists, _ := v.([]any)
		for i, l := range lists {
			rows, _ := l.([]any)
			var keep []any
			for _, r := range rows {
				if row, ok := r.([]any); ok && len(row) > 0 && (row[0] == "MONERO" || len(keep) < sampleItems-1) {
					keep = append(keep, row)
				}
			}
			lists[i] = keep
		}
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", " ")
	err = e.Encode(v)
	return b.Bytes(), err
}

func cutString(s string) string {
	if r := []rune(s); len(r) > sampleText {
		return string(r[:sampleText])
	}
	return s
}

func cutValue(v any) any {
	if s, ok := v.(string); ok {
		return cutString(s)
	}
	return v
}

// cutList keeps the way to the items, the first few of them, and of each the parts
// that are read.
func cutList(v any, path []string, fields [][]string, left *int) any {
	if len(path) == 0 {
		list, ok := v.([]any)
		if !ok {
			*left--
			return keepFields(v, fields)
		}
		keep := []any{}
		for _, e := range list[:min(len(list), *left)] {
			keep = append(keep, keepFields(e, fields))
		}
		*left -= len(keep)
		return keep
	}
	switch v := v.(type) {
	case map[string]any:
		return map[string]any{path[0]: cutList(v[path[0]], path[1:], fields, left)}
	case []any:
		for i := range v {
			if path[0] == "*" || path[0] == strconv.Itoa(i) {
				v[i] = cutList(v[i], path[1:], fields, left)
			}
		}
		return v
	}
	return v
}

func keepFields(v any, fields [][]string) any {
	out := map[string]any{}
	for _, f := range fields {
		from, to := v, out
		for i, k := range f {
			m, ok := from.(map[string]any)
			if !ok {
				break
			}
			if from, ok = m[k]; !ok {
				break
			}
			if i == len(f)-1 {
				to[k] = cutValue(from)
				break
			}
			next, ok := to[k].(map[string]any)
			if !ok {
				next = map[string]any{}
				to[k] = next
			}
			to = next
		}
	}
	return out
}

// cutIncidents keeps a few incidents, those about Monero first.
func cutIncidents(v any) any {
	page, _ := v.(map[string]any)
	all, _ := page["incidents"].([]any)
	names := re(`{xmr}`)
	about := func(in any) int {
		if b, err := json.Marshal(in); err == nil && names.Match(b) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(all, func(a, b any) int { return about(a) - about(b) })
	keep := []any{}
	for _, in := range all[:min(len(all), sampleItems)] {
		m, _ := in.(map[string]any)
		components, _ := m["components"].([]any)
		named := []any{}
		for _, c := range components {
			c, _ := c.(map[string]any)
			if n, _ := c["name"].(string); names.MatchString(n) || len(named) == 0 {
				named = append(named, map[string]any{"name": cutString(n)})
			}
		}
		updates, _ := m["incident_updates"].([]any)
		var bodies []any
		room := sampleText
		for _, u := range updates {
			u, _ := u.(map[string]any)
			b, _ := u["body"].(string)
			r := []rune(b)
			r = r[:min(len(r), room)]
			room -= len(r)
			bodies = append(bodies, map[string]any{"body": string(r)})
		}
		keep = append(keep, map[string]any{"id": m["id"], "name": m["name"], "created_at": m["created_at"], "components": named, "incident_updates": bodies})
	}
	return map[string]any{"incidents": keep}
}

var (
	entries = regexp.MustCompile(`(?s)<(?:item|entry)[ >].*?</(?:item|entry)>`)
	// long are the parts of an entry that carry its words.
	long = regexp.MustCompile(`(?s)(<(?:title|description|content:encoded|content|summary)(?:\s[^>]*[^/>])?>)(.*?)(</(?:title|description|content:encoded|content|summary)>)`)
)

// cutFeed keeps the first entries of a feed as they are written, with less text.
func cutFeed(body []byte) []byte {
	all := entries.FindAllIndex(body, -1)
	if len(all) == 0 {
		return body
	}
	var out bytes.Buffer
	out.Write(body[:all[0][0]])
	for _, at := range all[:min(len(all), sampleItems)] {
		out.Write(long.ReplaceAllFunc(body[at[0]:at[1]], func(part []byte) []byte {
			m := long.FindSubmatch(part)
			inner, cdata := bytes.CutPrefix(bytes.TrimSpace(m[2]), []byte("<![CDATA["))
			plain := string(bytes.TrimSuffix(inner, []byte("]]>")))
			if !cdata {
				plain = stdhtml.UnescapeString(plain)
			}
			plain = cutString(text(plain))
			var written bytes.Buffer
			if cdata {
				written.WriteString("<![CDATA[" + strings.ReplaceAll(plain, "]]>", "") + "]]>")
			} else {
				_ = xml.EscapeText(&written, []byte(plain)) // a buffer takes all
			}
			return slices.Concat(m[1], written.Bytes(), m[3])
		}))
		out.WriteByte('\n')
	}
	out.Write(bytes.TrimLeft(body[all[len(all)-1][1]:], " \t\r\n"))
	return out.Bytes()
}

// extras are parts of a post that the reader does not look at. Previews of links hold
// other people's words.
var extras = []string{"tgme_widget_message_link_preview", "tgme_widget_message_photo_wrap", "tgme_widget_message_reactions",
	"tgme_widget_message_video_player", "tgme_widget_message_grouped_wrap", "tgme_widget_message_user", "tgme_widget_message_bubble_tail"}

// cutPosts keeps the newest posts of a channel's page.
func cutPosts(body []byte, channel string) ([]byte, error) {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var posts []*html.Node
	for n := range doc.Descendants() {
		if name, _, _ := strings.Cut(attr(n, "data-post"), "/"); strings.EqualFold(name, channel) {
			posts = append(posts, n)
		}
	}
	var out bytes.Buffer
	out.WriteString("<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\"></head><body>\n")
	for _, p := range posts[max(0, len(posts)-sampleItems):] {
		trim(p)
		if err := html.Render(&out, p); err != nil {
			return nil, err
		}
		out.WriteByte('\n')
	}
	out.WriteString("</body></html>\n")
	return out.Bytes(), nil
}

func trim(post *html.Node) {
	var drop []*html.Node
	room := sampleText
	for n := range post.Descendants() {
		n.Attr = slices.DeleteFunc(n.Attr, func(a html.Attribute) bool { return a.Key == "style" })
		if slices.ContainsFunc(extras, func(c string) bool { return hasClass(n, c) }) {
			drop = append(drop, n)
		}
		if !hasClass(n, "js-message_text") {
			continue
		}
		for t := range n.Descendants() {
			t.Attr = slices.DeleteFunc(t.Attr, func(a html.Attribute) bool { return a.Key != "class" })
			if t.Type == html.TextNode {
				r := []rune(t.Data)
				r = r[:min(len(r), room)]
				room -= len(r)
				t.Data = string(r)
			}
		}
	}
	for _, n := range drop {
		if n.Parent != nil {
			n.Parent.RemoveChild(n)
		}
	}
}
