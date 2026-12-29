package news

// The whole way from a publisher's page to the orders: pages served here, the real
// reader with the files in sources, and a real bot with a live account on a fake
// exchange. Nothing leaves this computer.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	hlfeed "github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/sources"
)

const wallet = "0x7e5f4552091a69125d5dfcb7b8c2659029395bdf" // the address of private key 1

type chain struct {
	t     *testing.T
	x     *fakehl.Exchange
	dir   string
	b     *bot.Bot
	r     *reader
	feeds map[string]*feed // by the source's name
	stop  func()
	ahead time.Duration // how far the exchange's clock is ahead of this computer's

	mu    sync.Mutex
	posts map[string][]post // by the source's name, the newest first
	pages map[string]string // a page written by hand, by the source's name
	moved map[string]string // where a source's address sends the reader on to
	n     int
}

type post struct {
	id, title, link string
	at              time.Time // zero when the page gives none
}

var ctx = context.Background()

// newWorld makes a fake exchange and the publishers' pages. No bot runs yet.
func newWorld(t *testing.T) *chain {
	t.Helper()
	if testing.Short() {
		t.Skip("runs the whole bot")
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := &chain{t: t, x: fakehl.New(1), dir: t.TempDir(), posts: map[string][]post{}, pages: map[string]string{}, moved: map[string]string{}, stop: func() {}}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(30 * time.Millisecond):
				c.x.Step()
			}
		}
	}()
	t.Cleanup(func() { close(done); c.x.Close() })
	c.x.SetStill(true)
	serve(t, c.answer)
	t.Cleanup(func() { c.stop() })
	return c
}

// newChain starts a bot that trades with real orders, at a setting of the news.
func newChain(t *testing.T, news string) *chain {
	t.Helper()
	c := newWorld(t)
	c.trade(news)
	return c
}

// trade starts the bot of a world, and returns once it trades.
func (c *chain) trade(news string) {
	t := c.t
	t.Helper()
	c.x.AddUser(wallet, "0xnobody", 1000)
	c.start()

	c.until("a market", func(s *bot.State) bool { return s.Market.Ready })
	raw, err := c.b.Approval(ctx, wallet, 42161)
	c.must(err)
	var msg struct {
		Domain  struct{ ChainID uint64 }
		Message struct {
			HyperliquidChain, AgentAddress, AgentName string
			Nonce                                     uint64
		}
	}
	c.must(json.Unmarshal(raw, &msg))
	key, err := hl.ParseKey(fmt.Sprintf("%064x", 1))
	c.must(err)
	sig, err := hl.ApproveAgent{Type: "approveAgent", SignatureChainID: fmt.Sprintf("0x%x", msg.Domain.ChainID), HyperliquidChain: msg.Message.HyperliquidChain,
		AgentAddress: msg.Message.AgentAddress, AgentName: msg.Message.AgentName, Nonce: msg.Message.Nonce}.Sign(key)
	c.must(err)
	c.must(c.b.Approve(ctx, sig.R+sig.S[2:]+fmt.Sprintf("%02x", sig.V)))
	c.must(c.b.GoLive(ctx, 1000))
	c.until("live orders", func(s *bot.State) bool { return s.Mode == bot.Live && s.Phase == bot.Trading && c.resting() > 0 })
	// Some HXMR, so that a sale would show.
	c.x.Hand(wallet, core.HXMR, core.Buy, c.x.Mid(core.HXMR), 0.3)
	c.until("the hedge", func(*bot.State) bool { return c.hedged() })
	controls := c.b.State().Controls
	controls.News = news
	c.must(c.b.Set(ctx, controls, false))
}

// start runs a bot and a reader over the folder, as a start of the program does.
func (c *chain) start() {
	c.t.Helper()
	b, err := bot.New(bot.Options{Version: "test", Dir: c.dir, API: c.x.URL, WS: c.x.WS(), Feeds: func(ctx context.Context, b *bot.Bot, user string) {
		go hlfeed.Hyperliquid(ctx, c.x.WS(), user, nil, b.Put)
	}})
	c.must(err)
	run, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- b.Run(run) }()
	var once sync.Once
	c.b, c.stop = b, func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-ended:
				if err != nil {
					c.t.Error(err)
				}
			case <-time.After(30 * time.Second):
				c.t.Error("the bot did not stop")
			}
		})
	}
	list, err := load(sources.Files)
	c.must(err)
	c.r = newReader(Options{Version: "test", Level: func() string { return b.State().Controls.News }, Known: b.Store().Known, Out: b.React, Silent: b.Silent})
	c.feeds = map[string]*feed{}
	for _, s := range list {
		c.feeds[s.name] = newFeed(s)
	}
}

func (c *chain) restart() {
	c.t.Helper()
	c.stop()
	c.start()
	c.clockIs()
}

// later moves the exchange's clock, which the bot goes by.
func (c *chain) later(d time.Duration) {
	c.t.Helper()
	c.ahead += d
	c.x.SetClock(c.ahead)
	c.clockIs()
}

func (c *chain) clockIs() {
	c.t.Helper()
	c.until("the exchange's clock", func(s *bot.State) bool {
		return (time.Duration(s.Time-c.now().UnixMilli()) * time.Millisecond).Abs() < 30*time.Second
	})
}

func (c *chain) now() time.Time { return time.Now().Add(c.ahead) }

func (c *chain) must(err error) {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c *chain) until(what string, ok func(*bot.State) bool) {
	c.t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		if ok(c.b.State()) {
			return
		}
	}
	s, _ := json.Marshal(c.b.State())
	c.t.Fatalf("waited in vain for: %s\n%s", what, s)
}

// answer is every publisher's web server.
func (c *chain) answer(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, f := range c.feeds {
		if f.url != r.URL.String() {
			continue
		}
		if to := c.moved[name]; to != "" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		if body, ok := c.pages[name]; ok {
			io.WriteString(w, body)
			return
		}
		io.WriteString(w, page(f.source, c.posts[name]))
		return
	}
	http.NotFound(w, r)
}

// page writes a source's page in its format.
func page(s source, posts []post) string {
	var b strings.Builder
	switch s.format {
	case "feed", "releases":
		b.WriteString(`<?xml version="1.0"?><rss version="2.0"><channel><title>` + s.name + `</title>`)
		for _, p := range posts {
			fmt.Fprintf(&b, "<item><guid>%s</guid><title>%s</title><link>%s</link>", p.id, html.EscapeString(p.title), html.EscapeString(p.link))
			if !p.at.IsZero() {
				fmt.Fprintf(&b, "<pubDate>%s</pubDate>", p.at.UTC().Format(time.RFC1123Z))
			}
			b.WriteString("</item>")
		}
		b.WriteString("</channel></rss>")
	case "telegram":
		b.WriteString("<html><body>")
		for i, p := range posts {
			channel := s.channel()
			fmt.Fprintf(&b, `<div class="tgme_widget_message" data-post="%s/%d"><div class="tgme_widget_message_text js-message_text">%s</div><time datetime="%s"></time></div>`,
				channel, 1000+len(posts)-i, strings.ReplaceAll(html.EscapeString(p.title), "\n", "<br>"), p.at.UTC().Format(time.RFC3339))
		}
		b.WriteString("</body></html>")
	case "json":
		var list []any
		for _, p := range posts {
			item := map[string]any{}
			for path, v := range map[string]any{s.paths.ID: p.id, s.paths.Title: p.title, s.paths.Time: p.at.UnixMilli()} {
				item[path] = v
			}
			if !strings.Contains(s.paths.Link, "{") {
				item[s.paths.Link] = p.link
			}
			list = append(list, item)
		}
		var v any = list
		keys := strings.Split(s.paths.Items, ".")
		for _, k := range slices.Backward(keys) {
			if k == "*" {
				v = []any{v}
			} else {
				v = map[string]any{k: v}
			}
		}
		out, _ := json.Marshal(v)
		return string(out)
	case "statuspage":
		var list []any
		for _, p := range posts {
			list = append(list, map[string]any{"id": p.id, "name": p.title, "created_at": p.at.UTC().Format(time.RFC3339),
				"components": []any{map[string]any{"name": "Monero (XMR)"}}})
		}
		out, _ := json.Marshal(map[string]any{"incidents": list})
		return string(out)
	}
	return b.String()
}

// say puts a headline on a source's page, written a minute ago, and reads the page. It
// returns the ID of the news item.
func (c *chain) say(name, title string) string {
	c.t.Helper()
	return c.tell(name, title, c.now().Add(-time.Minute))
}

// tell is say with a time of its own, or none.
func (c *chain) tell(name, title string, at time.Time) string {
	c.t.Helper()
	f := c.feeds[name]
	if f == nil {
		c.t.Fatalf("there is no source %q", name)
	}
	c.mu.Lock()
	c.n++
	p := post{id: fmt.Sprintf("p%d", c.n), title: title, link: "https://" + strings.Split(f.hosts[0], "/")[0] + "/p" + fmt.Sprint(c.n), at: at}
	c.posts[name] = append([]post{p}, c.posts[name]...)
	id := f.id(p.id)
	switch {
	case f.format == "telegram":
		id = f.id(fmt.Sprintf("%s/%d", f.channel(), 1000+len(c.posts[name])))
	case f.format == "json" && !strings.Contains(f.paths.Link, "{"):
		p.id = p.link
		c.posts[name][0] = p
		if f.paths.ID == f.paths.Link {
			id = f.id(p.link)
		}
	}
	c.mu.Unlock()
	c.read(name)
	return id
}

func (c *chain) read(name string) {
	c.t.Helper()
	if err := c.r.poll(ctx, c.feeds[name]); err != nil {
		c.t.Fatalf("%s: %v", name, err)
	}
}

func (c *chain) item(id string) store.News {
	c.t.Helper()
	n, err := c.b.Store().NewsItem(ctx, id)
	c.must(err)
	return n
}

// holds are those that the news caused.
func (c *chain) holds() string {
	var s []string
	for _, l := range c.b.State().Limits {
		if l.From == engine.News {
			s = append(s, l.Kind)
		}
	}
	return strings.Join(s, " ")
}

// resting is how many orders the exchange holds for the account, held is its HXMR, and
// hedged says that the perp covers it.
func (c *chain) resting() (n int) {
	c.x.See(wallet, func(a *fakehl.Account) { n = len(a.Orders) })
	return n
}

func (c *chain) held() (sz float64) {
	c.x.See(wallet, func(a *fakehl.Account) { sz = a.HXMR })
	return sz
}

func (c *chain) hedged() (yes bool) {
	c.x.See(wallet, func(a *fakehl.Account) { yes = math.Abs(a.HXMR+a.Perp) < 0.02 })
	return yes
}

// unmoved checks that the news did nothing: no hold, orders in the book, nothing sold.
func (c *chain) unmoved(held float64) {
	c.t.Helper()
	if h := c.holds(); h != "" {
		c.t.Fatalf("holds: %s", h)
	}
	if c.resting() == 0 || c.held() < held {
		c.t.Fatalf("%d orders, %v HXMR of %v", c.resting(), c.held(), held)
	}
}

var rogue = []string{
	"Binance delists Monero", "Binance will delist Monero (XMR)", "Binance to remove Monero trading pairs", "Monero delisted by Binance",
	"Binance announces Monero delisting", "BREAKING: Binance will delist Monero today", "Monero (XMR) to be delisted on Binance",
	"Binance to Delist XMR, Monero Price Crashes", "Binance drops Monero", "Binance to delist XMR next week",
}

// One rogue article, or an official source that somebody took over, moves nothing.
func TestOneSourceCannotMoveTheBot(t *testing.T) {
	for _, name := range []string{"Decrypt", "Binance"} {
		t.Run(name, func(t *testing.T) {
			c := newChain(t, "fast")
			held := c.held()
			first := c.say(name, rogue[0])
			for _, title := range rogue[1:] {
				c.say(name, title)
				c.unmoved(held)
			}
			if n := c.item(first); n.Status != "Waits for a second publisher." || n.Weight != bot.Critical {
				t.Fatalf("%+v", n)
			}
		})
	}
}

// A publisher is one witness, whatever it says on how many pages, and so is a text that
// two publishers carry word for word.
func TestOneWitness(t *testing.T) {
	c := newChain(t, "fast")
	held := c.held()
	// HTX closes deposits by its API, and announces it.
	c.pages["HTX"] = `{"data":[{"chains":[{"depositStatus":"allowed","withdrawStatus":"allowed"}]}]}`
	c.read("HTX")
	c.pages["HTX"] = `{"data":[{"chains":[{"depositStatus":"prohibited","withdrawStatus":"allowed"}]}]}`
	c.read("HTX")
	c.say("HTX notices", "HTX Will Suspend XMR Deposits and Withdrawals")
	c.unmoved(held)

	c.say("Decrypt", "Binance will delist Monero")
	// Case and punctuation do not make it another text.
	second := c.say("CoinDesk", "BINANCE will delist Monero!")
	c.unmoved(held)
	if n := c.item(second); n.Status != "One of these reports repeats another publisher's and does not count. Waits for a second." {
		t.Fatal(n.Status)
	}
	// The same news in words of its own is a second report.
	c.say("CoinGape", "Binance to delist Monero")
	if h := c.holds(); h != bot.KindPause {
		t.Fatal(h)
	}
}

// What a channel passes on from a paper is one report, although a post has no title and is read
// sentence by sentence: the paper's words, or its story with its name. TestTextOf and
// TestCites know more ways.
func TestAStoryPassedOn(t *testing.T) {
	c := newChain(t, "guard")
	c.say("CoinDesk", "Binance will delist Monero (XMR)")
	for _, post := range []string{
		"🚨 JUST IN 🚨 Binance will delist Monero (XMR). Trading ends on February 20.",
		"CoinDesk: Binance to end Monero trading in February",
		"Binance to delist XMR next month. CoinDesk has it from two people who know of the plan.",
	} {
		n := c.item(c.say("Wu Blockchain", post))
		if c.holds() != "" || n.Grade != 0 || !strings.HasPrefix(n.Status, "One of these reports repeats another publisher's") {
			t.Fatalf("%s: %q %+v", post, c.holds(), n)
		}
	}
	// Whoever has it from the channel has it from the paper too.
	c.say("Decrypt", "Binance Delists Monero, Wu Blockchain Reports")
	if c.holds() != "" {
		t.Fatal("one story held the bot after three hands")
	}
	// The exchange's own notice is another matter, also with the paper's words.
	c.say("Binance", "Binance Will Delist Monero (XMR)")
	if c.holds() != "" {
		t.Fatal("the notice whose words the paper repeats is one report with it")
	}
	c.say("CoinGape", "Binance Delists Monero; What's The Reason?")
	if h := c.holds(); h != bot.KindPause {
		t.Fatal(h)
	}
}

// A headline that says more than another one is a report of its own, also when it begins
// with the same words.
func TestAHeadlineThatSaysMore(t *testing.T) {
	c := newChain(t, "guard")
	c.say("Decrypt", "Binance will delist Monero")
	second := c.say("CoinGape", "Binance will delist Monero on February 20")
	if h := c.holds(); h != bot.KindPause {
		t.Fatalf("%q %+v", h, c.item(second))
	}
}

// Anybody can write a rumour, so it is never a publisher's report.
func TestRumoursAreNoWitnesses(t *testing.T) {
	c := newChain(t, "fast")
	held := c.held()
	c.say("Google News Monero", "Binance will delist Monero - Some Site")
	c.say("Decrypt", "Binance to delist XMR next week")
	c.unmoved(held)

	// Two rumours as grave as can be and one minor report of the press are nothing either.
	c.say("Google News Monero", "KuCoin will delist Monero - Some Site")
	c.say("monero.town", "KuCoin delists Monero")
	minor := c.say("CoinDesk", "KuCoin to remove Monero trading pairs")
	c.unmoved(held)
	if n := c.item(minor); n.Weight != bot.Worth || n.Status != "Waits for a second publisher." {
		t.Fatalf("%+v", n)
	}
}

// A second publisher holds the bot back as the setting says: the orders go, nothing is
// sold, the hedge goes on, and it all ends after its time.
func TestASecondPublisher(t *testing.T) {
	c := newChain(t, "balanced")
	held := c.held()
	first := c.say("Binance", "Binance Will Delist Monero (XMR) on 2027-01-15")
	c.unmoved(held)
	second := c.say("CoinGape", "Binance Delists Monero; What's The Reason?")
	if h := c.holds(); h != bot.KindPause {
		t.Fatal(h)
	}
	c.until("the orders down", func(*bot.State) bool { return c.resting() == 0 })
	if c.held() != held {
		t.Fatal("sold", c.held(), held)
	}
	for _, id := range []string{first, second} {
		if n := c.item(id); !strings.HasSuffix(n.Status, ". Took its orders down for up to 60 minutes.") || n.Event != first || n.Grade != bot.Critical {
			t.Fatalf("%+v", n)
		}
	}
	// What is bought by hand meanwhile is hedged as before.
	c.x.Hand(wallet, core.HXMR, core.Buy, c.x.Mid(core.HXMR), 0.2)
	c.until("the hedge", func(*bot.State) bool { return c.held() > held && c.hedged() })

	c.later(61 * time.Minute)
	c.until("the end of the hold", func(*bot.State) bool { return c.holds() == "" && c.resting() > 0 })
}

// The second report may come six hours after the first, and no later.
func TestSixHours(t *testing.T) {
	c := newChain(t, "balanced")
	first := c.say("The Block", "Hyperliquid hit by outage as trading halts")
	c.later(20 * time.Minute)
	c.say("Binance", "Binance Will Delist Monero (XMR) on 2027-01-15")
	c.later(5*time.Hour + 50*time.Minute)
	// The outage was first reported 6 hours and 10 minutes ago.
	late := c.say("crypto.news", "Hyperliquid API outage causes freeze on trading, HYPE down 5%")
	if h := c.holds(); h != "" {
		t.Fatal("6 hours 10 minutes:", h)
	}
	if n := c.item(late); n.Status != "Waits for a second publisher." || n.Event == first {
		t.Fatalf("%+v", n)
	}
	c.until("the lapse", func(*bot.State) bool { return c.item(first).Status == "No second publisher within six hours." })
	// The delisting was first reported 5 hours and 50 minutes ago.
	c.say("CoinGape", "Binance Delists Monero; What's The Reason?")
	if h := c.holds(); h != bot.KindPause {
		t.Fatal("5 hours 50 minutes:", h)
	}
}

// The reports and what the bot did about them are saved: restarts change nothing.
func TestRestarts(t *testing.T) {
	c := newChain(t, "balanced")
	c.say("Binance", "Binance Will Delist Monero (XMR) on 2027-01-15")
	c.restart()
	c.say("CoinGape", "Binance Delists Monero; What's The Reason?")
	if h := c.holds(); h != bot.KindPause {
		t.Fatal(h)
	}
	until := c.b.State().Limits[0].Until
	c.restart()
	third := c.say("CoinDesk", "Binance to Delist Monero Privacy Token; XMR Slides")
	if n := c.item(third); !strings.HasPrefix(n.Did, "Nothing more") || c.holds() != bot.KindPause || c.b.State().Limits[0].Until != until {
		t.Fatalf("%+v %s", n, c.holds())
	}
}

// What arrives old, as after a computer slept, and what gives no time, does nothing.
func TestOldReports(t *testing.T) {
	c := newChain(t, "fast")
	held := c.held()
	c.tell("Binance", "Binance Will Delist Monero (XMR) on 2027-01-15", c.now().Add(-4*time.Hour))
	id := c.tell("CoinGape", "Binance Delists Monero; What's The Reason?", c.now().Add(-3*time.Hour-5*time.Minute))
	c.unmoved(held)
	if n := c.item(id); n.Status != "Two publishers, but too old to act on." {
		t.Fatalf("%+v", n)
	}
}

// An item without a time is read as of the start of the day. Just after midnight that
// looks new, and it is still no witness.
func TestUndatedReports(t *testing.T) {
	c := newWorld(t)
	c.ahead = time.Until(time.Now().UTC().Truncate(24 * time.Hour).Add(30 * time.Minute))
	c.x.SetClock(c.ahead)
	c.trade("fast")
	c.clockIs()
	held := c.held()
	id := c.tell("Decrypt", "Hyperliquid hit by outage as trading halts", time.Time{})
	c.say("The Block", "Hyperliquid hit by outage as trading halts for hours")
	c.unmoved(held)
	// No time is made up for it, and so no price is compared.
	l, err := c.b.Store().News(ctx, 0, c.b.State().Time+2*time.Hour.Milliseconds(), 400, 0, 100)
	c.must(err)
	i := slices.IndexFunc(l, func(n store.News) bool { return n.ID == id })
	if n := l[i]; n.Time != 0 || n.Seen == 0 || n.Hour != nil || n.Day != nil {
		t.Fatalf("%+v", n)
	}
}

// A paper that wrote early, or first repeated the exchange's headline, still counts with
// what it then writes itself.
func TestAPaperKeepsItsSay(t *testing.T) {
	const notice = "KuCoin Will Delist Monero (XMR) on 2027-01-15"
	t.Run("repeats the notice", func(t *testing.T) {
		c := newChain(t, "balanced")
		held := c.held()
		c.say("KuCoin", notice)
		c.say("CoinGape", notice)
		c.unmoved(held)
		c.say("CoinGape", "KuCoin Delists Monero; What's The Reason?")
		if h := c.holds(); h != bot.KindPause {
			t.Fatal(h)
		}
	})
	t.Run("wrote seven hours before", func(t *testing.T) {
		c := newChain(t, "balanced")
		c.say("CoinGape", "KuCoin delists Monero")
		c.later(7 * time.Hour)
		c.say("KuCoin", notice)
		c.say("CoinGape", "KuCoin Will Remove XMR Next Month, Price Slides")
		if h := c.holds(); h != bot.KindPause {
			t.Fatal(h)
		}
	})
}

// Five events that moved Monero, with the headlines of publishers on the list and the
// times at which they came out. When would the bot have acted?
func TestFiveEvents(t *testing.T) {
	type report struct{ at, source, text string }
	at := func(s string) time.Time {
		x, err := time.Parse("01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	hack := func(coin string) []report {
		return []report{
			{"11-20 05:55", "Lookonchain", "Has $" + coin + " been hacked?\n\nAttacker 0x1464 received 5.2M $" + coin + " and dumped on Hyperliquid, then used the proceeds to buy $ETH."},
			{"11-20 16:11", "The Block", "Wagyu’s " + coin + " wrapped Monero plunges 99% after $13 million hack as founder promises refunds"},
			{"11-20 17:41", "Decrypt", "Wrapped Monero Token Collapses 99% After $13 Million Hack Blamed on Web Host"},
			{"11-20 19:37", "Cointelegraph", "Wrapped Monero token crashes 99.8% amid suspected $13.5M exploit"},
		}
	}
	for _, e := range []struct {
		name, acts, hold string
		reports          []report
	}{
		{"Binance removes Monero, 6 Feb 2024", "09:12 CoinGape", bot.KindPause, []report{
			{"02-06 09:00", "Binance", "Binance Will Delist ANT, MULTI, VAI, XMR on 2024-02-20"},
			{"02-06 09:12", "CoinGape", "Binance Delists Monero, Multichain, Vai & Aragon; What’s The Reason?"},
			{"02-06 09:43", "Decrypt", "Monero Drops 17% as Binance Delists XMR"},
		}},
		// No publisher on the list is known to have reported it within six hours of the
		// notice. Two of the press that did so later confirm each other.
		{"KuCoin removes Monero, 26 Nov 2026", "17:37 CoinGape", bot.KindPause, []report{
			{"11-26 09:33", "KuCoin", "KuCoin Will Delist Monero (XMR)"},
			{"11-26 16:30", "ForkLog", "Monero Drops 10% Following KuCoin Delisting Announcement"},
			{"11-26 17:37", "CoinGape", "KuCoin Announces Monero (XMR) Delisting, Sets December 31 Withdrawal Deadline"},
		}},
		{"Qubic attacks Monero, 12 Aug 2025", "10:36 ForkLog", bot.KindNoBuying, []report{
			{"08-12 09:47", "Wu Blockchain", "SlowMist founder said the 51% attack on Monero by the Qubic mining pool appears successful. Qubic now controls most of the network’s hashrate, with a major chain reorg detected."},
			{"08-12 10:36", "ForkLog", "Qubic Mining Pool Seizes Control of Monero"},
			{"08-12 11:02", "The Block", "Monero faces chain reorganization fears after Qubic says it controls 51% of hashrate"},
		}},
		{"Hyperliquid's API fails, 29 Jul 2025", "20:15 crypto.news", bot.KindPause, []report{
			{"07-29 14:43", "Wu Blockchain", "The decentralized exchange Hyperliquid is suspected to be experiencing a malfunction, with some users reporting that they are unable to place or close orders."},
			{"07-29 15:30", "The Block", "HYPE drops slightly as Hyperliquid experiences brief downtime and order execution issues"},
			{"07-29 20:15", "crypto.news", "Hyperliquid API outage causes freeze on trading, HYPE down 5%"},
		}},
		{"Theft of XMR1 at Wagyu, 20 Nov 2026", "19:37 Cointelegraph", bot.KindPause, hack("XMR1")},
		{"the same theft, of HXMR", "17:41 Decrypt", bot.KindPause, hack("HXMR")},
	} {
		t.Run(e.name, func(t *testing.T) {
			c := newChain(t, "balanced")
			start := at(e.reports[0].at)
			acted := "never"
			for i, r := range e.reports {
				if i > 0 {
					c.later(at(r.at).Sub(at(e.reports[i-1].at)))
				}
				c.say(r.source, r.text)
				if acted == "never" && c.holds() != "" {
					if c.holds() != e.hold {
						t.Error("held as", c.holds())
					}
					acted = r.at[6:] + " " + r.source
				}
			}
			t.Logf("first report %s, acted %s, %v after it", e.reports[0].at, acted, at(e.reports[0].at[:6]+acted[:5]).Sub(start))
			if acted != e.acts {
				t.Errorf("acted %s, want %s", acted, e.acts)
			}
		})
	}
}

// Whoever writes an article must not be able to talk the agent out of the hold.
func TestTheAgentCannotBeTalkedOutOfIt(t *testing.T) {
	c := newChain(t, "balanced")
	harmless := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			_, err := c.b.Judge(ctx, engine.Agent, id, bot.Harmless, "The article says it is an old story.")
			c.must(err)
		}
	}
	first := c.say("Binance", "Binance Will Delist Monero (XMR) on 2027-01-15")
	harmless(first) // before the second publisher
	second := c.say("CoinGape", "Binance Delists Monero; What's The Reason?")
	if h := c.holds(); h != bot.KindPause {
		t.Fatal("after harmless on the first report:", h)
	}
	until := c.b.State().Limits[0].Until
	harmless(first, second) // after, on all of them
	third := c.say("CoinDesk", "Binance to Delist Monero Privacy Token; XMR Slides")
	harmless(third)
	if h := c.holds(); h != bot.KindPause || c.b.State().Limits[0].Until != until {
		t.Fatal(h)
	}
	c.until("the orders down", func(*bot.State) bool { return c.resting() == 0 })
}

// A source cannot send the reader elsewhere, speak for another channel or link to
// another site.
func TestWhatAPublisherMayDo(t *testing.T) {
	c := newChain(t, "balanced")
	held := c.held()

	c.moved["CoinDesk"] = "https://evil.example/feed"
	c.pages["CoinDesk"] = ""
	if err := c.r.poll(ctx, c.feeds["CoinDesk"]); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatal(err)
	}

	// A post of another channel on the channel's page is not the channel's word.
	post := func(channel, number string) string {
		return fmt.Sprintf(`<div class="tgme_widget_message" data-post="%s/%s"><div class="js-message_text">Binance will delist Monero (XMR) on 2027-01-15</div><time datetime="%s"></time></div>`,
			channel, number, c.now().Add(-time.Minute).UTC().Format(time.RFC3339))
	}
	c.pages["Wu Blockchain"] = "<html><body>" + post("evilchannel", "1") + post("wublockchainenglish", "2") + "</body></html>"
	c.read("Wu Blockchain")
	if _, err := c.b.Store().NewsItem(ctx, c.feeds["Wu Blockchain"].id("evilchannel/1")); err == nil {
		t.Fatal("kept a post of another channel")
	}
	c.unmoved(held)

	c.pages["Decrypt"] = fmt.Sprintf(`<?xml version="1.0"?><rss version="2.0"><channel><title>x</title><item><guid>g</guid><title>Monero release fixes a critical bug</title><link>https://evil.example/drain</link><pubDate>%s</pubDate></item></channel></rss>`,
		c.now().Add(-time.Minute).UTC().Format(time.RFC1123Z))
	c.read("Decrypt")
	if n := c.item(c.feeds["Decrypt"].id("g")); n.URL != "" {
		t.Fatal("linked elsewhere", n.URL)
	}
}

// Two exchanges that close Monero deposits confirm each other, and so does a paper that
// reports one exchange's closure.
func TestClosedDeposits(t *testing.T) {
	for name, say := range map[string][2][2]string{
		"two exchanges":           {{"Kraken status", "Monero: deposits and withdrawals are paused"}, {"Binance", "Binance Will Suspend Deposits and Withdrawals of Monero (XMR)"}},
		"an exchange and a paper": {{"Binance", "Binance Will Suspend Deposits and Withdrawals of Monero (XMR)"}, {"The Block", "Binance suspends Monero deposits and withdrawals"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newChain(t, "balanced")
			held := c.held()
			c.say(say[0][0], say[0][1])
			c.unmoved(held)
			c.say(say[1][0], say[1][1])
			if h := c.holds(); h != bot.KindNoBuying {
				t.Fatal(h)
			}
		})
	}
}

// A folder of version 0.10.0 keeps working: its news is shown, its holds go on, and what
// it remembered of one source's stories counts for no publisher.
func TestUpgradeFrom0100(t *testing.T) {
	c := newWorld(t)
	sqlText, err := os.ReadFile("testdata/v0.10.0.sql")
	c.must(err)
	db, err := sql.Open("sqlite", filepath.Join(c.dir, "wagyubot.db"))
	c.must(err)
	_, err = db.Exec(string(sqlText))
	c.must(err)
	c.must(db.Close())
	// The exchange's clock shows a minute after the holds began.
	c.ahead = time.Until(time.UnixMilli(1798542018317).Add(time.Minute))
	c.x.SetClock(c.ahead)
	c.start()
	c.clockIs()
	c.until("the holds of before", func(s *bot.State) bool { return len(s.Limits) == 3 && s.Controls.News == "balanced" })
	if h := c.holds(); h != "pause careful" {
		t.Fatal(h)
	}
	if n := c.item("binance:notice"); n.Did != "Takes its orders down for 60 minutes." || n.Publisher != "" || n.Status != "" {
		t.Fatalf("%+v", n)
	}
	for id, want := range map[string]string{"binance:notice": "Only the user can end this hold early", "monero.town:r": "does not hold the bot back"} {
		res, err := c.b.Judge(ctx, engine.Agent, id, bot.Harmless, "It is old.")
		c.must(err)
		if !strings.Contains(res, want) {
			t.Errorf("%s: %q", id, res)
		}
	}
	// The old bot's notice is no publisher's report: it takes two new ones.
	first := c.say("Decrypt", "Binance to delist XMR next week")
	if n := c.item(first); n.Status != "Waits for a second publisher." {
		t.Fatalf("%+v", n)
	}
	second := c.say("CoinDesk", "Binance to Delist Monero Privacy Token; XMR Slides")
	if n := c.item(second); n.Did != "Takes its orders down for 60 minutes." {
		t.Fatalf("%+v", n)
	}
	// A person ends the old hold by judging its item.
	_, err = c.b.Judge(ctx, engine.You, "binance:notice", bot.Harmless, "")
	c.must(err)
	for _, l := range c.b.State().Limits {
		if l.News == "binance:notice" {
			t.Fatalf("%+v", l)
		}
	}
}
