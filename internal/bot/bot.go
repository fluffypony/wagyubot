// Package bot is the running program: it feeds the engine, remembers everything
// across restarts, keeps the books of who asked for what, and shows one State.
//
// One goroutine, the loop, owns all of it. Everybody else reads the published State
// or hands the loop a command.
package bot

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/live"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/paper"
	"github.com/fluffypony/wagyubot/internal/risk"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/internal/strategy"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Modes.
const (
	Paper = "paper"
	Live  = "live"
)

const mainnetWS = "wss://api.hyperliquid.xyz/ws"

// Times in ms.
const (
	second = 1000
	minute = 60 * second
	hour   = 60 * minute
	day    = 24 * hour
)

// Options say where the bot runs.
type Options struct {
	Version string
	Dir     string // holds the database, the key and the tokens
	API     string // Hyperliquid's HTTP address
	WS      string // and its WebSocket address
	// Feeds starts the public data. The default is the real thing.
	Feeds func(ctx context.Context, b *Bot, user string)
	// Harnesses lists the AI agents on this computer that Wake can start. It may be nil.
	Harnesses func() []Harness
	// Wake starts one of them because something needs judgement, and returns when it is
	// done. The reason never contains text from outside.
	Wake func(ctx context.Context, id, reason string) error
	// Full reports whether the computer is fully awake: the bot does not trade when it is
	// awake in the dark. It may be nil.
	Full func() bool
	// Alert tells the user something urgent, on the desktop for example. It may be nil.
	Alert func(text string)
	// Newest returns the version to upgrade to, or "" if this one is the newest. It may
	// be nil.
	Newest func(ctx context.Context) (string, error)
	// Wagyu is where the drain swaps coins. The default is the real thing.
	Wagyu *wagyu.Client
}

// Harness is a program that runs an AI agent, such as Claude Code.
type Harness struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// memory is everything that survives a restart, saved as one value once a minute.
type memory struct {
	Mode     string          `json:"mode"`
	Since    int64           `json:"since"` // when the books of this mode began
	Born     int64           `json:"born"`  // when the paper twins began
	Controls engine.Controls `json:"controls"`
	Secret   []byte          `json:"secret"` // marks our orders
	Spot     hl.Market       `json:"spot"`
	Perp     hl.Market       `json:"perp"`

	Holds     []engine.Hold `json:"holds"`
	HoldID    int64         `json:"holdId"`
	Guard     risk.Memory   `json:"guard"`
	Purse     risk.Memory   `json:"purse"`
	AgentTime spell         `json:"agentTime"`
	NewsTime  spell         `json:"newsTime"`
	Harness   string        `json:"harness"` // the one that the bot wakes, or ""
	WokenAt   []int64       `json:"wokenAt"`
	Reported  string        `json:"reported"` // the day of the last daily report
	Forecasts forecasts     `json:"forecasts"`
	Thinned   int64         `json:"thinned"` // the day on which old history was last removed

	Market market.Memory   `json:"market"`
	Ladder engine.Ladder   `json:"ladder"`
	Fees   core.Fees       `json:"fees"`
	Twins  map[string]twin `json:"twins"`

	// The calls for Monero: the record of the paper twin, the call of the user's account
	// and when the last call that the journal got began.
	CallTwin engine.CallTwin `json:"callTwin"`
	Call     engine.Call     `json:"call"`
	CallTold int64           `json:"callTold"`

	// The live account.
	Account   string       `json:"account"`
	KeyEnds   int64        `json:"keyEnds"`
	KeyTold   int          `json:"keyTold"` // how often the user was told that it ends soon
	LiveAt    int64        `json:"liveAt"`  // when it began to trade
	LiveUpTo  live.Memory  `json:"liveUpTo"`
	LiveBooks engine.Saved `json:"liveBooks"`
	// Outflow watches the loss limits while HXMR leaves the live account, or is nil.
	Outflow *outflow `json:"outflow,omitempty"`
	// NeverSleeps says that a person has set the computer never to sleep.
	NeverSleeps bool `json:"neverSleeps,omitempty"`
	// Real is what the live orders filled, and what the simulation expected of them.
	Real paper.Tally `json:"real"`
}

type twin struct {
	Budget  float64      `json:"budget"` // that the account has the size of
	Account paper.Saved  `json:"account"`
	Books   engine.Saved `json:"books"`
}

// Bot is the running program.
type Bot struct {
	opt    Options
	store  *store.Store
	client *hl.Client
	drain  *drain.Service

	in    chan feed.Raw
	cmds  chan func()
	ready chan struct{} // closed once the loop runs
	state atomic.Pointer[State]
	timed atomic.Bool // the bot is asking for the time

	mu       sync.Mutex
	watchers map[chan struct{}]bool // told about every new state
	alerts   sync.WaitGroup         // on their way to the user

	// The rest belongs to the loop.
	ctx    context.Context
	e      *engine.Engine
	paper  *engine.Trader // the paper account; it is the main one in paper mode
	alone  *engine.Trader // its twin without agent and news
	called *engine.Trader // like alone, and follows its own calls for Monero
	acc    *live.Account  // the live account, or nil
	shadow *paper.Shadow  // the paper copies of its orders
	wire   *live.Wire
	wires  int                // how many there were; a message says which one it came from
	broken error              // why the memory cannot be stored at all
	unplug context.CancelFunc // ends the live connection
	unfeed context.CancelFunc // ends the data feeds
	mem    memory
	scale  float64 // budget of the paper accounts

	learned   bool  // the market was usable at least once
	latest    int64 // last journal entry
	lastSec   int64
	lastMin   int64
	lag       float64 // ms from the exchange to us
	bookAt    int64   // the last book that this was measured with
	dayAgo    float64 // profit then
	weekAgo   float64
	alarms    map[string]risk.Alarm
	phase     Phase
	phaseAt   int64
	told      Phase  // the phase that the journal knows
	trouble   string // why the exchange takes nothing from the live account, or ""
	newer     string
	harnesses []Harness
	caller    caller
	pending   *approval
	silent    []Silent    // news sources that do not answer
	sleptAt   time.Time   // when the computer said that it will sleep
	mayRest   bool        // it sleeps, and nobody confirmed that the orders are down
	missed    *missed     // what they do until the bot has looked again
	wall      time.Time   // the clock on the wall when the bot last looked
	noHold    atomic.Bool // the computer cannot be kept awake
	deaf      atomic.Bool // the bot does not hear that the computer is about to sleep
	warned    string      // what the journal last heard of these two
}

// caller is what we know about the agent that uses the bot.
type caller struct {
	name  string
	seen  int64
	calls [24]int
	hour  int64
}

// New opens the bot's memory. Run starts it.
func New(opt Options) (*Bot, error) {
	if opt.API == "" {
		opt.API, opt.WS = hl.MainnetURL, mainnetWS
	}
	if opt.Feeds == nil {
		opt.Feeds = realFeeds
	}
	if opt.Wagyu == nil {
		opt.Wagyu = wagyu.New()
	}
	db, err := store.Open(filepath.Join(opt.Dir, "wagyubot.db"))
	if err != nil {
		return nil, err
	}
	b := &Bot{opt: opt, store: db, client: hl.NewClient(opt.API), in: make(chan feed.Raw, 10_000), cmds: make(chan func()),
		ready: make(chan struct{}), watchers: map[chan struct{}]bool{}, harnesses: []Harness{}, alarms: map[string]risk.Alarm{}, lag: 400}
	if _, err := db.Get("bot", &b.mem); err != nil {
		db.Close()
		return nil, fmt.Errorf("the bot's memory is damaged: %w", err)
	}
	now := b.now()
	if b.mem.Mode == "" {
		b.mem = memory{Mode: Paper, Controls: engine.Defaults, Fees: core.BaseFees, Secret: make([]byte, 32)}
		_, _ = rand.Read(b.mem.Secret)
	}
	if b.mem.Twins == nil {
		b.mem.Twins = map[string]twin{}
	}
	b.state.Store(&State{Version: opt.Version, Time: now, Mode: b.mem.Mode, Since: b.mem.Since, Controls: b.mem.Controls, Phase: Starting, Unsure: b.mem.Mode == Live,
		Headline: "Connecting to Hyperliquid.", Money: Money{Account: b.mem.Account}, Orders: []Quote{}, Limits: []Limit{}, Calls: Calls{Missing: []string{}}, Needs: []Need{}, Silent: []Silent{}, Forecasts: b.forecasts(), Agent: AgentUse{HeldMax: maxHeld, Wakes: b.mem.Harness, Can: []Harness{}}})
	if b.drain, err = drain.New(drain.Options{Wagyu: opt.Wagyu, Store: db, Now: b.drainNow,
		Live: b.liveAccount, Note: b.drainNote, Changed: b.drainChanged, Least: engine.MinBudget,
		Exchange: b.client, Holds: b.holdings, Call: b.asked, BridgeTakes: b.bridgeTakes, Stands: b.stillAsks, Stand: b.stand, Resume: b.resume, MustSell: b.mustSell, Moved: b.moved}); err != nil {
		db.Close()
		return nil, err
	}
	return b, nil
}

func realFeeds(ctx context.Context, b *Bot, user string) {
	go feed.Hyperliquid(ctx, b.opt.WS, user, risk.Wagyu.Watched(), b.Put)
	go feed.Venues(ctx, b.Put)
	go feed.Wagyu(ctx, b.Put)
	go feed.Signers(ctx, b.client, risk.Wagyu.Reserve, b.Put)
}

// now is the time on the exchange's clock, in Unix ms. All times in the bot are on it,
// because everything it trades on is, and this computer's clock may be wrong.
func (b *Bot) now() int64 { return b.client.Now().UnixMilli() }

// Put hands the bot one raw message that arrived just now.
func (b *Bot) Put(r feed.Raw) {
	r.T = b.now()
	select {
	case b.in <- r:
	case <-b.done():
	}
}

func (b *Bot) done() <-chan struct{} {
	select {
	case <-b.ready:
		return b.ctx.Done()
	default:
		return nil
	}
}

// Run trades until the context ends. Then it takes the live orders down, saves
// everything and returns.
func (b *Bot) Run(ctx context.Context) error {
	defer b.store.Close()
	if err := b.markets(ctx); err != nil {
		return err
	}
	if b.mem.Born == 0 { // the first start; only now do we know the time
		b.mem.Born = b.now()
		b.mem.Since = b.mem.Born
	}
	b.assemble()
	loop, stop := context.WithCancel(ctx)
	// What follows the drain's orders writes them down, so it ends before the file closes.
	var following sync.WaitGroup
	defer following.Wait()
	defer stop()
	b.ctx = loop
	close(b.ready)

	b.note(store.Info, "bot", "start", "WagyuBot "+b.opt.Version+" started.")
	if b.mem.Mode == Live {
		b.plug()
	} else {
		b.follow("")
	}
	if !b.fresh() {
		go b.learn(loop)
	}
	go b.look(loop, lookEvery)
	go b.prices(loop, b.store.LastPrice())
	following.Go(func() { b.drain.Run(loop) })

	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	b.wall = time.Now().Round(0)
	for {
		select {
		case <-ctx.Done():
			b.quit()
			return nil
		case r := <-b.in:
			b.step(r)
		case f := <-b.cmds:
			f()
		case <-tick.C:
			b.mind()
			now := b.now()
			b.step(feed.Raw{T: now, Src: "tick"})
			b.routine(now)
		}
	}
}

// markets looks the two markets up. The answer hardly ever changes, so an old one
// is good enough when Hyperliquid does not answer.
func (b *Bot) markets(ctx context.Context) error {
	for wait := time.Second; ; wait = min(2*wait, time.Minute) {
		try, stop := context.WithTimeout(ctx, 20*time.Second)
		spot, err := b.client.SpotMarket(try, core.HXMRToken)
		if err == nil {
			var perp hl.Market
			if perp, err = b.client.PerpMarket(try, core.XMR); err == nil {
				b.mem.Spot, b.mem.Perp = spot, perp
			}
		}
		stop()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || b.mem.Spot.Asset != 0 {
			return nil
		}
		slog.Warn("cannot reach Hyperliquid", "err", err, "retry", wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (b *Bot) grids() strategy.Grids { return strategy.Grids{Spot: b.mem.Spot, Perp: b.mem.Perp} }

// fresh says whether what the market model learned before is still true.
func (b *Bot) fresh() bool {
	return b.mem.Market.Samples > 30 && b.now()-b.mem.Market.At < 6*hour
}

// learn reads recent history until it succeeds.
func (b *Bot) learn(ctx context.Context) {
	for wait := time.Second; ctx.Err() == nil; wait = min(2*wait, time.Minute) {
		err := feed.History(ctx, b.client, b.Put)
		if err == nil {
			return
		}
		slog.Warn("cannot read the recent prices", "err", err, "retry", wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// prices writes down what Monero cost, five minutes at a time, so that the bot can say
// what it did after a news item and what a forecast was worth. The exchange also knows the
// prices from before the bot was there and while the computer slept. last is the time of the
// last price in the store.
func (b *Bot) prices(ctx context.Context, last int64) {
	for ctx.Err() == nil {
		now := b.now()
		since := max(last, now-17*day)
		try, stop := context.WithTimeout(ctx, 20*time.Second)
		candles, err := b.client.Candles(try, core.XMR, "5m", since, now)
		var rates []hl.Funding // one an hour
		if err == nil {
			rates, err = b.client.FundingHistory(try, core.XMR, since)
		}
		stop()
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("cannot read the prices of Monero", "err", err)
			}
		} else {
			_ = b.do(ctx, func() error {
				last = b.priced(candles, rates, last, now)
				return nil
			})
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Minute):
		}
	}
}

// priced keeps the prices after the last one and scores the forecasts with them.
func (b *Bot) priced(candles []hl.Candle, rates []hl.Funding, last, now int64) int64 {
	for _, c := range candles {
		at := c.End + 1
		if at <= last || at > now { // known already, or not over
			continue
		}
		n := 0
		for n < len(rates) && rates[n].Time <= at {
			n++
		}
		b.store.AddPrice(at, c.C.F())
		b.foresee(at, c.C.F(), rates[:n])
		last, rates = at, rates[n:]
	}
	b.save() // together with the prices, which nobody asks for again
	return last
}

// lookEvery is the time between two looks. Tests make it shorter.
var lookEvery = time.Minute

// look finds out from time to time which harnesses there are, and twice a day whether
// there is a new version of the bot.
func (b *Bot) look(ctx context.Context, every time.Duration) {
	for ask := 0; ctx.Err() == nil; ask-- {
		found := b.seek()
		_ = b.do(ctx, func() error { b.harnesses = found; return nil })
		if b.opt.Newest != nil && ask == 0 {
			ask = 12 * 60
			if v, err := b.opt.Newest(ctx); err != nil {
				slog.Warn("cannot ask for a new version", "err", err)
				ask = 10 // a computer that has just started may have no network yet
			} else if v != "" {
				_ = b.do(ctx, func() error { b.newer = v; return nil })
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// seek lists the harnesses on this computer that the bot can start.
func (b *Bot) seek() []Harness {
	if b.opt.Harnesses == nil {
		return []Harness{}
	}
	return append([]Harness{}, b.opt.Harnesses()...)
}

// Order IDs carry these numbers, so that no two accounts share one.
const (
	idLive  = 1
	idPaper = 2
	idAlone = 3
	idCalls = 4
	idRung  = 10
)

// assemble builds the engine and its paper accounts from memory.
func (b *Bot) assemble() {
	b.e = engine.New()
	b.scale = b.mem.Controls.Budget
	p := b.mem.Controls.Params()
	b.paper = b.twin("paper", idPaper, p)
	b.paper.Bound, b.paper.Supervised, b.paper.Follows = true, true, true
	b.alone = b.twin("alone", idAlone, p)
	b.alone.Bound, b.alone.Follows = true, true
	// A state without the record of the calls starts it now, with the books of alone, so
	// that the two differ only by what the calls bring. 0.10.0 saved no such record.
	if b.mem.CallTwin.Since == 0 {
		b.mem.CallTwin.Since = b.now()
		if a, ok := b.mem.Twins["alone"]; ok {
			b.mem.Twins["calls"] = a
		}
	}
	b.called = b.twin("calls", idCalls, p)
	b.called.Bound, b.called.Follows = true, true
	b.mem.CallTwin.Trader, b.mem.CallTwin.Alone = b.called, b.alone
	// Nobody could follow a call of the paper account while the bot was away.
	b.mem.CallTwin.Call.Withdraw()
	b.e.CallTwin, b.e.Own, b.e.Asks = &b.mem.CallTwin, &b.mem.Call, b.mem.Controls.Calls
	b.e.Ladder = engine.NewLadder(p, func(i int, q strategy.Params) *engine.Trader {
		return b.twin(fmt.Sprintf("rung%d", i), byte(idRung+i), q)
	})
	b.e.Ladder.Recall(b.mem.Ladder)
	b.e.Traders = b.papers()
	b.e.Main = b.paper
	for _, t := range []*engine.Trader{b.paper, b.alone, b.called} {
		t.Params.Edge = b.e.Ladder.Edge()
	}
	b.e.Losses = b.mem.Controls.Losses()
	b.e.Holds = b.mem.Holds
	b.e.Guard.Recall(b.mem.Guard)
	b.e.Purse.Recall(b.mem.Purse)
	for _, a := range append(b.e.Guard.Alarms(), b.e.Purse.Alarms()...) {
		b.alarms[a.Key] = a // the journal has them already
	}
	b.e.OnFill = b.filled
	if b.fresh() {
		b.e.Market.Recall(b.mem.Market)
	}
}

// twin starts a paper account, with its old books if there are any.
func (b *Bot) twin(name string, id byte, p strategy.Params) *engine.Trader {
	old, ok := b.mem.Twins[name]
	if ok {
		p.Budget = old.Budget
	}
	v := paper.New(p.Budget, b.mem.Fees, 500)
	if ok {
		v.Load(old.Account)
	}
	t := engine.NewTrader(name, id, p, v, b.grids())
	if ok {
		t.Load(old.Books)
	}
	t.StartAt(uint64(b.now()))
	return t
}

func (b *Bot) step(r feed.Raw) {
	if r.Wire != 0 && r.Wire != b.wires {
		return // the last connection asked for that, with another key
	}
	if err := b.e.Step(r); err != nil {
		slog.Warn("cannot use a message", "src", r.Src, "err", err)
	}
	b.measure(r)
}

// measure learns how long a book takes from the exchange to us. The paper accounts
// must wait just as long.
func (b *Bot) measure(r feed.Raw) {
	if r.Src != "hl.l2" && r.Src != "hl.l2Book" {
		return
	}
	at := b.e.Market.Perp.Time
	if at == b.bookAt { // the message was about the other market
		return
	}
	b.bookAt = at
	d := float64(r.T - at)
	switch {
	case d > 0 && d < 5*second:
		b.lag += (d - b.lag) * 0.01
	case (d < -second || d > 10*second) && b.timed.CompareAndSwap(false, true):
		// Either the line is slow or this computer slept. Ask the exchange.
		go func() {
			ask, stop := context.WithTimeout(b.ctx, 10*time.Second)
			defer stop()
			if err := b.client.AskTime(ask); err != nil {
				slog.Warn("cannot ask for the time", "err", err)
			}
			<-ask.Done() // not again before that
			b.timed.Store(false)
		}()
	}
}

// routine does what happens by the clock.
func (b *Bot) routine(now int64) {
	if s := now / second; s != b.lastSec {
		b.lastSec = s
		b.everySecond(now)
		if m := now / minute; m != b.lastMin {
			b.lastMin = m
			b.everyMinute(now)
		}
		b.publish(now)
	}
}

func (b *Bot) everySecond(now int64) {
	if b.e.Market.Problem() == "" {
		b.learned = true
		b.budget(now)
	}
	if b.acc != nil {
		switch t := b.acc.Trouble; {
		case t != "" && b.trouble == "":
			b.trouble = t
			b.note(store.Urgent, "bot", "trouble", b.stuck())
		case t == "" && b.trouble != "" && b.acc.Ready():
			b.trouble, b.told = "", "" // this line says it, so watch need not
			b.note(store.Notice, "bot", "trouble", "Hyperliquid takes the bot's orders again.")
		}
	}
	b.back()
	b.warnSleep()
	b.recountLeft()
	b.mem.Call.Coming = b.drain.Awaited()
	b.e.Purse.Disk(now, b.unsaved())
	b.e.Purse.Key(now, b.mem.Mode == Live && b.mem.KeyEnds != 0 && b.mem.KeyEnds-now < day)
	b.watch(now)
	b.tell()
}

// tell puts a call of the user's account into the journal and on the desktop, once.
// Its end is no message.
func (b *Bot) tell() {
	if b.trouble != "" {
		b.mem.Call.Withdraw() // nobody should send to an account that the bot cannot use
	}
	if c := &b.mem.Call; c.Stands() && c.At != b.mem.CallTold {
		b.mem.CallTold = c.At
		text := b.callText(c.XMR)
		b.note(store.Notice, "bot", "call", text)
		b.alert(text) // the user asked for calls, so this one must be seen
		b.save()
	}
}

// stuck says what is wrong with the key, and what that means for the orders.
func (b *Bot) stuck() string {
	n := 0
	for _, o := range b.acc.Open() {
		if !o.Refused {
			n++
		}
	}
	if n > 0 {
		return fmt.Sprintf("%s Until then nobody can take down the orders that rest there (%d) or hedge what they buy. You can cancel them yourself at Hyperliquid.", b.trouble, n)
	}
	return b.trouble
}

func (b *Bot) everyMinute(now int64) {
	b.spells(now)
	b.store.Lapse(now, lapsed)
	fees := b.e.Main.Venue.Rates()
	if fees != (core.Fees{}) {
		b.mem.Fees = fees
	}
	latency, seen := b.delays()
	for _, t := range b.e.Traders {
		if v, ok := t.Venue.(*paper.Account); ok {
			v.Fees, v.Seen, v.Latency = b.mem.Fees, seen, latency
		}
	}
	if b.shadow != nil {
		b.shadow.Delays(latency, seen)
	}
	b.record(now)
	b.compare(now)
	// Once a day the agent tells the user how it goes.
	if t := time.UnixMilli(now); b.mem.Harness != "" && t.Hour() >= 9 && b.mem.Reported != t.Format(time.DateOnly) {
		if b.wake("Write the daily report.") {
			b.mem.Reported = t.Format(time.DateOnly)
		}
	}
	if text := b.keyEnds(now); text != "" {
		times := 1
		if b.mem.KeyEnds-now < 3*day {
			times = 2
		}
		if b.mem.KeyTold < times {
			b.mem.KeyTold = times
			b.note(store.Urgent, "bot", "trouble", text)
		}
	}
	if d := now / day; d != b.mem.Thinned {
		b.mem.Thinned = d
		b.store.Thin(now)
	}
	b.save()
}

// delays are what paper orders must live with: how long an order travels, and how
// late we learn of a trade, ms. An order travels as long as a book does, and then
// waits for a block.
func (b *Bot) delays() (latency, seen int64) {
	seen = int64(math.Min(math.Max(b.lag, 100), 2000))
	return seen + 100, seen
}

// record adds this minute to the history. The paper account goes on beside a live one,
// so its history does too.
func (b *Bot) record(now int64) {
	m := b.e.Market
	if m.Problem() != "" {
		return
	}
	worth := b.paper.Score.Profit(b.paper.Equity(m)) - b.alone.Score.Profit(b.alone.Equity(m))
	add := func(mode string, t *engine.Trader) {
		profit := t.Score.Profit(t.Equity(m))
		b.store.AddPoint(store.Point{Time: now / minute * minute, Mode: mode, Profit: profit, Alone: profit - worth,
			XMR: m.Price(), Premium: m.Fast, Held: t.Venue.Balance().HXMR * m.Worth()})
	}
	add(Paper, b.paper)
	if b.acc != nil && b.acc.Ready() {
		add(Live, b.e.Main)
	}
}

// compare looks up what the profit was a day and a week ago. Before the books of this
// mode began there was none.
func (b *Bot) compare(now int64) {
	b.dayAgo = b.store.ProfitAt(b.mem.Mode, b.mem.Since, now-day)
	b.weekAgo = b.store.ProfitAt(b.mem.Mode, b.mem.Since, now-7*day)
}

// first is how much of the budget a live account uses on its first day.
func first(budget float64) float64 { return math.Max(budget/4, math.Min(budget, engine.MinBudget)) }

// budget keeps the accounts at the size that the user set, or less when the live
// account is smaller than that.
func (b *Bot) budget(now int64) {
	want := b.mem.Controls.Budget
	if b.acc != nil {
		if !b.acc.Ready() {
			return
		}
		if have := b.e.Main.Equity(b.e.Market); have < 0.98*want {
			want = math.Max(have, engine.MinBudget)
		}
	}
	// Small changes are not worth a new set of orders.
	if want == b.mem.Controls.Budget || math.Abs(want/b.scale-1) > 0.05 {
		b.scale = want
	}
	for _, t := range b.e.Traders {
		t.Resize(b.e.Market, b.scale)
	}
	if b.acc != nil {
		b.e.Main.Params.Budget = b.uses(b.scale, now)
	}
}

// uses is how much of a budget the live account may use now.
func (b *Bot) uses(budget float64, now int64) float64 {
	if now-b.mem.LiveAt < day {
		return first(budget)
	}
	return budget
}

func (b *Bot) filled(t *engine.Trader, f core.Fill) {
	if t != b.e.Main {
		return
	}
	b.missed.add(f)
	worth := b.e.Market.Worth()
	if f.Coin == core.XMR {
		worth = b.e.Market.Price()
	}
	b.store.AddFill(store.Fill{Mode: b.mem.Mode, Fill: f, Gain: f.Side.F() * f.Sz * (worth - f.Px)})
}

// save writes the memory down.
func (b *Bot) save() {
	m := &b.mem
	m.Holds, m.Guard, m.Purse = b.e.Holds, b.e.Guard.Memory(), b.e.Purse.Memory()
	if b.e.Market.Problem() == "" {
		m.Market = b.e.Market.Memory()
	}
	m.Ladder = *b.e.Ladder
	for _, t := range b.e.Traders {
		if v, ok := t.Venue.(*paper.Account); ok {
			m.Twins[t.Name] = twin{t.Params.Budget, v.Save(), t.Save()}
		}
	}
	if b.acc != nil { // also without a working key: a person may just have reset the losses
		m.LiveBooks, m.LiveUpTo, m.Real = b.e.Main.Save(), b.acc.Memory(), b.shadow.Tally
	}
	b.broken = b.store.Put("bot", m)
}

// unsaved says why a restart would forget something, or nil.
func (b *Bot) unsaved() error {
	if b.broken != nil {
		return b.broken
	}
	return b.store.Err()
}

// change runs something in the loop that must survive a restart, and waits until it is
// in the file.
func (b *Bot) change(ctx context.Context, f func() error) error {
	var broken error
	if err := b.do(ctx, func() error {
		err := f()
		broken = b.broken
		return err
	}); err != nil {
		return err
	}
	if broken == nil {
		broken = b.store.Flush()
	}
	if broken != nil {
		return fmt.Errorf("that is done, but the bot cannot write it to its disk (%w), so a restart would forget it", broken)
	}
	return nil
}

// quit ends everything in good order.
func (b *Bot) quit() {
	b.note(store.Info, "bot", "start", "WagyuBot stopped.")
	b.save() // before the live account goes; what is filled after this is booked at the next start
	if b.acc != nil {
		if err := b.pull(); err != nil {
			do := "Run wagyubot service start, which takes them down, or cancel them there yourself."
			if errors.Is(err, live.ErrKey) {
				do = "Cancel them there yourself."
			}
			b.note(store.Urgent, "bot", "trouble", "The bot has stopped but could not take its orders down ("+err.Error()+"). They rest at Hyperliquid and nobody hedges them. "+do)
		}
	}
	// The user must hear of that, so give the message the time to appear.
	told := make(chan struct{})
	go func() { b.alerts.Wait(); close(told) }()
	select {
	case <-told:
	case <-time.After(5 * time.Second):
	}
}

// note writes a line in the journal. An urgent one is also shown on the desktop, without
// what more says: a headline is a publisher's own words, which there would read as the
// bot's.
func (b *Bot) note(l store.Level, who, kind, text string, more ...string) {
	line := strings.Join(append([]string{text}, more...), " ")
	e := b.store.Log(store.Entry{Time: b.now(), Level: l, Who: who, Kind: kind, Text: line})
	b.latest = e.ID
	if l == store.Urgent {
		b.alert(text)
	}
}

// alert shows a text on the desktop.
func (b *Bot) alert(text string) {
	if b.opt.Alert != nil {
		b.alerts.Go(func() { b.opt.Alert(text) })
	}
}

// watch writes down what changed by itself: alarms, the ladder and the phase.
func (b *Bot) watch(now int64) {
	active := map[string]bool{}
	for _, a := range append(b.e.Guard.Alarms(), b.e.Purse.Alarms()...) {
		active[a.Key] = true
		old, known := b.alarms[a.Key]
		b.alarms[a.Key] = a
		if known && old.Latched == a.Latched || a.Key == "data" {
			continue
		}
		l := store.Level(levelOf(a))
		switch a.Key {
		case "fast":
			l = store.Info
		case "disk":
			l = store.Urgent
		}
		b.note(l, "bot", "alarm", a.Text)
		if !slices.Contains([]string{"fast", "margin", "day", "disk", "key"}, a.Key) {
			b.wake("The alarm \"" + a.Key + "\" went off.")
		}
	}
	for k := range b.alarms {
		if !active[k] {
			if k != "data" && k != "fast" {
				b.note(store.Info, "bot", "alarm", "Over: "+b.alarms[k].Text)
			}
			delete(b.alarms, k)
		}
	}

	if l := b.e.Ladder; l.At != b.mem.Ladder.At || l.Rest != b.mem.Ladder.Rest {
		if b.mem.Ladder.Rungs != nil {
			switch {
			case l.Rest && !b.mem.Ladder.Rest:
				b.note(store.Notice, "bot", "ladder", "At no distance does trading pay at the moment. The bot rests and keeps testing on paper.")
			case !l.Rest && b.mem.Ladder.Rest:
				b.note(store.Notice, "bot", "ladder", "Trading pays again, so the bot is back.")
			case !l.Rest:
				b.note(store.Info, "bot", "ladder", fmt.Sprintf("Orders now stand %g swings from the fair price. On paper, the estimate for that distance is %+.0f bps of the budget a day.", l.Edge(), l.Rungs[l.At].Pay()))
			}
		}
		b.mem.Ladder = *l
	}

	if p := b.State().Phase; p != b.phase {
		b.phase, b.phaseAt = p, now
	}
	// Only what lasts is worth a line.
	if b.phase != b.told && now-b.phaseAt > 2*minute {
		switch s := b.State(); {
		case b.phase == Blind && b.trouble != "": // the journal has that already
		case b.phase == Blind && s.loose():
			b.note(store.Urgent, "bot", "trouble", s.Headline)
		case b.phase == Blind:
			b.note(store.Notice, "bot", "trouble", s.Headline)
		case b.told == Blind && s.Mode == Live:
			b.note(store.Notice, "bot", "trouble", "The bot sees the market and its account again. Its old orders are down.")
		case b.told == Blind:
			b.note(store.Notice, "bot", "trouble", "The bot sees the market again.")
		}
		b.told = b.phase
	}
}

// publish shows a new state to everybody.
func (b *Bot) publish(now int64) {
	b.state.Store(b.build(now))
	b.mu.Lock()
	for c := range b.watchers {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	b.mu.Unlock()
}

// State is the latest state. Nobody may change it.
func (b *Bot) State() *State { return b.state.Load() }

// Store gives read access to the history.
func (b *Bot) Store() *store.Store { return b.store }

// Watch returns a channel that gets a value when there is a new state. Call the
// function when done.
func (b *Bot) Watch() (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	b.mu.Lock()
	b.watchers[c] = true
	b.mu.Unlock()
	return c, func() {
		b.mu.Lock()
		delete(b.watchers, c)
		b.mu.Unlock()
	}
}

// ErrStarting means that the bot cannot take commands yet.
var ErrStarting = errors.New("WagyuBot is still connecting to Hyperliquid. Try again in a moment")

// started waits for the loop. From then on the markets are known and do not change.
func (b *Bot) started(ctx context.Context) error {
	select {
	case <-b.ready:
		return nil
	case <-time.After(5 * time.Second):
		return ErrStarting
	case <-ctx.Done():
		return ctx.Err()
	}
}

// do runs a command in the loop and waits for it. When it returns, the published
// state shows the result.
func (b *Bot) do(ctx context.Context, f func() error) error {
	if err := b.started(ctx); err != nil {
		return err
	}
	res := make(chan error, 1)
	select {
	case b.cmds <- func() {
		err := f()
		b.publish(b.now())
		res <- err
	}:
		return <-res
	case <-b.ctx.Done():
		return errors.New("WagyuBot is shutting down")
	case <-ctx.Done():
		return ctx.Err()
	}
}
