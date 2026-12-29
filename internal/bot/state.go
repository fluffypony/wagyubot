package bot

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/risk"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// State is everything the bot shows about itself. It is made new every second, and
// the dashboard, the command line and the agent all read this one document. Money is
// in USD, times are Unix ms, premiums and distances are in bps (0.01%).
type State struct {
	Version  string `json:"version"`
	Time     int64  `json:"time"`
	Mode     string `json:"mode"`  // paper or live
	Since    int64  `json:"since"` // when this account's books began
	Phase    Phase  `json:"phase"`
	Headline string `json:"headline"` // one sentence: what the bot does now, and why

	Controls engine.Controls `json:"controls"`
	Money    Money           `json:"money"`
	Market   Market          `json:"market"`
	Orders   []Quote         `json:"orders"`
	Limits   []Limit         `json:"limits"` // everything that holds the bot back now, strictest first
	Ladder   Ladder          `json:"ladder"`
	// Real says how the real orders fill next to the simulated ones. It is "" until a
	// live account has traded enough to tell.
	Real    string   `json:"real,omitempty"`
	Helpers Helpers  `json:"helpers"`
	Agent   AgentUse `json:"agent"`
	// Calls are the calls for Monero.
	Calls Calls `json:"calls"`
	// Forecasts are what the rule and the agent expect of Monero, and what came of it.
	Forecasts Forecasts `json:"forecasts"`
	// Silent are the news sources that do not answer.
	Silent []Silent `json:"silent"`
	// Unsure is set while Hyperliquid has not confirmed which of the bot's orders rest
	// there. Those in Orders may, and so may others.
	Unsure bool `json:"unsure,omitempty"`
	// Full is when a live account may use its whole budget; 0 when it does already.
	Full int64 `json:"full,omitempty"`
	// Needs lists what only a person can do, most urgent first. Usually it is empty.
	Needs []Need `json:"needs"`
	// Latest is the number of the newest journal entry, to ask for what comes after it.
	Latest int64 `json:"latest"`
	// Drain says that a person turns a coin into USDC, and how far that is. It is absent
	// while there has been no such order.
	Drain *drain.Summary `json:"drain,omitempty"`
}

// Silent is a news source that does not answer, and since when.
type Silent struct {
	Source string `json:"source"`
	Since  int64  `json:"since"`
}

// Unheard names the news sources that do not answer, or is "".
func (s *State) Unheard() string {
	var names []string
	for _, x := range s.Silent {
		names = append(names, core.Plain(x.Source, 40))
	}
	if n := len(names); n > 1 {
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return strings.Join(names, "")
}

// loose says that orders may rest that the bot does not want.
func (s *State) loose() bool { return s.Unsure || s.Phase == Blind && len(s.Orders) > 0 }

// Phase is the bot's situation in one word.
type Phase string

// The phases.
const (
	Starting Phase = "starting" // no market data yet, or still learning from it
	Trading  Phase = "trading"  // orders on both sides
	Careful  Phase = "careful"  // trades, but something holds it back
	Resting  Phase = "resting"  // no distance pays at the moment
	Paused   Phase = "paused"   // a rule, the agent or the news keeps the orders away
	Stopped  Phase = "stopped"  // the user stopped it
	Leaving  Phase = "leaving"  // sells its HXMR
	Blind    Phase = "blind"    // no prices, or no access to the account
)

// Money is the account.
type Money struct {
	Account string `json:"account,omitempty"` // address, in live mode
	// Known is false until the bot has seen prices and what the account holds. Until
	// then only the budget and the limits mean something.
	Known  bool    `json:"known"`
	Equity float64 `json:"equity"`
	Start  float64 `json:"start"`  // put in, minus taken out
	Profit float64 `json:"profit"` // since the start, after all fees
	Day    float64 `json:"day"`    // over the last 24 hours
	Week   float64 `json:"week"`
	Parts  Parts   `json:"parts"` // where the profit came from; they add up to it

	USDC    float64 `json:"usdc"`
	HXMR    float64 `json:"hxmr"`
	HXMRUSD float64 `json:"hxmrUsd"`
	Perp    float64 `json:"perp"` // XMR, negative is short: the hedge
	Bare    float64 `json:"bare"` // USD exposed to the Monero price, positive when long

	Budget float64 `json:"budget"` // what the bot uses now; less than the control on the first live day
	Cap    float64 `json:"cap"`    // most HXMR it may hold: what is gone if HXMR becomes worthless
	Room   float64 `json:"room"`   // how far Monero can move before the hedge is liquidated, as a fraction; 0 without a hedge

	DayLoss      float64 `json:"dayLoss"` // below the best moment of the last 24 hours
	DayLossMax   float64 `json:"dayLossMax"`
	TotalLoss    float64 `json:"totalLoss"` // below the best moment ever
	TotalLossMax float64 `json:"totalLossMax"`

	Volume  float64   `json:"volume"`
	Fills   int       `json:"fills"`
	Hedges  int       `json:"hedges"`
	Actions int64     `json:"actions"` // how many more changes of orders the exchange allows
	Fees    core.Fees `json:"fees"`
}

// Parts explains the profit.
type Parts struct {
	Capture float64 `json:"capture"` // what the fills gained against the market price of that moment
	Premium float64 `json:"premium"` // HXMR held while its premium over Monero moved
	Price   float64 `json:"price"`   // Monero price moves on what was not hedged
	Hedge   float64 `json:"hedge"`   // price paid for hedges
	Funding float64 `json:"funding"` // received on the hedge
	Fees    float64 `json:"fees"`    // negative
}

// Market is Wagyu's HXMR market next to Monero.
type Market struct {
	Ready   bool    `json:"ready"`
	XMR     float64 `json:"xmr"`  // Monero on the perp market
	Fair    float64 `json:"fair"` // what one HXMR should cost: Monero and the usual premium
	Bid     float64 `json:"bid"`
	Ask     float64 `json:"ask"`
	Premium float64 `json:"premium"` // of HXMR over Monero now
	Usual   float64 `json:"usual"`   // the same over the last half day
	Swing   float64 `json:"swing"`   // how much it moves in a minute
	Volume  float64 `json:"volume"`  // HXMR traded in 24 hours, USD
	Funding float64 `json:"funding"` // what shorts receive a year, as a fraction
	Gap     float64 `json:"gap"`     // Hyperliquid's Monero price against other exchanges
	Venues  int     `json:"venues"`  // how many of them we can see
	// Bridge is nil while unknown.
	Bridge *Bridge `json:"bridge"`
	Wagyu  string  `json:"wagyu"` // problem on Wagyu's status page, or ""
	Notice string  `json:"notice,omitempty"`
	// Bids and Asks are the best prices of others, as [price, HXMR].
	Bids [][2]float64 `json:"bids"`
	Asks [][2]float64 `json:"asks"`
}

// Bridge says whether HXMR can be made from and turned into Monero.
type Bridge struct {
	Deposit  bool    `json:"deposit"`
	Withdraw bool    `json:"withdraw"`
	Fee      float64 `json:"fee"`   // to withdraw, as a fraction
	Least    float64 `json:"least"` // the least XMR that it takes
}

// Quote is one of our resting orders.
type Quote struct {
	Side  string  `json:"side"` // buy or sell
	Px    float64 `json:"px"`
	Sz    float64 `json:"sz"`
	USD   float64 `json:"usd"`
	Away  float64 `json:"away"`  // distance from the fair price in bps
	Earns float64 `json:"earns"` // USD when it fills and the premium goes back to usual, after the fees of the fill and its hedge
	Exit  bool    `json:"exit,omitempty"`
}

// Limit is one reason why the bot holds back.
type Limit struct {
	ID    int64  `json:"id,omitempty"` // set when it can be released
	From  string `json:"from"`         // rule, you, agent or news
	Kind  string `json:"kind"`         // careful, no_buying, pause or sell
	Text  string `json:"text"`
	Since int64  `json:"since"`
	Until int64  `json:"until,omitempty"`
	// Stays means that it lasts until a person clears it.
	Stays bool   `json:"stays,omitempty"`
	News  string `json:"news,omitempty"` // the item behind it
}

// Ladder shows which distance pays.
type Ladder struct {
	Rungs []Rung `json:"rungs"`
	At    int    `json:"at"`   // the one in use
	Rest  bool   `json:"rest"` // none pays enough, so the bot waits
}

// Rung is one paper account of the edge ladder.
type Rung struct {
	Edge  float64 `json:"edge"` // in swings
	Away  float64 `json:"away"` // the same now, with the fees, in bps from the fair price
	Pays  float64 `json:"pays"` // bps of the budget a day, recent days count most
	Fills int     `json:"fills"`
}

// Helpers compares two paper accounts that differ only in one thing: one obeys the
// agent and the news, the other does not.
type Helpers struct {
	Since int64   `json:"since"`
	With  float64 `json:"with"`
	Alone float64 `json:"alone"`
	Worth float64 `json:"worth"` // With - Alone
}

// Calls is the call for Monero: what a paper account that follows its own calls has
// got from them, and the call that stands for the user's account.
type Calls struct {
	Since    int64   `json:"since"`    // when the paper record began
	Made     int     `json:"made"`     // calls of the paper account
	Followed int     `json:"followed"` // of those, how many it followed
	XMR      float64 `json:"xmr"`      // Monero that it sent
	// Earned is what that brought in USD: its profit less that of the paper account
	// without calls, with the Monero counted at its worth on the perp when it arrived.
	Earned float64 `json:"earned"`
	// Arrival is the part of Earned that was there when the Monero arrived, because HXMR
	// traded above Monero then. The rest came after, and can be negative.
	Arrival float64 `json:"arrival"`
	// Missing says what keeps the user's account from being called, or is empty.
	Missing []string `json:"missing"`
	// Now is the call that stands for the user's account, or nil.
	Now *CallNow `json:"now,omitempty"`
}

// CallNow is a call that stands for the user's account.
type CallNow struct {
	Text    string  `json:"text"` // all of it in words for the user
	XMR     float64 `json:"xmr"`  // the most that it asks for
	USD     float64 `json:"usd"`  // the same on the perp market
	Premium float64 `json:"premium"`
	Usual   float64 `json:"usual"`
	Since   int64   `json:"since"`
	Until   int64   `json:"until"` // at the latest
}

// AgentUse is what the AI agent did.
type AgentUse struct {
	Name  string `json:"name,omitempty"` // how it introduced itself
	Seen  int64  `json:"seen,omitempty"`
	Calls int    `json:"calls"` // in 24 hours
	// Held is how many minutes of the last 24 hours the agent kept the bot from trading
	// normally, and HeldMax how many it may.
	Held    int `json:"held"`
	HeldMax int `json:"heldMax"`
	// Wakes is the harness that the bot starts by itself, or "". Can lists those that it
	// found on this computer.
	Wakes string    `json:"wakes"`
	Can   []Harness `json:"can"`
}

// Need is something that only a person can do.
type Need struct {
	Kind string `json:"kind"` // clear, key, account, disk, swap, upgrade or agent
	Text string `json:"text"`
}

// Kinds of limits, from the mildest to the strictest.
const (
	KindCareful  = "careful"
	KindNoBuying = "no_buying"
	KindPause    = "pause"
	KindSell     = "sell"
)

// kinds is what each of them does.
var kinds = map[string]strategy.Limits{
	KindCareful:  {Wider: 0.5, Shrink: 0.5},
	KindNoBuying: {NoBids: true},
	KindPause:    {Pause: true},
	KindSell:     {Exit: strategy.Orderly},
}

// kindOf names the strictest thing that a limit does.
func kindOf(l strategy.Limits) string {
	switch {
	case l.Exit != strategy.Stay:
		return KindSell
	case l.Pause:
		return KindPause
	case l.NoBids || l.NoAsks:
		return KindNoBuying
	}
	return KindCareful
}

const bookLevels = 14

// build makes the state. It runs in the loop.
func (b *Bot) build(now int64) *State {
	e, m := b.e, b.e.Market
	t := e.Main
	bal, price, fair := t.Venue.Balance(), m.Price(), m.Fair()
	s := &State{Version: b.opt.Version, Time: now, Mode: b.mem.Mode, Since: b.mem.Since, Controls: b.mem.Controls, Latest: b.latest}

	loss := b.mem.Controls.Losses()
	s.Money = Money{Account: b.mem.Account, Budget: t.Params.Budget, Cap: t.Params.Cap * t.Params.Budget,
		DayLossMax: loss.Day * t.Params.Budget, TotalLossMax: loss.Total * t.Params.Budget}
	// While a live account is read again, what it held a moment ago is still the best answer.
	if price > 0 && t.Venue.Known() {
		equity, l, x := t.Equity(m), t.Ledger, &s.Money
		x.Known, x.Equity, x.Start, x.Profit = true, equity, t.Score.USD, t.Score.Profit(equity)
		x.Day, x.Week = x.Profit-b.dayAgo, x.Profit-b.weekAgo
		x.Parts = Parts{Capture: l.Capture, Premium: l.Premium, Price: l.Price, Hedge: l.Hedge, Funding: l.Funding, Fees: l.Fees}
		x.USDC, x.HXMR, x.HXMRUSD, x.Perp, x.Bare = bal.USDC, bal.HXMR, bal.HXMR*m.Worth(), bal.Perp, bal.Delta()*price
		x.DayLoss, x.TotalLoss = t.Score.Losses(x.Profit)
		x.Volume, x.Fills, x.Hedges, x.Actions, x.Fees = l.Volume, l.Fills, l.Hedges, t.Venue.Quota(), t.Venue.Rates()
		if room := engine.Room(bal, price); !math.IsInf(room, 0) {
			x.Room = room
		}
	}
	s.Unsure = b.acc != nil && (!b.acc.Sure() || b.mayRest)

	gap, venues := m.Gap()
	s.Market = Market{
		Ready: m.Problem() == "", XMR: price, Fair: fair, Bid: m.Spot.Bid(), Ask: m.Spot.Ask(), Premium: m.Fast, Usual: m.Slow, Swing: m.Swing(),
		Volume: m.SpotVolume, Funding: m.Ctx.Funding * 24 * 365, Gap: gap, Venues: venues, Wagyu: m.Status.Problem, Notice: m.Status.Notice,
		Bids: levels(m.Spot.Bids), Asks: levels(m.Spot.Asks),
	}
	if g := m.Bridge; g != nil {
		s.Market.Bridge = &Bridge{Deposit: g.CanDeposit, Withdraw: g.CanWithdraw, Fee: g.WithdrawFee, Least: g.MinXMR}
	}

	s.Orders = []Quote{}
	cost := t.Venue.Rates().SpotMaker + strategy.HedgeCost(t.Venue.Rates())
	for _, o := range t.Venue.Open() {
		if o.Coin != core.HXMR || o.Tif != core.PostOnly || o.Refused || fair == 0 {
			continue
		}
		s.Orders = append(s.Orders, Quote{Side: o.Side.String(), Px: o.Px, Sz: o.Sz, USD: o.Px * o.Sz, Away: core.Bps(math.Abs(o.Px/fair - 1)),
			Earns: o.Sz * (o.Side.F()*(fair-o.Px) - cost*o.Px), Exit: o.Slot == "x"})
	}
	slices.SortFunc(s.Orders, func(a, b Quote) int { return cmp.Compare(b.Px, a.Px) })

	s.Limits = b.limits()
	s.Ladder = b.ladder()
	s.Real = b.real()
	if price > 0 {
		s.Helpers = Helpers{Since: b.mem.Born, With: b.paper.Score.Profit(b.paper.Equity(m)), Alone: b.alone.Score.Profit(b.alone.Equity(m))}
		s.Helpers.Worth = s.Helpers.With - s.Helpers.Alone
	}
	s.Calls = b.calls()
	s.Agent = b.agentUse(now)
	s.Forecasts = b.forecasts()
	s.Silent = append([]Silent{}, b.silent...)
	s.Drain = b.drain.Summary()
	s.Needs = b.needs(now)
	if b.mem.Mode == Live && now-b.mem.LiveAt < day {
		s.Full = b.mem.LiveAt + day
	}
	s.Phase, s.Headline = b.describe(s)
	return s
}

// calls is the record of the calls, and the one that stands.
func (b *Bot) calls() Calls {
	m, w := b.e.Market, b.e.CallTwin
	out := Calls{Since: w.Since, Made: w.Call.Made, Followed: w.Followed, XMR: w.XMR, Earned: w.Earned(m), Arrival: w.Premium, Missing: []string{}}
	missing := func(format string, a ...any) { out.Missing = append(out.Missing, fmt.Sprintf(format, a...)) }
	if !b.mem.Controls.Calls {
		missing("Calls are off. Only you can turn them on.")
	}
	if w.Followed < engine.Proof {
		missing("The paper account has followed %d of the %d calls that it must follow first.", w.Followed, engine.Proof)
	}
	if w.Followed > 0 && m.Price() > 0 && out.Earned <= 0 {
		missing("On paper, the calls that were followed have earned nothing so far (%+.2f dollars).", out.Earned)
	}
	if b.mem.Mode != Live {
		missing("The bot trades on paper. It calls only for an account with real money.")
	}
	if p := b.e.Main.Params; p.Cap*p.Budget <= engine.MinCall {
		missing("The bot may hold at most %.0f dollars of HXMR now, and a call asks for more than %d.", p.Cap*p.Budget, engine.MinCall)
	}
	if c := &b.mem.Call; b.mem.Mode == Live && b.trouble == "" && c.Stands() {
		out.Now = &CallNow{Text: b.callText(c.XMR), XMR: c.XMR, USD: c.XMR * m.Price(), Premium: m.Fast, Usual: m.Slow,
			Since: c.At, Until: c.At + b.e.Rule.Cool}
	}
	return out
}

// callText says what a call asks for, and what it is not.
func (b *Bot) callText(xmr float64) string {
	return fmt.Sprintf("HXMR trades %.2f%% above Monero and the bot has little or none to sell. If you want to sell some Monero anyway, it can take up to %.2f XMR now. "+
		"This sells your Monero. The bot sells it for USDC when buyers take its orders, and the price then can be lower than now.", b.e.Market.Fast/100, xmr)
}

func levels(l []core.Level) [][2]float64 {
	out := make([][2]float64, 0, bookLevels)
	for _, x := range l[:min(len(l), bookLevels)] {
		out = append(out, [2]float64{x.Px, x.Sz})
	}
	return out
}

// limits lists what holds the main account back, strictest first.
func (b *Bot) limits() []Limit {
	out := []Limit{}
	alarms := b.e.Guard.Alarms()
	for _, a := range append(alarms, b.e.Purse.Alarms()...) {
		if a.Key == "data" {
			continue // the phase says it
		}
		out = append(out, Limit{From: "rule", Kind: kindOf(a.Limits), Text: a.Text, Since: a.Since, Stays: a.Latched})
	}
	if b.e.Asleep {
		out = append(out, Limit{From: "rule", Kind: KindPause, Text: "The computer is going to sleep.", Since: b.sleptAt.UnixMilli()})
	}
	if b.e.Sending {
		out = append(out, Limit{From: "rule", Kind: KindPause, Text: "You are taking out Monero. The bot places nothing until the HXMR has left, or you cancel.", Since: b.e.SendingSince()})
	}
	for _, h := range b.e.Holds {
		out = append(out, Limit{ID: h.ID, From: h.From, Kind: h.Kind, Text: h.Text, Since: h.Since, Until: h.Until, News: h.News})
	}
	order := map[string]int{KindSell: 0, KindPause: 1, KindNoBuying: 2, KindCareful: 3}
	slices.SortStableFunc(out, func(a, b Limit) int { return order[a.Kind] - order[b.Kind] })
	return out
}

func (b *Bot) ladder() Ladder {
	l, m := b.e.Ladder, b.e.Market
	out := Ladder{At: l.At, Rest: l.Rest}
	fees := b.e.Main.Venue.Rates()
	for i, r := range l.Rungs {
		out.Rungs = append(out.Rungs, Rung{Edge: r.Edge, Away: strategy.Away(m, fees, r.Edge), Pays: r.Pay(), Fills: l.Traders[i].Ledger.Fills})
	}
	return out
}

// real is the sentence about the live orders, or "".
func (b *Bot) real() string {
	if b.mem.Mode != Live {
		return ""
	}
	t := b.mem.Real
	if b.shadow != nil {
		t = b.shadow.Tally
	}
	share, orders, ok := t.Share(b.now())
	if !ok {
		return ""
	}
	return fmt.Sprintf("Real orders got %.0f%% of the fills that the simulation expected (%d orders).", 100*share, orders)
}

// describe finds the phase and one sentence for it.
func (b *Bot) describe(s *State) (Phase, string) {
	money := "Paper money."
	if s.Mode == Live {
		money = "Real money."
	}
	if b.trouble != "" {
		return Blind, b.stuck()
	}
	p := b.e.Market.Problem()
	old := s.Unsure || s.Mode == Live && len(s.Orders) > 0 // may rest although the bot cannot trade
	stopped := slices.ContainsFunc(s.Limits, func(l Limit) bool { return l.From == engine.You && (l.Kind == KindPause || l.Kind == KindSell) })
	leaving := len(s.Limits) > 0 && s.Limits[0].Kind == KindSell && s.Money.HXMRUSD > core.MinOrderUSD
	if b.e.Sending && !stopped && !b.e.Asleep {
		return Paused, "No orders while you take out Monero. They come back when the HXMR has left, or when you cancel."
	}
	switch {
	case !b.e.Asleep:
	case b.mayRest:
		return Blind, "The computer is going to sleep, and Hyperliquid has not confirmed that the bot's orders are down."
	case stopped:
	case len(s.Orders) > 0:
		return Paused, "The computer is going to sleep. The bot takes its orders down."
	default:
		return Paused, "No orders while the computer sleeps. They come back when it is awake."
	}
	if p == market.OneSided && !s.Unsure { // no quotes, but hedges and sales go on where somebody trades
		t := b.e.Main
		switch {
		case leaving && strategy.Sell(b.e.Market, t.Venue.Balance(), b.grids(), t.Limits.Exit, 0) != nil:
			return Leaving, "Selling the HXMR. " + s.Limits[0].Text
		case leaving:
			return Paused, "The sale of the HXMR waits: " + p + ". It goes on as soon as it can."
		case !stopped:
			return Paused, "No quotes: " + p + ". They come back by themselves. The hedge goes on where it can."
		}
	}
	switch {
	case p != "" && !b.learned:
		return Starting, "Getting ready: " + p + "."
	case (p == "" || p == market.OneSided) && !s.Unsure: // it can trade
	case old && stopped:
		return Blind, "You stopped the bot, but Hyperliquid has not confirmed yet that its orders are down. It keeps trying."
	case p == "":
		return Blind, "Reading the account from Hyperliquid. No orders until the bot knows what is there."
	case old:
		return Blind, "Cannot trade: " + p + ". Hyperliquid has not confirmed yet that the old orders are down."
	case !stopped || leaving:
		return Blind, "No orders: " + p + ". They come back by themselves."
	}
	if len(s.Limits) > 0 {
		l := s.Limits[0]
		switch {
		case leaving:
			return Leaving, "Selling the HXMR. " + l.Text
		case (l.Kind == KindSell || l.Kind == KindPause) && l.From == engine.You && len(s.Orders) > 0:
			return Stopped, "Stopped by you. Its orders are on their way down."
		case (l.Kind == KindSell || l.Kind == KindPause) && l.From == engine.You:
			return Stopped, "Stopped by you. It keeps watching, and trades again when you say so."
		case l.Kind == KindSell, l.Kind == KindPause:
			return Paused, "No orders. " + l.Text
		}
	}
	if s.Ladder.Rest {
		return Resting, "Resting: at no distance does trading pay enough right now. It checks every hour. " + money
	}
	if len(s.Limits) > 0 {
		return Careful, s.Limits[0].Text
	}
	buys, sells := 0, 0
	near := math.Inf(1)
	for _, o := range s.Orders {
		if o.Side == "buy" {
			buys++
		} else {
			sells++
		}
		near = math.Min(near, o.Away)
	}
	switch {
	case b.mem.Call.Coming && buys == 0:
		return Trading, "Buying no HXMR while your Monero is on its way. " + money
	case buys > 0 && sells > 0:
		return Trading, fmt.Sprintf("Quoting both sides of HXMR, the nearest order %.0f bps from the fair price. %s", near, money)
	case buys > 0:
		return Trading, fmt.Sprintf("Bidding for HXMR %.0f bps below the fair price. It sells once it has some. %s", near, money)
	case sells > 0:
		return Trading, fmt.Sprintf("Holds as much HXMR as it may and offers it %.0f bps above the fair price. %s", near, money)
	}
	return Trading, "Placing its orders. " + money
}

// needs lists what a person has to do.
func (b *Bot) needs(now int64) []Need {
	out := []Need{}
	for _, a := range append(b.e.Guard.Latched(), b.e.Purse.Latched()...) {
		out = append(out, Need{"clear", a.Text})
	}
	if b.trouble != "" {
		out = append(out, Need{"account", b.stuck()})
	}
	if err := b.unsaved(); err != nil {
		out = append(out, Need{"disk", fmt.Sprintf("The bot cannot write to its disk (%v). Make some room. Until then it places no orders, and a restart would forget what has changed.", err)})
	}
	if text := b.unwatched(); text != "" {
		out = append(out, Need{"sleep", text})
	}
	if text := b.keyEnds(now); text != "" {
		out = append(out, Need{"key", text})
	}
	if d := b.drain.Summary(); d != nil && d.Needs {
		out = append(out, Need{"swap", d.Need()})
	}
	if b.newer != "" {
		out = append(out, Need{"upgrade", fmt.Sprintf("Version %s is out. Run: wagyubot upgrade", b.newer)})
	}
	return out
}

// keyEnds says when the key of the live account ends, or nothing while that is far away.
func (b *Bot) keyEnds(now int64) string {
	left := b.mem.KeyEnds - now
	if b.mem.Mode != Live || b.mem.KeyEnds == 0 || left > 14*day {
		return ""
	}
	ends := "ends within a day"
	switch days := left / day; {
	case left <= 0:
		ends = "has ended"
	case days == 1:
		ends = "ends in 1 day"
	case days > 1:
		ends = fmt.Sprintf("ends in %d days", days)
	}
	return "The key that lets the bot trade " + ends + ". Approve a new one on the dashboard."
}

// level says how loudly a rule must be reported.
func levelOf(a risk.Alarm) int {
	if a.Latched || a.Limits.Exit != strategy.Stay {
		return 2
	}
	return 1
}
