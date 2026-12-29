package news

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/mmcdole/gofeed"
	"golang.org/x/net/html"
)

// A source is one place that reports. The files in the folder sources say which there
// are and whom to believe: nothing that a source sends changes that.
type source struct {
	file      string // its name in the folder, without .toml
	name      string
	publisher string // whose it is: one witness
	tier      int    // its publisher's voice
	every     time.Duration
	url       string
	about     string   // whom its texts speak of when they do not say
	hosts     []string // its publisher's
	press     []paper  // for a source of the press: all publishers of the press
	format    string
	ext       string // what a sample of it is written as
	most      int    // the largest answer that is read
	paths     paths  // for the format json
	// removals is set for an exchange's own notices, which say when a coin leaves it.
	removals bool
	read     func(s *source, body []byte) ([]item, error)
	// flag is for a machine-readable state. It returns what is closed, or "".
	flag func(body []byte) (string, error)
}

// A format says how an answer is read. Most sources need no code of their own: the
// last ones are for the few that do. Wagyu's bridge, notice and status page, and the
// wallets that hold the reserve, are watched by the engine's feeds, not here.
var formats = map[string]struct {
	ext  string
	most int // when maxBody is too little
	read func(s *source, body []byte) ([]item, error)
	flag func(body []byte) (string, error)
}{
	"feed":     {ext: "xml", read: feedItems},
	"telegram": {ext: "html", read: telegram},
	// Kraken's page lists 50 incidents. It was 780 kB on 2026-12-29, most of it one
	// incident that names every coin.
	"statuspage":     {ext: "json", most: 4 << 20, read: statuspage},
	"json":           {ext: "json", read: jsonItems},
	"releases":       {ext: "xml", read: releases},
	"bitfinex-posts": {ext: "json", read: bitfinexNotices},
	"htx":            {ext: "json", flag: htx},
	"bitfinex":       {ext: "json", flag: bitfinex},
	"kraken":         {ext: "json", flag: krakenAsset},
}

// feedItems reads RSS and Atom. Of a rumour's feed only the titles count: the lines
// under them are written by anybody.
func feedItems(s *source, body []byte) ([]item, error) {
	f, err := gofeed.NewParser().Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// None of these sources writes JSON: an answer like {} is no feed.
	if f.FeedType == "json" {
		return nil, errors.New("not RSS or Atom: the format may have changed")
	}
	out := make([]item, 0, len(f.Items))
	for _, e := range f.Items {
		if advertised(e) {
			continue
		}
		it := item{guid: e.GUID, title: oneLine(e.Title), url: e.Link}
		if it.guid == "" {
			it.guid = e.Link + e.Title
		}
		lead := e.Description
		if lead == "" {
			lead = e.Content
		}
		if s.tier != bot.Rumour {
			it.body = text(lead)
		}
		if t := e.PublishedParsed; t != nil {
			it.at = *t
		} else if t := e.UpdatedParsed; t != nil {
			it.at = *t
		}
		out = append(out, it)
	}
	return out, nil
}

// Paid text says what its buyer wants, so it is no report of the publisher's. These are
// the marks that feeds give it: a category, an author or a part of the address.
var (
	paid     = regexp.MustCompile(`(?i)^(?:sponsored(?: (?:content|post|article))?|advertorial|advertisement|advertising|press[ -]?releases?|paid (?:post|content)|partner content|chainwire|globenewswire|pr ?newswire|accesswire|business ?wire)$`)
	paidPath = regexp.MustCompile(`(?i)/(?:sponsored|advertorial|press-?releases?)(?:/|$)`)
)

func advertised(e *gofeed.Item) bool {
	marks := slices.Clone(e.Categories)
	for _, a := range e.Authors {
		marks = append(marks, a.Name)
	}
	u, err := url.Parse(e.Link)
	return err == nil && paidPath.MatchString(u.Path) ||
		slices.ContainsFunc(marks, func(m string) bool { return paid.MatchString(strings.TrimSpace(m)) })
}

// releases reads the releases of Monero's software. Their titles give a version and do
// not say what it is, so the reader does.
func releases(s *source, body []byte) ([]item, error) {
	items, err := feedItems(s, body)
	for i := range items {
		items[i].about = s.about + " release"
	}
	return items, err
}

// jsonItems reads a list out of an answer in JSON, by the paths that the source's file
// gives.
func jsonItems(s *source, body []byte) ([]item, error) {
	v, err := decodeJSON(body)
	if err != nil {
		return nil, err
	}
	var out []item
	for _, e := range elements(v, s.paths.Items) {
		field := func(path string) string { return scalar(walk(e, keys(path))) }
		it := item{guid: field(s.paths.ID), title: oneLine(field(s.paths.Title)), url: field(s.paths.Link), at: when(field(s.paths.Time))}
		if s.tier != bot.Rumour {
			it.body = text(field(s.paths.Text))
		}
		// A link is a path, or a pattern such as https://www.example.com/a/{id}.
		if strings.Contains(s.paths.Link, "://") {
			it.url = placeholder.ReplaceAllStringFunc(s.paths.Link, func(p string) string { return url.PathEscape(field(p[1 : len(p)-1])) })
		}
		if it.guid != "" && it.title != "" {
			out = append(out, it)
		}
	}
	return out, some(out)
}

var placeholder = regexp.MustCompile(`\{[^{}]+\}`)

// decodeJSON keeps numbers as they are written: a long id must stay exact.
func decodeJSON(body []byte) (v any, err error) {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	err = d.Decode(&v)
	return v, err
}

func keys(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(path, ".")
}

// walk follows a path of keys and numbers. A * stands for every element of a list.
func walk(v any, path []string) []any {
	if len(path) == 0 {
		return []any{v}
	}
	key, rest := path[0], path[1:]
	switch v := v.(type) {
	case map[string]any:
		if w, ok := v[key]; ok {
			return walk(w, rest)
		}
	case []any:
		if key == "*" {
			var out []any
			for _, e := range v {
				out = append(out, walk(e, rest)...)
			}
			return out
		}
		if i, err := strconv.Atoi(key); err == nil && i >= 0 && i < len(v) {
			return walk(v[i], rest)
		}
	}
	return nil
}

// elements are the items at a path: the elements of the lists that it leads to.
func elements(v any, path string) (out []any) {
	for _, found := range walk(v, keys(path)) {
		if list, ok := found.([]any); ok {
			out = append(out, list...)
		} else {
			out = append(out, found)
		}
	}
	return out
}

// scalar is the text or number that a path found, or "".
func scalar(found []any) string {
	if len(found) == 0 {
		return ""
	}
	switch v := found[0].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

// when reads a time in milliseconds or in RFC 3339.
func when(s string) time.Time {
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
		return millis(ms)
	}
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func oneLine(markup string) string { return strings.ReplaceAll(text(markup), "\n", " ") }

// bitfinexNotices reads the exchange's posts: lists of the number, the time, nothing, the
// title and the text.
func bitfinexNotices(_ *source, body []byte) ([]item, error) {
	var v [][]any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var out []item
	for _, p := range v {
		if len(p) < 5 {
			continue
		}
		id, _ := p[0].(float64)
		at, _ := p[1].(float64)
		title, _ := p[3].(string)
		post, _ := p[4].(string)
		if id == 0 || title == "" {
			continue
		}
		it := item{guid: strconv.Itoa(int(id)), title: oneLine(title), body: text(post), at: millis(int64(at)), url: "https://www.bitfinex.com/posts/" + strconv.Itoa(int(id))}
		// Its titles say that tokens go, but not which.
		for _, s := range sentences(it.body) {
			if gone.MatchString(s) {
				it.title += ". " + s
				break
			}
		}
		out = append(out, it)
	}
	return out, some(out)
}

var gone = regexp.MustCompile(`(?i)^the following (?:tokens?|assets?|coins?) (?:are to|will) be delisted: `)

func millis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// some makes an empty list an error where a source always has something: it then
// means that the source changed its format.
func some(items []item) error {
	if len(items) == 0 {
		return errors.New("nothing to read: the format may have changed")
	}
	return nil
}

// incident is one entry of a status page of Atlassian's kind.
type incident struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Created    time.Time `json:"created_at"`
	Components []struct {
		Name string `json:"name"`
	} `json:"components"`
	Updates []struct {
		Body string `json:"body"`
	} `json:"incident_updates"`
}

func incidents(body []byte) ([]incident, error) {
	var v struct {
		Incidents []incident `json:"incidents"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	if len(v.Incidents) == 0 {
		return nil, errors.New("no incidents at all: the format may have changed")
	}
	return v.Incidents, nil
}

// statuspage reads a status page. Only its incidents about Monero count.
func statuspage(s *source, body []byte) ([]item, error) {
	list, err := incidents(body)
	if err != nil {
		return nil, err
	}
	page, err := url.Parse(s.url)
	if err != nil {
		return nil, err
	}
	var out []item
	names := re(`{xmr}`)
	for _, in := range list {
		title, all := oneLine(in.Name), in.Name
		var updates []string
		for _, u := range in.Updates {
			updates = append(updates, text(u.Body))
		}
		slices.Reverse(updates) // the first report says what happened
		for _, c := range in.Components {
			all += " " + c.Name
		}
		all += " " + strings.Join(updates, " ")
		if !names.MatchString(all) {
			continue
		}
		if !names.MatchString(title) {
			title = "Monero: " + title
		}
		// The page's own short link is on another host.
		link := "https://" + page.Host + "/incidents/" + url.PathEscape(in.ID)
		out = append(out, item{guid: in.ID, title: title, body: strings.Join(updates, "\n"), url: link, at: in.Created})
	}
	return out, nil
}

// telegram reads the public page of a channel.
func telegram(s *source, body []byte) ([]item, error) {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var out []item
	for n := range doc.Descendants() {
		post := attr(n, "data-post")
		// Only the channel's own posts are its publisher's word.
		channel, number, _ := strings.Cut(post, "/")
		if _, err := strconv.Atoi(number); err != nil || !strings.EqualFold(channel, s.channel()) {
			continue
		}
		it := item{guid: post, url: "https://t.me/" + post}
		for c := range n.Descendants() {
			switch {
			case hasClass(c, "js-message_text"):
				var b bytes.Buffer
				if err := html.Render(&b, c); err != nil {
					return nil, err
				}
				it.body = text(b.String())
			case c.Data == "time" && attr(c, "datetime") != "":
				it.at, _ = time.Parse(time.RFC3339, attr(c, "datetime"))
			}
		}
		if it.body != "" {
			out = append(out, it)
		}
	}
	return out, some(out)
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	return slices.Contains(strings.Fields(attr(n, "class")), class)
}

func closedParts(deposit, withdraw bool) string {
	switch {
	case deposit && withdraw:
		return "deposits and withdrawals"
	case deposit:
		return "deposits"
	case withdraw:
		return "withdrawals"
	}
	return ""
}

func htx(body []byte) (string, error) {
	var v struct {
		Data []struct {
			Chains []struct {
				Deposit  string `json:"depositStatus"`
				Withdraw string `json:"withdrawStatus"`
			} `json:"chains"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", err
	}
	if len(v.Data) == 0 || len(v.Data[0].Chains) == 0 {
		return "", errors.New("no Monero in the answer")
	}
	c := v.Data[0].Chains[0]
	if c.Deposit == "" || c.Withdraw == "" {
		return "", errors.New("no deposit and withdrawal state in the answer")
	}
	return closedParts(c.Deposit != "allowed", c.Withdraw != "allowed"), nil
}

func bitfinex(body []byte) (string, error) {
	var v [][][]any
	if err := json.Unmarshal(body, &v); err != nil {
		return "", err
	}
	for _, list := range v {
		for _, row := range list {
			if len(row) > 2 && row[0] == "MONERO" {
				return closedParts(row[1] == 0.0, row[2] == 0.0), nil
			}
		}
	}
	return "", errors.New("no Monero in the answer")
}

func krakenAsset(body []byte) (string, error) {
	var v struct {
		Result map[string]struct {
			Status string `json:"status"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", err
	}
	switch status := v.Result["XXMR"].Status; status {
	case "":
		return "", errors.New("no Monero in the answer")
	case "enabled":
		return "", nil
	case "deposit_only":
		return "withdrawals", nil
	case "withdrawal_only":
		return "deposits", nil
	default:
		return "deposits and withdrawals", nil
	}
}
