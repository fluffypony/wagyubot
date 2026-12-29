package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/store"
)

var scenes = []struct{ name, what string }{
	{"fresh", "a fresh install, a few minutes old, nothing traded yet"},
	{"good", "a good week on paper"},
	{"live", "live and trading, on the first day"},
	{"badday", "live, a bad day near the loss limit"},
	{"stopped", "stopped by the user"},
	{"sold", "stopped, everything sold"},
	{"alarm", "an alarm that waits for a person"},
	{"agenthold", "the agent holds the bot back"},
	{"newshold", "a news item holds the bot back"},
	{"newsfall", "five hours after an exchange removed Monero"},
	{"blind", "the bot has no connection to Hyperliquid"},
	{"offline", "the page loses the bot after a few seconds"},
	{"starting", "the bot still learns the market"},
	{"resting", "no distance pays, so the bot waits"},
	{"keyends", "live, and the key ends soon"},
	{"deadkey", "live, and Hyperliquid no longer accepts the key"},
	{"upgrade", "a new version is out"},
	{"sleeps", "live, on a computer that may sleep unwatched"},
	{"locked", "a browser that was not let in"},
	{"drain", "on paper, with an account that a wallet has shown, before the first swap"},
	{"swap", "live, with a swap that waits for the coins, and two earlier ones"},
	{"swapping", "on paper, a swap under way"},
	{"swapneeds", "on paper, a swap that asks for a refund address"},
	{"swapdone", "live, a swap that is done"},
	{"out", "live, with HXMR that can be taken out as Monero"},
	{"outsign", "live, Monero on its way out, before the signature"},
	{"outdone", "live, Monero that was taken out"},
	{"call", "live, a call for Monero stands"},
	{"callwait", "live, a Monero deposit that waits for the coins"},
	{"calldone", "live, a Monero deposit that arrived"},
}

func known(name string) bool {
	return slices.ContainsFunc(scenes, func(s struct{ name, what string }) bool { return s.name == name })
}

const (
	minute = int64(60_000)
	hour   = 60 * minute
	day    = 24 * hour

	// The account of the demo is that of a key that anybody can know, so that the demo can
	// sign for it. Nothing is ever on it.
	demoKey = "0x0000000000000000000000000000000000000000000000000000000000000001"
	account = "0x7e5f4552091a69125d5dfcb7b8c2659029395bdf"
)

// world is the scripted bot of one scene.
type world struct {
	scene string
	born  time.Time
	every time.Duration
	rng   *rand.Rand

	mode     string
	since    int64
	controls engine.Controls
	parts    bot.Parts
	dayGain  float64
	week     float64
	dayLoss  float64
	lost     float64

	hxmr    float64
	perp    float64
	fills   []store.Fill // oldest first
	journal []store.Entry
	news    []store.News
	expects bot.Forecasts
	history []store.Point
	holds   []bot.Limit
	needs   []bot.Need
	full    int64
	harness string
	calls   int
	seen    int64
	agent   string
	held    int
	worth   float64
	nextID  int64
	traded  time.Time
	key     string      // the name of the key for the account, or ""
	signer  string      // the account that a signature is waited for from
	swaps   *swaps      // the drain, once the demo has opened it
	out     atomic.Bool // the orders are down while Monero is taken out
}

const xmrPrice = 356.0

// The notice in two of the scenes is so many minutes old.
var noticed = map[string]int64{"newshold": 13, "newsfall": 325}

// fall is what Monero did on 26 November 2026, so many minutes after KuCoin said that it
// removes it, as a fraction.
var fall = [][2]float64{{0, 0}, {30, 0.0046}, {60, 0.0065}, {90, -0.0065}, {120, -0.0271}, {180, -0.0544}, {300, -0.113}, {320, -0.1606}, {345, -0.148}, {600, -0.1602}}

// wave is a smooth curve between random heights from -1 to 1, always the same for a seed.
func wave(x float64, seed uint64) float64 {
	height := func(i float64) float64 { return 2*rand.New(rand.NewPCG(uint64(int64(i)), seed)).Float64() - 1 }
	i := math.Floor(x)
	f := x - i
	f = f * f * (3 - 2*f)
	return height(i)*(1-f) + height(i+1)*f
}

// price is what Monero cost at a time.
func (w *world) price(ms int64) float64 {
	h := float64(ms-w.born.UnixMilli()) / float64(hour)
	px := xmrPrice
	for i, step := range []float64{31, 9, 2.7, 0.8, 0.25} { // hours
		px *= 1 + []float64{0.024, 0.013, 0.006, 0.0028, 0.0013}[i]*wave(h/step, uint64(i))
	}
	at, ok := noticed[w.scene]
	if !ok {
		return px
	}
	since := h*60 + float64(at)
	if w.scene == "newshold" { // it fell at once
		return px * (1 - 0.0024*min(max(since, 0), 13))
	}
	for i := 1; i < len(fall); i++ {
		if a, b := fall[i-1], fall[i]; since > a[0] {
			px0 := a[1] + (b[1]-a[1])*min((since-a[0])/(b[0]-a[0]), 1)
			if since <= b[0] {
				return px * (1 + px0)
			}
		}
	}
	return px
}

// prices is what Monero cost in the last hours.
func (w *world) prices(hours int) [][2]float64 {
	now := time.Now().UnixMilli()
	step := max(int64(hours)*hour/600, 5*minute)
	out := [][2]float64{}
	for t := max(now-int64(hours)*hour, now-17*day); t < now; t += step {
		out = append(out, [2]float64{float64(t), round(w.price(t), 2)})
	}
	return out
}

func newWorld(scene string, now time.Time, every time.Duration) *world {
	w := &world{scene: scene, born: now, every: every, rng: rand.New(rand.NewPCG(7, 11)), mode: bot.Paper,
		controls: engine.Defaults, traded: now, harness: "claude", agent: "Claude Code", calls: 14, held: 0, worth: 0.74}
	ms := now.UnixMilli()
	w.seen = ms - 7*minute
	age := 8 * day
	switch scene {
	case "fresh", "starting", "locked":
		age = 4 * minute
		w.harness, w.agent, w.calls, w.seen, w.worth = "", "", 0, 0, 0
	case "live", "keyends", "deadkey", "sleeps", "swap", "swapdone", "out", "outsign", "outdone", "call", "callwait", "calldone":
		age = 9 * hour
		w.mode, w.controls = bot.Live, engine.Controls{Budget: 2000, Risk: "steady", News: "balanced"}
		w.full = ms + 15*hour
		w.key = "desk-9c1e"
		w.controls.Calls = strings.HasPrefix(scene, "call")
	case "badday":
		age = 6 * day
		w.mode, w.controls = bot.Live, engine.Controls{Budget: 1500, Risk: "steady", News: "balanced"}
		w.key = "desk-9c1e"
	}
	w.since = ms - age
	w.note(w.since, store.Info, "bot", "start", "WagyuBot 0.9.0 started.")
	if age > hour {
		w.live(ms, age)
	} else {
		w.points1(ms, age)
	}
	w.stories(ms, age)
	if age > day {
		at := ms - 50*hour
		w.expects = bot.Forecasts{Agent: bot.Record{N: 7, Right: 3, Mean: -0.0041}, Last: []bot.Forecast{{Who: engine.Agent, Side: -1, News: "n5",
			Why: "A higher funding rate makes it dearer to be long.", Opens: at, Ends: at + 12*hour, From: w.price(at), To: w.price(at + 12*hour),
			Gain: 1 - w.price(at+12*hour)/w.price(at) - 0.0015}}}
	}

	switch scene {
	case "stopped":
		w.stop(false)
	case "sold":
		w.stop(true)
	case "alarm":
		text := "Wagyu's reserve account sent 420 HXMR to an address that the bot does not know. The bot sold its HXMR and buys no more."
		w.hxmr, w.perp = 0, 0
		w.holds = append(w.holds, bot.Limit{From: "rule", Kind: bot.KindSell, Text: text, Since: ms - 11*minute, Stays: true})
		w.needs = append(w.needs, bot.Need{Kind: "clear", Text: text})
		w.note(ms-11*minute, store.Urgent, "bot", "alarm", text)
	case "agenthold":
		why := "Kraken paused Monero deposits for a wallet upgrade. I cannot tell yet whether it is routine, so the bot buys no HXMR for two hours."
		w.hold("agent", bot.KindNoBuying, ms-25*minute, ms+95*minute, why, "")
		w.held = 25
		w.note(ms-25*minute, store.Notice, "agent", "hold", "Buys no HXMR for 120 minutes: "+why)
	case "newshold":
		title := "Binance will delist XMR on 2027-01-15"
		w.confirmed(bot.KindPause, ms-4*minute, ms+56*minute,
			store.News{ID: "binance-1", Time: ms - 13*minute, Source: "Binance", Tier: 1, Title: title,
				URL: "https://www.binance.com/en/support/announcement", Kind: "delisting", Weight: 3},
			store.News{ID: "coindesk-1", Time: ms - 5*minute, Source: "CoinDesk", Tier: 2, Title: "Binance to drop Monero on 15 January",
				URL: "https://www.coindesk.com/", Kind: "delisting", Weight: 3})
		w.expects.Now = append(w.expects.Now, bot.Forecast{Who: bot.Rule, Side: -1, Why: "Binance: " + title, News: "binance-1",
			Opens: ms + 17*minute, Ends: ms + day + 17*minute})
	case "newsfall":
		at := ms - noticed[scene]*minute
		title := "KuCoin Will Delist Monero (XMR) on 2026-11-30"
		w.confirmed(bot.KindPause, at+10*minute, at+70*minute,
			store.News{ID: "kucoin-1", Time: at, Source: "KuCoin", Tier: 1, Title: title,
				URL: "https://www.kucoin.com/announcement/en-kucoin-will-delist-xmr-on-2026-11-30", Kind: "delisting", Weight: 3,
				Verdict: bot.Real, Note: "KuCoin says it on its own site."},
			store.News{ID: "coingape-1", Time: at + 9*minute, Source: "CoinGape", Tier: 2, Title: "KuCoin to delist Monero on 30 November",
				URL: "https://coingape.com/", Kind: "delisting", Weight: 3})
		w.note(at+10*minute, store.Notice, "news", "news", "Forecast: Monero falls after such a notice. It counts from "+time.UnixMilli(at+30*minute).Format("15:04")+" on, for 24 hours. KuCoin: "+`"`+title+`"`)
		w.expects.Now = append(w.expects.Now, bot.Forecast{Who: bot.Rule, Side: -1, Why: `KuCoin: "` + title + `"`, News: "kucoin-1",
			Opens: at + 30*minute, Ends: at + 30*minute + day, From: w.price(at + 30*minute)})
	case "live":
		w.expects.Now = append(w.expects.Now, bot.Forecast{Who: engine.Agent, Side: 1, News: "n3",
			Why:   "The Monero release fixes the wallet bug that kept two exchanges from opening deposits. Neither has said so yet.",
			Opens: ms - 2*hour, Ends: ms + 22*hour, From: w.price(ms - 2*hour)})
	case "keyends":
		w.needs = append(w.needs, bot.Need{Kind: "key", Text: "The key that lets the bot trade ends in 6 days. Approve a new one on the dashboard."})
	case "deadkey":
		w.needs = append(w.needs, bot.Need{Kind: "account", Text: "Hyperliquid does not accept the bot's key any more. Approve it again on the dashboard."})
	case "upgrade":
		w.needs = append(w.needs, bot.Need{Kind: "upgrade", Text: "Version 0.10.0 is out. Run: wagyubot upgrade"})
	case "sleeps":
		w.needs = append(w.needs, bot.Need{Kind: "sleep", Text: "The bot can neither keep this computer awake nor hear when it goes to sleep, so its orders would stay at Hyperliquid then. Set the computer never to sleep while the bot trades with real money."})
	case "badday":
		w.dayLoss, w.lost, w.dayGain = 26.4, 41.2, -24.9
		w.parts.Price -= 14
		w.parts.Premium -= 33
		w.profitTail(ms, -47)
		w.note(ms-3*hour, store.Notice, "bot", "alarm", "HXMR fell below its usual premium. The bot quotes further out.")
	}
	return w
}

// live makes up the history of an account that has traded for a while.
func (w *world) live(ms, age int64) {
	scale := w.controls.Budget / 1000
	n := int(age / (75 * minute))
	for i := range n {
		at := ms - age + int64((float64(i)+w.rng.Float64()*0.8)/float64(n)*float64(age-3*minute))
		w.trade(at, scale)
	}
	days := float64(age) / float64(day)
	w.parts = bot.Parts{Capture: 4.31 * days * scale, Premium: -0.72 * days * scale, Price: 0.21 * days * scale,
		Hedge: -0.38 * days * scale, Funding: 0.11 * days * scale, Fees: -0.93 * days * scale}
	total := sum(w.parts)
	w.dayGain, w.week = total/days*1.18, total
	w.dayLoss, w.lost = 2.10*scale, 3.35*scale
	steps := int(age / (10 * minute))
	steps = max(steps, 1)
	walk := 0.0
	for i := range steps + 1 {
		f := float64(i) / float64(steps)
		walk = walk*0.96 + w.rng.NormFloat64()*0.4*scale
		bump := walk * math.Sin(math.Pi*f)
		p := total*f + bump
		alone := p - w.worth*math.Max(0, (f-0.55)/0.45)
		w.history = append(w.history, store.Point{Time: ms - age + int64(f*float64(age)), Mode: w.mode, Profit: p, Alone: alone,
			XMR: xmrPrice, Premium: 34 + 8*math.Sin(f*23), Held: w.hxmr * xmrPrice})
	}
	w.note(ms-age*5/8, store.Info, "bot", "ladder", "Orders now stand 3.5 swings from the fair price. On paper, the estimate for that distance is +71 bps of the budget a day.")
	w.note(ms-age/3, store.Info, "you", "setting", "Changed the reaction to news from guard to balanced.")
	w.note(ms-age/5, store.Info, "news", "news", `Judged "Kraken pauses XMR deposits for a wallet upgrade": harmless. Routine, and announced the week before.`)
	w.note(ms-age/9, store.Info, "agent", "note", "Daily report: a normal day. Profit came from the spread; fees took about a fifth of it. Nothing for you to decide.")
}

// points1 is the history of a bot that began a few minutes ago.
func (w *world) points1(ms, age int64) {
	if w.scene == "starting" {
		return
	}
	for t := ms - age + minute; t < ms; t += minute {
		w.history = append(w.history, store.Point{Time: t, Mode: w.mode, XMR: xmrPrice, Premium: 33})
	}
}

// trade is one HXMR fill and the hedge for it.
func (w *world) trade(at int64, scale float64) {
	side, fair := core.Buy, w.price(at)
	if w.hxmr*fair > 250*scale || w.hxmr > 0.05 && w.rng.IntN(2) == 0 {
		side = core.Sell
	}
	usd := 25 + w.rng.Float64()*125*scale
	px := fair*(1+(34-side.F()*(36+w.rng.Float64()*25))/1e4) + w.rng.Float64()
	sz := round(usd/px, 5)
	if side == core.Sell {
		sz = math.Min(sz, w.hxmr)
	}
	w.hxmr = round(w.hxmr+side.F()*sz, 5)
	w.perp = -round(w.hxmr, 2)
	w.nextID++
	w.fills = append(w.fills, store.Fill{ID: w.nextID, Mode: w.mode, Fill: core.Fill{Time: at, Coin: core.HXMR, Side: side, Px: round(px, 2), Sz: sz, Maker: true, FeeUSD: round(sz*px*0.0004, 4)},
		Gain: round(sz*px*0.0036, 4)})
	w.nextID++
	w.fills = append(w.fills, store.Fill{ID: w.nextID, Mode: w.mode, Fill: core.Fill{Time: at + 900, Coin: core.XMR, Side: -side, Px: round(px/1.0034, 2), Sz: round(sz, 2), FeeUSD: round(sz*px*0.00045, 4)},
		Gain: round(-sz*px*0.0001, 4)})
}

// profitTail bends the end of the history down, for a bad day.
func (w *world) profitTail(ms int64, by float64) {
	for i := range w.history {
		p := &w.history[i]
		if f := float64(p.Time-(ms-day)) / float64(day); f > 0 {
			p.Profit += by * f * f
			p.Alone += by * f * f * 1.1
		}
	}
}

// confirmed adds an event that two publishers report: the second one sets the hold off.
func (w *world) confirmed(kind string, since, until int64, first, second store.News) {
	does := map[string]string{bot.KindPause: "Takes its orders down for 60 minutes.", bot.KindNoBuying: "Buys no HXMR for 60 minutes."}[kind]
	did := map[string]string{bot.KindPause: "Took its orders down", bot.KindNoBuying: "Bought no HXMR"}[kind]
	for _, n := range []*store.News{&first, &second} {
		n.Seen, n.Publisher, n.Event, n.Grade = n.Time+40_000, n.Source, first.ID, first.Weight
		n.Status = "Confirmed on " + time.UnixMilli(since).Format("Jan 2 15:04") + ". " + did + " for up to 60 minutes."
	}
	second.Did = does
	w.news = append([]store.News{second, first}, w.news...)
	slices.SortStableFunc(w.news, func(a, b store.News) int { return int(b.Time - a.Time) })
	who := first.Source + " and " + second.Source + " report " + bot.EventName(first.Kind) + "."
	title := second.Source + `: "` + second.Title + `"`
	if until > time.Now().UnixMilli() {
		w.hold("news", kind, since, until, who+" "+title, second.ID)
	}
	w.note(first.Seen, store.Urgent, "news", "news", waits(first))
	w.note(since, store.Notice, "news", "news", who+" "+does+" "+title)
}

// waits is what the bot writes about a grave report of one publisher.
func waits(n store.News) string {
	return n.Source + " reports " + bot.EventName(n.Kind) + ", and the bot waits for a second publisher before it acts. " + n.Source + `: "` + n.Title + `"`
}

func (w *world) stories(ms, age int64) {
	// status is what came of an item that reports an event.
	add := func(ago int64, source string, tier int, title, url, kind string, weight int, status, verdict, note string) {
		if ago > age && age > hour {
			return
		}
		n := store.News{ID: fmt.Sprintf("n%d", len(w.news)+1), Time: ms - ago, Seen: ms - ago + 40_000, Source: source, Tier: tier,
			Title: title, URL: url, Kind: kind, Weight: weight, Verdict: verdict, Note: note}
		if status != "" {
			n.Publisher, n.Event, n.Status = source, n.ID, status
		}
		w.news = append(w.news, n)
	}
	const lapsed = "No second publisher within six hours."
	const ignored = "At your setting it changes nothing."
	add(34*minute, "monero.town", 3, "Is anyone else seeing slow confirmations tonight?", "https://monero.town/post/1", "", 0, "", "", "")
	add(3*hour, "CoinDesk", 2, "Monero climbs as traders weigh exchange rules in Europe", "https://www.coindesk.com/", "", 0, "", "", "")
	add(7*hour, "Monero", 1, "Monero v0.18.5.0 'Fluorine Fermi' released", "https://github.com/monero-project/monero/releases", "release", 1, ignored, "", "")
	add(26*hour, "Kraken", 1, "Kraken pauses XMR deposits for a wallet upgrade", "https://status.kraken.com/", "deposits_closed", 2,
		lapsed, bot.Harmless, "Routine, and announced the week before.")
	add(52*hour, "The Block", 2, "Hyperliquid validators vote on a change to funding rates", "https://www.theblock.co/", "hyperliquid_trouble", 1, ignored, "", "")
	add(90*hour, "Google News", 3, "Monero 'exploit' claim spreads without a source", "https://news.google.com/", "chain_bug", 2,
		"A rumour: it changes nothing.", bot.Unsure, "No primary source found.")
	// A grave report that waits: the user hears of it and the bot does nothing yet.
	report := "Hyperliquid users say that withdrawals are stuck"
	add(40*minute, "Decrypt", 2, report, "https://decrypt.co/", "hyperliquid_trouble", 2, "Waits for a second publisher.", "", "")
	if age > 40*minute {
		w.note(ms-39*minute, store.Urgent, "news", "news", waits(store.News{Source: "Decrypt", Kind: "hyperliquid_trouble", Title: report}))
	}
	slices.SortStableFunc(w.news, func(a, b store.News) int { return int(b.Time - a.Time) })
}

func (w *world) note(at int64, level store.Level, who, kind, text string) {
	id := int64(len(w.journal) + 1)
	w.journal = append(w.journal, store.Entry{ID: id, Time: at, Level: level, Who: who, Kind: kind, Text: text})
}

func (w *world) hold(from, kind string, since, until int64, text, news string) {
	w.nextID++
	w.holds = append(w.holds, bot.Limit{ID: w.nextID, From: from, Kind: kind, Text: text, Since: since, Until: until, News: news})
}

// gone says that the bot no longer answers: in one scene it goes away a moment
// after the page opened.
func (w *world) gone() bool { return w.scene == "offline" && time.Since(w.born) > 4*time.Second }

// tick makes the scenes that trade trade.
func (w *world) tick(now time.Time) {
	if now.Sub(w.traded) < w.every || w.dead() || !slices.Contains([]string{bot.KindCareful, ""}, w.strictest()) ||
		slices.Contains([]string{"fresh", "starting", "blind", "offline", "resting", "locked"}, w.scene) {
		return
	}
	w.traded = now
	w.trade(now.UnixMilli(), w.controls.Budget/1000)
	gain := w.fills[len(w.fills)-2].Gain
	w.parts.Capture += gain
	w.parts.Fees -= gain / 5
	w.dayGain += gain * 0.8
	w.week += gain * 0.8
}

var order = map[string]int{bot.KindSell: 0, bot.KindPause: 1, bot.KindNoBuying: 2, bot.KindCareful: 3}

func (w *world) limits(ms int64) []bot.Limit {
	out := []bot.Limit{}
	for _, l := range w.holds {
		if l.Until == 0 || l.Until > ms {
			out = append(out, l)
		}
	}
	if w.scene == "badday" {
		out = append(out, bot.Limit{From: "rule", Kind: bot.KindNoBuying, Since: ms - 40*minute,
			Text: "The bot lost 1.8% of its budget within a day. It buys no more HXMR until that is less than 1%."})
	}
	if w.out.Load() {
		out = append(out, bot.Limit{From: "rule", Kind: bot.KindPause, Since: ms,
			Text: "You are taking out Monero. The bot places nothing until the HXMR has left, or you cancel."})
	}
	slices.SortStableFunc(out, func(a, b bot.Limit) int { return order[a.Kind] - order[b.Kind] })
	return out
}

func (w *world) strictest() string {
	if l := w.limits(time.Now().UnixMilli()); len(l) > 0 {
		return l[0].Kind
	}
	return ""
}

func (w *world) state(now time.Time) *bot.State {
	ms := now.UnixMilli()
	t := float64(ms%3_600_000) / 1000
	xmr := w.price(ms) + 0.3*math.Sin(t/17) + 0.1*math.Sin(t/3.1)
	usual := 33.8
	premium := usual - 9 + 5*math.Sin(t/29)
	worth, fair := xmr*(1+premium/1e4), xmr*(1+usual/1e4)
	p, losses := w.controls.Params(), w.controls.Losses()
	budget := p.Budget
	if w.full > ms {
		budget *= 0.25
	}
	profit := sum(w.parts)
	starting := w.scene == "starting"
	s := &bot.State{Version: "0.9.0", Time: ms, Mode: w.mode, Since: w.since, Controls: w.controls, Latest: int64(len(w.journal)), Calls: bot.Calls{Missing: []string{}},
		Orders: []bot.Quote{}, Limits: w.limits(ms), Needs: append([]bot.Need{}, w.needs...), Full: w.full}

	eq := p.Budget + profit
	hxmr := w.hxmr
	if w.swaps != nil && w.mode == bot.Live {
		w.swaps.x.See(account, func(a *fakehl.Account) { hxmr = a.HXMR }) // less what was taken out
	}
	s.Money = bot.Money{Known: !starting, Equity: eq, Start: p.Budget, Profit: profit, Day: w.dayGain, Week: w.week, Parts: w.parts,
		HXMR: hxmr, HXMRUSD: hxmr * worth, Perp: w.perp, USDC: eq - w.hxmr*worth, Bare: (w.hxmr + w.perp) * xmr,
		Budget: budget, Cap: p.Cap * budget, DayLoss: w.dayLoss, DayLossMax: losses.Day * budget, TotalLoss: w.lost, TotalLossMax: losses.Total * budget,
		Actions: 9967, Fees: core.BaseFees}
	if w.mode == bot.Live {
		s.Money.Account = account
	}
	if w.perp != 0 {
		s.Money.Room = 1.84
	}
	for _, f := range w.fills {
		s.Money.Volume += f.Px * f.Sz
		if f.Coin == core.HXMR {
			s.Money.Fills++
		} else {
			s.Money.Hedges++
		}
	}

	s.Market = bot.Market{Ready: !starting, XMR: xmr, Fair: fair, Premium: premium, Usual: usual, Swing: 7.1, Volume: 4_179_682, Funding: 0.1095,
		Gap: -8, Venues: 3, Bridge: &bot.Bridge{Deposit: true, Withdraw: true, Fee: 0.02}, Bids: [][2]float64{}, Asks: [][2]float64{}}
	if !starting && w.scene != "blind" {
		// The book of others: the same shape from second to second, with small changes.
		depth := func(i int, k float64) float64 {
			return round((0.3+9*math.Abs(math.Sin(float64(i)*2.3+k)))*(1+float64(i)/5)*(1+0.12*math.Sin(t/5+float64(i))), 5)
		}
		away := []float64{3, 6, 10, 14, 19, 24, 31, 37, 44, 52, 60, 71, 84, 99}
		for i, a := range away {
			s.Market.Bids = append(s.Market.Bids, [2]float64{round(worth*(1-(a-2)/1e4), 2), depth(i, 0.4)})
			s.Market.Asks = append(s.Market.Asks, [2]float64{round(worth*(1+(a+4)/1e4), 2), depth(i, 1.9)})
		}
		s.Market.Bid, s.Market.Ask = s.Market.Bids[0][0], s.Market.Asks[0][0]
	}

	if w.takingOut() {
		s.Limits = append(s.Limits, bot.Limit{From: "rule", Kind: bot.KindPause, Since: ms,
			Text: "You are taking out Monero. The bot places nothing until the HXMR has left, or you cancel."})
	} else {
		w.quotes(s, fair, budget)
	}
	s.Ladder = w.ladder()
	if w.scene == "badday" { // live long enough to tell
		s.Real = "Real orders got 61% of the fills that the simulation expected (37 orders)."
	}
	s.Helpers = bot.Helpers{Since: w.since, With: profit, Alone: profit - w.worth, Worth: w.worth}
	s.Forecasts = w.forecasts(ms)
	s.Silent = []bot.Silent{}
	if w.scene == "newshold" {
		s.Silent = append(s.Silent, bot.Silent{Source: "Bybit", Since: ms - 5*hour}, bot.Silent{Source: "HTX notices", Since: ms - 2*hour})
	}
	s.Agent = bot.AgentUse{Name: w.agent, Seen: w.seen, Calls: w.calls, Held: w.held, HeldMax: 480, Wakes: w.harness,
		Can: []bot.Harness{{ID: "claude", Name: "Claude Code"}, {ID: "codex", Name: "Codex"}}}
	if w.scene == "fresh" {
		s.Agent.Can = []bot.Harness{}
	}
	s.Calls = w.theCalls(ms, xmr, premium, usual)
	if w.swaps != nil {
		if s.Drain = w.swaps.Summary(); s.Drain != nil && s.Drain.Needs {
			s.Needs = append(s.Needs, bot.Need{Kind: "swap", Text: s.Drain.Need()})
		}
	}
	s.Phase, s.Headline = w.describe(s)
	if w.takingOut() {
		s.Phase, s.Headline = bot.Paused, "No orders while you take out Monero. They come back when the HXMR has left, or when you cancel."
	}
	return s
}

// forecasts brings what the rule and the agent expect up to now.
func (w *world) forecasts(ms int64) bot.Forecasts {
	x := bot.Forecasts{Now: []bot.Forecast{}, Last: append([]bot.Forecast{}, w.expects.Last...), Rule: w.expects.Rule, Agent: w.expects.Agent}
	for _, f := range w.expects.Now {
		if f.From != 0 {
			f.At, f.To = ms, w.price(ms)
			f.Gain = float64(f.Side)*(f.To/f.From-1) - 0.0015
		}
		x.Now = append(x.Now, f)
	}
	return x
}

// quotes places our orders the way the strategy would, roughly.
func (w *world) quotes(s *bot.State, fair, budget float64) {
	kind := w.strictest()
	if !s.Market.Ready || w.dead() || w.scene == "blind" || w.scene == "resting" || kind == bot.KindPause || kind == bot.KindSell {
		return
	}
	p := w.controls.Params()
	wide := 1.0
	if kind == bot.KindCareful {
		wide = 1.5
	}
	add := func(side core.Side, away, usd float64) {
		px := round(fair*(1-side.F()*away*wide/1e4), 2)
		sz := round(usd/px, 5)
		s.Orders = append(s.Orders, bot.Quote{Side: side.String(), Px: px, Sz: sz, USD: px * sz, Away: core.Bps(math.Abs(px/fair - 1)),
			Earns: sz * px * (away*wide - 9) / 1e4})
	}
	// Three orders on a side, at the distance in use and then three swings apart.
	clip, have := p.Clip*budget, w.hxmr*fair
	left := p.Cap*budget - have
	for _, away := range []float64{35, 57, 78} {
		if usd := math.Min(clip, have); usd > core.MinOrderUSD {
			add(core.Sell, away, usd)
			have -= usd
		}
		if usd := math.Min(clip, left); usd > core.MinOrderUSD && kind != bot.KindNoBuying {
			add(core.Buy, away, usd)
			left -= usd
		}
	}
	slices.SortFunc(s.Orders, func(a, b bot.Quote) int { return int(math.Copysign(1, b.Px-a.Px)) })
}

func (w *world) ladder() bot.Ladder {
	l := bot.Ladder{At: 2, Rest: w.scene == "resting"}
	pays := []float64{31, 52, 74, 67, 55, 38, 19}
	fills := []int{402, 288, 171, 108, 62, 31, 9}
	d := float64(time.Now().UnixMilli()-w.since) / float64(day)
	for i, rung := range engine.Rungs {
		r := bot.Rung{Edge: rung.Edge, Away: 10.5 + rung.Edge*7.1, Pays: pays[i], Fills: int(float64(fills[i]) * d / 8)}
		if w.scene == "resting" {
			r.Pays = []float64{-44, -31, -22, -14, -8, -5, -2}[i]
		}
		if w.scene == "fresh" || w.scene == "starting" {
			r.Pays, r.Fills = rung.Prior, 0
		}
		l.Rungs = append(l.Rungs, r)
	}
	return l
}

func (w *world) describe(s *bot.State) (bot.Phase, string) {
	money := "Paper money."
	if s.Mode == bot.Live {
		money = "Real money."
	}
	switch w.scene {
	case "starting":
		return bot.Starting, "Getting ready: learning how the premium moves."
	case "blind":
		return bot.Blind, "No orders: no prices from Hyperliquid for 40 seconds. They come back by themselves."
	}
	if w.dead() {
		return bot.Blind, w.needs[0].Text
	}
	if len(s.Limits) > 0 {
		l := s.Limits[0]
		switch {
		case l.Kind == bot.KindSell && s.Money.HXMRUSD > core.MinOrderUSD:
			return bot.Leaving, "Selling the HXMR. " + l.Text
		case (l.Kind == bot.KindSell || l.Kind == bot.KindPause) && l.From == engine.You:
			return bot.Stopped, "Stopped by you. It keeps watching, and trades again when you say so."
		case w.out.Load():
			return bot.Paused, "No orders while you take out Monero. They come back when the HXMR has left, or when you cancel."
		case l.Kind == bot.KindSell, l.Kind == bot.KindPause:
			return bot.Paused, "No orders. " + l.Text
		}
	}
	if s.Ladder.Rest {
		return bot.Resting, "Resting: at no distance does trading pay enough right now. It checks every hour. " + money
	}
	if len(s.Limits) > 0 {
		return bot.Careful, s.Limits[0].Text
	}
	near, buys, sells := math.Inf(1), 0, 0
	for _, o := range s.Orders {
		near = math.Min(near, o.Away)
		if o.Side == "buy" {
			buys++
		} else {
			sells++
		}
	}
	switch {
	case buys > 0 && sells > 0:
		return bot.Trading, fmt.Sprintf("Quoting both sides of HXMR, the nearest order %.0f bps from the fair price. %s", near, money)
	case buys > 0:
		return bot.Trading, fmt.Sprintf("Bidding for HXMR %.0f bps below the fair price. It sells once it has some. %s", near, money)
	}
	return bot.Trading, "Placing its orders. " + money
}

func (w *world) newestFills(n int) []store.Fill {
	out := slices.Clone(w.fills)
	slices.Reverse(out)
	return append([]store.Fill{}, out[:min(n, len(out))]...)
}

func (w *world) entries(after int64, level, n int) []store.Entry {
	out := []store.Entry{}
	sorted := slices.Clone(w.journal)
	slices.SortFunc(sorted, func(a, b store.Entry) int { return int(b.Time - a.Time) })
	for _, e := range sorted {
		if e.ID > after && int(e.Level) >= level && len(out) < n {
			out = append(out, e)
		}
	}
	return out
}

func (w *world) newsSince(hours, weight, n int) []store.News {
	now := time.Now().UnixMilli()
	out := []store.News{}
	for _, x := range w.news {
		if x.Seen < now-int64(hours)*hour || x.Weight < weight || len(out) == n {
			continue
		}
		move := func(after int64) *float64 {
			m := w.price(min(x.Time+after, now))/w.price(x.Time) - 1
			return &m
		}
		if x.Hour = move(hour); now-x.Time > hour {
			x.Day = move(day)
		}
		out = append(out, x)
	}
	return out
}

func (w *world) points(span string) []store.Point {
	ms := time.Now().UnixMilli()
	d := map[string]int64{"week": 7 * day, "month": 30 * day, "all": 7300 * day}[span]
	if d == 0 {
		d = day
	}
	out := []store.Point{}
	for _, p := range w.history {
		if p.Time >= ms-d {
			out = append(out, p)
		}
	}
	return out
}

// The commands, with the refusals of the real bot where the page shows them.

func (w *world) set(c engine.Controls, sure bool) error {
	if err := c.Check(); err != nil {
		return err
	}
	if what := c.Riskier(w.controls); what != "" && w.mode == bot.Live && !sure {
		return bot.MoreRisk(what)
	}
	w.controls = c
	w.note(time.Now().UnixMilli(), store.Info, "you", "setting", "Changed the settings.")
	return nil
}

func (w *world) lift(from string) {
	w.holds = slices.DeleteFunc(w.holds, func(l bot.Limit) bool { return l.From == from })
}

func (w *world) stop(sell bool) {
	kind, text := bot.KindPause, "Stopped. The bot takes its orders down and places no new ones. It keeps the HXMR and its hedge, unless an alarm makes it sell them."
	if sell {
		kind, text = bot.KindSell, "Stopped. The bot sells its HXMR and closes the hedge."
		w.hxmr, w.perp = 0, 0
	}
	ms := time.Now().UnixMilli()
	w.lift(engine.You)
	w.hold(engine.You, kind, ms, 0, text, "")
	w.note(ms, store.Notice, "you", "hold", text)
}

func (w *world) start() {
	w.lift(engine.You)
	w.note(time.Now().UnixMilli(), store.Notice, "you", "hold", "Started again.")
}

func (w *world) clear() {
	w.holds = slices.DeleteFunc(w.holds, func(l bot.Limit) bool { return l.Stays })
	w.needs = slices.DeleteFunc(w.needs, func(n bot.Need) bool { return n.Kind == "clear" })
	w.note(time.Now().UnixMilli(), store.Notice, "you", "alarm", "The alarms were checked and cleared. The loss limits count from here.")
}

func (w *world) sleepless() {
	w.needs = slices.DeleteFunc(w.needs, func(n bot.Need) bool { return n.Kind == "sleep" })
	w.note(time.Now().UnixMilli(), store.Info, "you", "setting", "You have set this computer never to sleep.")
}

func (w *world) release(id int64) error {
	i := slices.IndexFunc(w.holds, func(l bot.Limit) bool { return l.ID == id })
	if i < 0 {
		return errors.New("there is no such hold any more")
	}
	w.note(time.Now().UnixMilli(), store.Info, "you", "hold", "Ended early: "+w.holds[i].Text)
	w.holds = slices.Delete(w.holds, i, i+1)
	return nil
}

func (w *world) setHarness(id string) error {
	if id != "" && id != "claude" && id != "codex" {
		return fmt.Errorf("the bot cannot find %s on this computer", id)
	}
	w.harness = id
	return nil
}

var addressForm = regexp.MustCompile(`^0x[0-9a-f]{40}$`)

// check refuses some addresses, so that the refusals can be seen: one that ends in
// "bad" has orders and a position, and one that ends in "0000" was never used.
func (w *world) check(addr string) (*bot.Check, error) {
	addr = strings.ToLower(strings.TrimSpace(addr))
	if !addressForm.MatchString(addr) {
		return nil, errors.New("this is not an address: it must be 0x and 40 characters from 0 to 9 and a to f")
	}
	c := &bot.Check{Address: addr, USDC: 2140.55, HXMR: 0, Mode: "default", Blocks: []string{}, Notes: []string{
		"The bot switches the account to unified mode, in which the HXMR orders and the hedge share one USDC balance."}}
	switch {
	case strings.HasSuffix(addr, "bad"):
		c.Blocks = []string{"The account has 3 open orders. Cancel them, or use an account that is only for the bot.",
			"The account has an open BTC position. Close it, or use an account that is only for the bot."}
	case strings.HasSuffix(addr, "0000"):
		c.USDC, c.Notes, c.Short = 0, []string{}, true
		c.Blocks = []string{"Hyperliquid has never seen this address. Deposit USDC to it first."}
	}
	if addr == account {
		c.Key = w.key
	}
	return c, nil
}

func (w *world) approval(addr string, chain uint64) (json.RawMessage, error) {
	w.signer = strings.ToLower(addr)
	return json.Marshal(map[string]any{
		"domain":      map[string]any{"name": "HyperliquidSignTransaction", "version": "1", "chainId": chain, "verifyingContract": "0x0000000000000000000000000000000000000000"},
		"primaryType": "HyperliquidTransaction:ApproveAgent",
		"types": map[string]any{"HyperliquidTransaction:ApproveAgent": []any{
			map[string]string{"name": "agentName", "type": "string"}}},
		"message": map[string]any{"agentName": "desk-1a2b valid_until 1800000000000"},
	})
}

func (w *world) approve(signature string) error {
	if w.signer == "" {
		return errors.New("there is no key that waits for a signature; begin again")
	}
	if len(strings.TrimPrefix(signature, "0x")) != 130 {
		return errors.New("this wallet signs in a way that Hyperliquid cannot check; use an ordinary wallet, or paste an API key")
	}
	w.signer = ""
	w.renew("desk-1a2b")
	return nil
}

func (w *world) useKey(addr, secret string) error {
	if len(strings.TrimPrefix(strings.TrimSpace(secret), "0x")) != 64 {
		return errors.New("this is not a private key: it must be 64 characters from 0 to 9 and a to f")
	}
	w.renew("your API wallet")
	return nil
}

func (w *world) goLive(budget float64) error {
	c := w.controls
	c.Budget = budget
	switch {
	case w.key == "":
		return errors.New("the bot has no key yet; approve one first")
	case w.mode == bot.Live:
		return errors.New("the bot is live already")
	case c.Check() != nil:
		return c.Check()
	case budget > 2140.55*1.01:
		return errors.New("the account holds 2140.55 dollars, less than the budget")
	}
	ms := time.Now().UnixMilli()
	w.controls, w.mode, w.since, w.full = c, bot.Live, ms, ms+day
	w.parts, w.dayGain, w.week, w.dayLoss, w.lost, w.hxmr, w.perp = bot.Parts{}, 0, 0, 0, 0, 0, 0
	w.fills, w.history = nil, nil
	w.note(ms, store.Notice, "you", "mode", fmt.Sprintf("Live with %.0f dollars on 0x7e5f…5bdf. On the first day the bot uses %.0f of that.", budget, math.Max(budget/4, engine.MinBudget)))
	return nil
}

// dead tells whether Hyperliquid refuses the bot's key.
func (w *world) dead() bool {
	return slices.ContainsFunc(w.needs, func(n bot.Need) bool { return n.Kind == "account" })
}

func (w *world) renew(key string) {
	w.key = key
	w.needs = slices.DeleteFunc(w.needs, func(n bot.Need) bool { return n.Kind == "account" || n.Kind == "key" })
}

func (w *world) goPaper(sure bool) error {
	if w.mode != bot.Live {
		return errors.New("the bot trades on paper already")
	}
	switch usd := w.hxmr * w.price(time.Now().UnixMilli()); {
	case usd <= core.MinOrderUSD:
	case w.dead() && !sure:
		return &bot.Confirm{What: "leaving the account as it is", Text: fmt.Sprintf("The account still has %.2f HXMR, a perp position of %+.2f XMR. "+
			"The bot has no working key, so it cannot close anything, and on paper money it does not look after the account. "+
			"Close it yourself at Hyperliquid, or give the bot a new key", w.hxmr, w.perp)}
	case !w.dead():
		return fmt.Errorf("the account still holds HXMR and its hedge, worth %.0f dollars. Stop the bot and let it sell first, or close that yourself at Hyperliquid", usd)
	}
	w.mode, w.full, w.key = bot.Paper, 0, ""
	w.needs = []bot.Need{}
	w.lift(engine.You)
	w.note(time.Now().UnixMilli(), store.Notice, "you", "mode", "Back to paper money. The bot has deleted its key.")
	return nil
}

func sum(p bot.Parts) float64 {
	return p.Capture + p.Premium + p.Price + p.Hedge + p.Funding + p.Fees
}

func round(x float64, places int) float64 {
	f := math.Pow10(places)
	return math.Round(x*f) / f
}
