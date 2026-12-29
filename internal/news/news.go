// Package news reads the sources that matter for Monero, Hyperliquid and Wagyu, and
// rates what they report with fixed rules.
//
// Everything a source says is data. Its tier comes from the source alone, its
// words can only match a row of the table in rules.go, and what the bot then does
// is decided in package bot.
package news

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/outside"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/sources"
)

// Options connect the reader to the bot.
type Options struct {
	Version string // for the User-Agent
	// Level returns the user's setting: off, guard, balanced or fast.
	Level func() string
	// Known says whether the bot has an item already.
	Known func(id string) bool
	// Out takes new items with their ratings.
	Out func(ctx context.Context, items []store.News) error
	// Silent hears that a source has not answered since a time, and gets the zero time
	// when it answers again.
	Silent func(ctx context.Context, source string, since time.Time) error
}

const (
	// maxBody is the largest answer that is read. A format may need more.
	maxBody  = 1 << 20
	maxItems = 100
	// maxBackoff is the longest wait for a source that answers with an error. When there
	// is no answer at all the connection is down, and nobody minds that we try again.
	maxBackoff  = time.Hour
	lostBackoff = 5 * time.Minute
	// silence is how long a source that has worked may fail before the user should know.
	silence = 30 * time.Minute
	// sameStory is how long a title stands for every other telling of it.
	sameStory = 24 * time.Hour
	// sameExit is how long an exchange's own notices about its delisting of Monero are one
	// story: it leaves once, whatever words it takes later.
	sameExit = 14 * 24 * time.Hour
)

// Run reads all sources until the context ends.
func Run(ctx context.Context, o Options) {
	list, err := load(sources.Files)
	if err != nil {
		// The tests read the same files, so a program that was built from tested ones has them.
		slog.Error("cannot read the list of news sources", "err", err)
		return
	}
	r := newReader(o)
	var all sync.WaitGroup
	for _, s := range list {
		all.Go(func() { r.follow(ctx, s) })
	}
	all.Wait()
}

// reader is what the sources share: what was told. Which publishers together are believed
// is decided by the bot.
type reader struct {
	o Options

	mu      sync.Mutex
	seen    map[string]time.Time // items dealt with, by ID
	stories []story
}

func newReader(o Options) *reader {
	return &reader{o: o, seen: map[string]time.Time{}}
}

// feed is what one source's goroutine remembers between polls.
type feed struct {
	source
	client         *http.Client
	etag, modified string
	closed         *bool // a state flag at the last look
	failures       int
	failingSince   time.Time
	worked, silent bool
}

// newFeed gives the source a client of its own, which asks only its publisher's hosts,
// also when an answer sends it elsewhere.
func newFeed(s source) *feed {
	f := &feed{source: s}
	f.client = outside.Client(15*time.Second, f.bare()...)
	f.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 || !f.owns(req.URL) {
			return errRedirect
		}
		return nil
	}
	return f
}

func (r *reader) follow(ctx context.Context, s source) {
	f := newFeed(s)
	// The sources must not all be asked at the same moment.
	wait := rand.N(10 * time.Second)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		was := f.silent
		if reads(r.o.Level(), f.tier) {
			err := r.poll(ctx, f)
			if ctx.Err() != nil {
				return
			}
			wait = f.after(err, time.Now())
			wait += rand.N(wait / 10)
		} else {
			f.closed = nil // what changes unseen is old when we look again
			f.failures, f.silent = 0, false
			wait = min(f.every, time.Minute)
		}
		if f.silent != was {
			var since time.Time
			if f.silent {
				since = f.failingSince
			}
			_ = r.o.Silent(ctx, f.name, since) // it fails only when the bot ends
		}
	}
}

func reads(setting string, tier int) bool {
	return setting != "off" && (setting != "guard" || tier != bot.Rumour)
}

// after notes how a poll went and says when the next one is due.
func (f *feed) after(err error, now time.Time) time.Duration {
	if err == nil {
		f.failures, f.worked, f.silent = 0, true, false
		return f.every
	}
	if f.failures++; f.failures == 1 {
		f.failingSince = now
	}
	slog.Debug("news source failed", "source", f.name, "err", err)
	if !f.silent && (!f.worked || now.Sub(f.failingSince) >= silence) {
		f.silent = true
		slog.Warn("a news source does not answer", "source", f.name, "since", f.failingSince, "err", err)
	}
	longest := lostBackoff
	var h httpError
	if errors.As(err, &h) {
		longest = maxBackoff
	}
	wait := max(f.every, min(f.every<<min(f.failures, 10), longest))
	if h.code == 403 || h.code == 429 {
		wait = max(wait, min(max(h.retry, 4*f.every), maxBackoff))
	}
	return wait
}

type httpError struct {
	code  int
	retry time.Duration
}

func (e httpError) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

func (r *reader) poll(ctx context.Context, f *feed) error {
	body, etag, modified, err := f.fetch(ctx, "WagyuBot/"+r.o.Version)
	if body == nil || err != nil {
		return err
	}
	items, err := f.items(body, time.Now())
	if err != nil {
		return err
	}
	if err := r.tell(ctx, f.source, items); err != nil {
		return err
	}
	// Only now: an answer that did not arrive at the bot must be read again.
	f.etag, f.modified = etag, modified
	return nil
}

// fetch asks the source. The body is nil when nothing has changed since the last time.
func (f *feed) fetch(ctx context.Context, agent string) (body []byte, etag, modified string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url, nil)
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("User-Agent", agent)
	if f.etag != "" {
		req.Header.Set("If-None-Match", f.etag)
	}
	if f.modified != "" {
		req.Header.Set("If-Modified-Since", f.modified)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil, "", "", nil
	}
	if resp.StatusCode != http.StatusOK {
		after, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return nil, "", "", httpError{resp.StatusCode, time.Duration(after) * time.Second}
	}
	if body, err = io.ReadAll(io.LimitReader(resp.Body, int64(f.most)+1)); err != nil {
		return nil, "", "", err
	}
	if len(body) > f.most {
		return nil, "", "", fmt.Errorf("the answer is larger than %d MB", f.most>>20)
	}
	return body, resp.Header.Get("ETag"), resp.Header.Get("Last-Modified"), nil
}

// items reads an answer. A state flag becomes an item when it turns bad.
func (f *feed) items(body []byte, now time.Time) ([]item, error) {
	if f.flag == nil {
		return f.read(&f.source, body)
	}
	what, err := f.flag(body)
	if err != nil {
		return nil, err
	}
	closed, before := what != "", f.closed
	f.closed = &closed
	if before == nil || *before || !closed {
		return nil, nil
	}
	return []item{{
		guid:  now.UTC().Format(time.DateOnly),
		title: fmt.Sprintf("%s has closed Monero %s.", f.name, what),
		at:    now,
		kind:  deposits, weight: bot.Serious,
	}}, nil
}

// item is one thing a source reports, in plain text.
type item struct {
	guid  string // the source's own name for it
	title string // empty for a post that has none
	body  string // its first lines
	url   string
	at    time.Time // zero when the source does not say
	about string    // whom the text speaks of when the reader knows better than the source
	// kind and weight are set for what the program knows without reading words.
	kind   string
	weight int
}

// tell rates the items and hands those that are new to the bot.
func (r *reader) tell(ctx context.Context, s source, items []item) error {
	// The newest hundred, and of those the oldest first, so that of two
	// tellings the earlier one is kept.
	slices.SortStableFunc(items, func(a, b item) int { return b.at.Compare(a.at) })
	items = items[:min(len(items), maxItems)]
	slices.Reverse(items)

	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for id, t := range r.seen {
		if now.Sub(t) > 30*sameStory {
			delete(r.seen, id) // Known still has it
		}
	}
	r.stories = slices.DeleteFunc(r.stories, func(old story) bool { return now.After(old.until) })
	stories := r.stories
	var out []store.News
	var done []string
	for _, it := range items {
		n, ok := s.news(it, now)
		if !ok {
			continue
		}
		if _, ok := r.seen[n.ID]; ok {
			r.seen[n.ID] = now // still on the page
			continue
		}
		done = append(done, n.ID)
		// What we know from the program and not from words is never a retelling.
		retold := false
		if it.kind == "" {
			retold, stories = tellAgain(stories, storyOf(n, now))
		}
		if !retold && !r.o.Known(n.ID) {
			out = append(out, n)
		}
	}
	if len(out) > 0 {
		if err := r.o.Out(ctx, out); err != nil {
			return err
		}
	}
	for _, id := range done {
		r.seen[id] = now
	}
	r.stories = stories
	return nil
}

// news rates an item. It reports false for what has nothing to do with the bot.
func (s source) news(it item, now time.Time) (store.News, bool) {
	title, body := core.Plain(it.title, 1000), it.body
	about := s.about
	if it.about != "" {
		about = it.about
	}
	j := judgement{kind: it.kind, weight: it.weight}
	if j.kind == "" {
		j = rate(about, title, body)
	}
	heading := title
	if heading == "" {
		heading = body
	}
	// Rumours that report no event are not worth keeping: there are hundreds.
	if j.weight == bot.Noise && (s.tier == bot.Rumour || !subject.MatchString(about+" "+heading)) {
		return store.News{}, false
	}
	if title == "" {
		if title = j.line; title == "" {
			title, _, _ = strings.Cut(body, "\n")
		}
	}
	n := store.News{
		ID: s.id(it.guid), Source: s.name, Publisher: s.publisher, Tier: s.tier,
		Title: core.Plain(title, 200), URL: s.link(it.url), Kind: j.kind, Weight: j.weight,
		Undated: it.at.IsZero(),
		Removal: s.removals && !it.at.IsZero() && j.kind == delisting && j.weight == bot.Critical && removal(title),
	}
	// A report without a time keeps none: the bot shows when it first saw it.
	if !n.Undated {
		n.Time = s.published(it.at).UnixMilli()
	}
	// A post without a title is all text. Its Words come from that text and not from the
	// title that was chosen for it, so that a text which starts with another's title is known.
	own, lines := core.Plain(it.title, 1000), sentences(it.body)
	if own != "" {
		n.Words = textOf(own)
		lines = append([]string{own}, lines[:min(len(lines), leadSentences)]...)
	} else {
		lines = lines[:min(len(lines), postSentences)]
		n.Words = textOf(strings.Join(lines, "\n"))
	}
	n.Cites = s.cites(lines)
	if j.kind == delisting {
		n.Venue = venueOf(s.about, n.Title, j.line)
	}
	return n, true
}

// id names an item in the bot and its file. It comes from the source's name, so a source
// that is renamed would report everything it shows once more.
func (s *source) id(guid string) string {
	sum := sha256.Sum256([]byte(guid))
	return fmt.Sprintf("%s:%x", s.prefix(), sum[:6])
}

// prefix is what the IDs of a source begin with. No two sources may share it, or one
// could take the other's item for its own.
func (s *source) prefix() string { return strings.ReplaceAll(strings.ToLower(s.name), " ", "-") }

// published is the time an item counts from. One that a search for rumours has clearly
// rounded counts from the start of the day, so that it does not look new. The bot judges a
// time in the future by its own clock.
func (s source) published(at time.Time) time.Time {
	if s.tier == bot.Rumour && at.Minute() == 0 && at.Second() == 0 && (at.UTC().Hour() == 7 || at.UTC().Hour() == 8) {
		return at.UTC().Truncate(24 * time.Hour)
	}
	return at
}

// cites names the publisher of the press whose story a text tells, or "": the first that it
// names. Whoever a story is about, such as an exchange, is not where a paper has it from.
func (s *source) cites(lines []string) string {
	for _, l := range lines {
		l = flag.ReplaceAllString(l, "")
		first, who := len(l), ""
		for _, p := range s.press {
			if at := p.by.FindStringIndex(l); at != nil && at[0] < first && p.name != s.publisher {
				first, who = at[0], p.name
			}
		}
		if who != "" {
			return who
		}
	}
	return ""
}

// flag is what a channel puts in front of a headline that it passes on, like "BREAKING:".
var flag = regexp.MustCompile(`(?i)^[^\pL\pN]*(?:(?:breaking(?: news)?|just in|news?|update|flash|urgent|alert|exclusive|developing)\b[^\pL\pN]*)+`)

// textOf makes the words by which two reports are known to carry one text, whatever
// kind of source brings it: the words of each sentence, one sentence a line, without case,
// punctuation and what a channel adds to a headline, and with one name for Monero.
func textOf(text string) string {
	var out []string
	for _, s := range sentences(text) {
		words := strings.FieldsFunc(strings.ToLower(flag.ReplaceAllString(s, "")), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		for i, w := range words {
			if w == "xmr" {
				words[i] = "monero"
			}
		}
		// "Monero $XMR" names it twice.
		words = slices.CompactFunc(words, func(a, b string) bool { return a == "monero" && b == a })
		if len(words) > 0 {
			out = append(out, strings.Join(words, " "))
		}
	}
	return strings.Join(out, "\n")
}

// venueOf is the exchange of a delisting: a source of an exchange speaks of its own, and
// others name it. It is "" when none is named.
func venueOf(texts ...string) string {
	for _, t := range texts {
		// First without the exchanges that are only named to compare with. A title that
		// names no other, as "drops after Binance delisting", means that one.
		for _, v := range venue.FindAllString(compared.ReplaceAllString(t, "")+"; "+t, -1) {
			if v = strings.ToLower(v); !strings.Contains(v, "exchange") {
				return strings.Replace(v, "huobi", "htx", 1)
			}
		}
	}
	return ""
}

var (
	venue = re(`{top}`)
	// A list ends with "and": the comma before "KuCoin to delist" is not part of one.
	compared = re(`\b(?:after|like|following) {top}(?:(?:, {top})* (?:and|&) {top})?`)
)

// story is what is kept of a title, to know it again.
type story struct {
	publisher string
	words     []string
	venue     string // the exchange whose own delisting it is, or ""
	event     bool   // the rules found one in it
	weight    int
	until     time.Time
}

func storyOf(n store.News, now time.Time) story {
	st := story{publisher: n.Publisher, words: wordsOf(n.Title), event: n.Kind != "", weight: n.Weight, until: now.Add(sameStory)}
	// Only the exchange's: a paper that wrote early or took over the exchange's words
	// must still be heard with its own, or it could confirm nothing.
	if n.Tier == bot.Official && n.Venue != "" && n.Weight > bot.Noise {
		st.venue, st.until = n.Venue, now.Add(sameExit)
	}
	return st
}

// tellAgain says whether a publisher told a story already. A graver report is news
// again. A headline that reports no event is dropped also when another publisher told it.
func tellAgain(stories []story, s story) (bool, []story) {
	for i, old := range stories {
		if old.publisher != s.publisher && s.event {
			continue
		}
		if s.venue != "" && s.venue == old.venue || alike(old.words, s.words) {
			if s.weight <= old.weight {
				return true, stories
			}
			stories = slices.Clone(stories)
			stories[i].weight = s.weight
			return false, stories
		}
	}
	return false, append(stories, s)
}

// alike is true when most words of two titles are the same.
func alike(a, b []string) bool {
	common := 0
	for _, w := range a {
		if _, ok := slices.BinarySearch(b, w); ok {
			common++
		}
	}
	all := len(a) + len(b) - common
	return all > 0 && float64(common)/float64(all) >= 0.6
}

var (
	filler = map[string]bool{}
	same   = strings.NewReplacer("xmr", "monero", "delisting", "delist", "delists", "delist", "delisted", "delist", "withdrawals", "withdrawal", "deposits", "deposit")
)

func init() {
	for _, w := range strings.Fields("a an the to of for in on at as and or with its it is are be will says said announces announced announcement exchange privacy coin token crypto breaking news") {
		filler[w] = true
	}
}

// wordsOf returns the words that carry a title, sorted.
func wordsOf(title string) []string {
	// Google News puts the publisher after a dash.
	if i := strings.LastIndex(title, " - "); i > len(title)/2 {
		title = title[:i]
	}
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return r != '%' && (r < '0' || r > '9') && (r < 'a' || r > 'z')
	}) {
		if w = same.Replace(w); !filler[w] {
			out = append(out, w)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
