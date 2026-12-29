package engine

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// Venue executes orders, on paper or for real.
type Venue interface {
	// Submit asks for changes. What came of them arrives later through Handle.
	Submit(now int64, acts []core.Action)
	// Handle shows the venue one event and returns what happened to our account.
	Handle(now int64, ev core.Event) []core.Event
	Open() []core.Order
	Balance() core.Balance
	Rates() core.Fees
	// Quota is how many more actions the exchange will take from us.
	Quota() int64
	// FundingPaid is the funding received since the start, in USD.
	FundingPaid() float64
	// Ready is false while the state of the account is not certain. Then nothing is sent.
	Ready() bool
	// Known is false until the venue has said once what the account holds.
	Known() bool
}

const (
	// reserve is the part of the action quota kept for hedges and exits.
	reserve = 500
	// slowly: an account without quota may still send one action in this time, ms, and
	// it may always cancel.
	slowly = 10_000
	// steady is what we may spend in an hour whatever the quota is. It is two thirds
	// of what an account without quota gets.
	steady = 240
	// loosest is how far the governor may go.
	loosest = 3
)

// Trader runs the strategy on one account.
type Trader struct {
	Name   string
	Params strategy.Params
	Venue  Venue
	Ledger Ledger
	Score  Score
	Quotes strategy.Quotes // the thinking behind the current orders
	Limits strategy.Limits // what held it back at the last decision
	// Bound traders obey the user's stops and the money rules of the main account.
	Bound bool
	// Supervised traders also obey the limits that the agent and the news set.
	Supervised bool
	// Follows makes the trader use the distance that the ladder finds best.
	Follows bool
	// Expects is set while Monero is on its way to the account. The trader then places no
	// bids: what they bought would leave more HXMR than it can hold or hedge.
	Expects bool

	// Mark starts every order ID of this trader, so that after a restart it finds the
	// orders it left behind.
	Mark string

	grids strategy.Grids
	id    byte
	seq   uint64

	exitSince int64
	funding   float64

	tol     float64 // tolerance multiplier, grows when actions run short
	tolAt   int64
	slowAt  int64   // last quote action while the quota was low
	sent    [60]int // actions per minute of the last hour
	minute  int64
	balance core.Balance
}

// NewTrader returns a trader. id keeps the order IDs of traders apart.
func NewTrader(name string, id byte, p strategy.Params, v Venue, g strategy.Grids) *Trader {
	return &Trader{Name: name, id: id, Params: p, Venue: v, Mark: PaperMark, grids: g, tol: 1, balance: v.Balance()}
}

// Saved is what must survive a restart besides the account itself.
type Saved struct {
	Ledger  Ledger       `json:"ledger"`
	Score   Score        `json:"score"`
	Balance core.Balance `json:"balance"`
}

// Save returns the books of the trader.
func (t *Trader) Save() Saved { return Saved{t.Ledger, t.Score, t.balance} }

// Load brings back saved books. For a live account the balance is what it was at the
// time, so that changes since then are explained and not counted as deposits.
func (t *Trader) Load(s Saved) {
	t.Ledger, t.Score, t.balance = s.Ledger, s.Score, s.Balance
	t.funding = t.Venue.FundingPaid()
}

// StartAt sets where the numbering of orders begins, so that no order ID is ever
// used twice, also after a restart.
func (t *Trader) StartAt(seq uint64) { t.seq = seq }

// Receive books HXMR that somebody sent to a paper account. It is money put in, not
// profit, as when a live account gets some. It reports whether the account can, now:
// without a price that can be used the HXMR would be booked at the wrong worth, and the
// next price would make the difference profit or loss.
func (t *Trader) Receive(m *market.Market, hxmr float64) bool {
	v, ok := t.Venue.(interface{ Deposit(hxmr float64) })
	if !ok || m.Problem() != "" {
		return false
	}
	t.Ledger.Mark(t.balance, m.Worth(), m.Price())
	before := t.Equity(m)
	v.Deposit(hxmr)
	t.balance = t.Venue.Balance()
	t.Score.USD += t.Equity(m) - before
	return true
}

// Resize gives a paper account another budget. Everything it holds grows or shrinks
// with it, and the difference counts as money put in or taken out, never as profit.
func (t *Trader) Resize(m *market.Market, budget float64) {
	v, ok := t.Venue.(interface {
		Scale(r float64, lots func(float64) float64)
	})
	if !ok || budget == t.Params.Budget {
		return
	}
	t.Ledger.Mark(t.balance, m.Worth(), m.Price())
	before := t.Equity(m)
	v.Scale(budget/t.Params.Budget, t.grids.Perp.RoundSz)
	t.balance = t.Venue.Balance()
	if t.Score.USD != 0 {
		t.Score.USD += t.Equity(m) - before
	}
	t.Params.Budget = budget
}

// Equity is what the account is worth now.
func (t *Trader) Equity(m *market.Market) float64 {
	return t.Venue.Balance().Equity(m.Worth(), m.Price())
}

// Handle shows an event to the account and books the results. It returns our fills.
func (t *Trader) Handle(now int64, m *market.Market, ev core.Event) []core.Fill {
	if m.Price() == 0 {
		return nil // nothing can be valued yet
	}
	t.Ledger.Mark(t.balance, m.Worth(), m.Price())
	before, earned := t.balance.Equity(m.Worth(), m.Price()), t.Ledger.Total()
	var fills []core.Fill
	_, outside := ev.(core.AccountEvent)
	for _, r := range t.Venue.Handle(now, ev) {
		f, ok := r.(core.FillEvent)
		switch {
		case !ok:
		case !strings.HasPrefix(f.Fill.Cloid, t.Mark) && !f.Fill.Forced:
			outside = true // the bot did not order that, so somebody traded by hand
		default:
			t.Ledger.Fill(f.Fill)
			fills = append(fills, f.Fill)
		}
	}
	// Until the exchange has said what a live account holds we keep what we remember,
	// or all the money would look like a new deposit.
	if t.Venue.Known() {
		t.balance = t.Venue.Balance()
	}
	if paid := t.Venue.FundingPaid(); paid != t.funding {
		t.Ledger.Funding += paid - t.funding
		t.funding = paid
	}
	if t.Score.USD == 0 && t.Venue.Known() { // the first money
		t.Score.USD = t.Equity(m) - t.Ledger.Total()
	} else if outside {
		// What trading does not explain came from outside: a deposit, a withdrawal or
		// a trade that somebody made by hand.
		t.Score.USD += t.Equity(m) - before - (t.Ledger.Total() - earned)
	}
	return fills
}

// change is an action and how much it matters, for when we cannot send them all.
type change struct {
	core.Action
	rank float64
}

const (
	rankHedge  = 1e6 // hedges and exits
	rankCancel = 1e3
	rankPlace  = -1e3
)

// Decide compares the orders we want with the orders we have and sends the difference.
func (t *Trader) Decide(now int64, m *market.Market, lim strategy.Limits) {
	t.Limits = lim
	lim.NoBids = lim.NoBids || t.Expects // not in Limits, which say why the bot holds back
	if !t.Venue.Ready() {
		return
	}
	t.governor(now)
	open := t.Venue.Open()
	bal := t.Venue.Balance()
	var out []change

	switch p := m.Problem(); {
	case p == market.OneSided:
		lim.Pause = true // no fair price, so no quotes; hedges and sales go on
	case p != "": // blind: touch nothing else
		t.Withdraw(now)
		return
	}
	t.Quotes = strategy.Want(m, bal, t.Venue.Rates(), t.grids, t.Params, lim)
	want := t.Quotes.Orders

	resting := slices.DeleteFunc(slices.Clone(open), func(o core.Order) bool { return o.Refused })
	quotesOpen := slices.ContainsFunc(resting, func(o core.Order) bool { return o.Slot != "h" && o.Slot != "x" })
	if lim.Exit == strategy.Stay {
		t.exitSince = 0
	} else {
		if t.exitSince == 0 {
			t.exitSince = now
		}
		if !quotesOpen { // resting offers hold the HXMR until they are gone
			// A short that is still on its way counts as there.
			after := bal
			if h := find(resting, "h"); h != nil && h.Side == core.Sell {
				after.Perp -= h.Sz
			}
			if o := strategy.Sell(m, after, t.grids, lim.Exit, now-t.exitSince); o != nil {
				want = append(want, *o)
			}
		}
	}
	if o := strategy.Hedge(m, bal, t.grids, t.Params, lim); o != nil {
		want = append(want, *o)
	}

	for i := range want {
		w := &want[i]
		if !t.fit(w, resting, bal) {
			continue
		}
		urgent := 0.0
		if w.Slot == "h" || w.Slot == "x" {
			urgent = rankHedge
		}
		have := find(open, w.Slot)
		switch {
		case have == nil:
			w.Cloid = t.cloid(w.Slot)
			out = append(out, change{core.Action{Place: w}, urgent + rankPlace})
		case have.Busy:
			continue
		case have.Side != w.Side || w.Tif == core.Taker:
			// The new one follows when this one is gone.
			out = append(out, change{core.Action{Cancel: have.Cloid}, urgent + rankCancel})
			continue
		default:
			off, generous := t.off(have, w)
			if !off {
				continue
			}
			w.Cloid = have.Cloid
			out = append(out, change{core.Action{Modify: w}, urgent + generous})
		}
		// Those that follow leave room for this one.
		if o := find(resting, w.Slot); o != nil {
			o.Next = w.Sz
		} else {
			resting = append(resting, *w)
		}
	}
	for _, o := range open {
		if find(want, o.Slot) == nil && !o.Busy {
			out = append(out, change{core.Action{Cancel: o.Cloid}, rankCancel})
		}
	}
	t.send(now, out)
}

// Withdraw takes every quote down, and every resting exit with them.
func (t *Trader) Withdraw(now int64) {
	if !t.Venue.Ready() {
		return
	}
	var out []change
	for _, o := range t.Venue.Open() {
		if !o.Busy && o.Tif == core.PostOnly {
			out = append(out, change{core.Action{Cancel: o.Cloid}, rankCancel})
		}
	}
	t.send(now, out)
}

// Hedge sends the hedge that is missing and nothing else, unless one is under way.
func (t *Trader) Hedge(now int64, m *market.Market) {
	if p := m.Problem(); !t.Venue.Ready() || p != "" && p != market.OneSided || find(t.Venue.Open(), "h") != nil {
		return
	}
	if o := strategy.Hedge(m, t.Venue.Balance(), t.grids, t.Params, t.Limits); o != nil {
		o.Cloid = t.cloid(o.Slot)
		t.send(now, []change{{core.Action{Place: o}, rankHedge + rankPlace}})
	}
}

// fit cuts a HXMR order to what the other orders on its side leave free: the exchange
// refuses one that needs more than there is, and in a crash all the bids are filled that
// rest, also those that were about to go. When the limit falls below what rests already, a
// bid may still move and shrink, but not grow. It reports whether enough is left to order.
func (t *Trader) fit(w *core.Order, open []core.Order, bal core.Balance) bool {
	if w.Coin != core.HXMR {
		return true
	}
	own, others := 0.0, 0.0 // at the price of w
	for _, o := range open {
		if o.Coin != core.HXMR || o.Side != w.Side {
			continue
		}
		sz := math.Max(o.Sz, o.Next)
		if o.Side == core.Buy {
			sz *= o.Px / w.Px
		}
		if o.Slot == w.Slot {
			own = sz
		} else {
			others += sz
		}
	}
	free := bal.HXMR - others
	if w.Side == core.Buy {
		free = math.Min(bal.USDC/w.Px-others, math.Max(t.Quotes.Free/w.Px-others, own))
	}
	w.Sz = math.Min(w.Sz, t.grids.Spot.RoundSz(free))
	return w.Sz*w.Px >= core.MinOrderUSD
}

// off reports whether an order is far enough from what we want to spend an action on
// it, and by how many bps it offers more than we want to give. When only its size is
// wrong, want never gets a better price than have: the news and the agent can change
// sizes, and that must not bring an offer nearer to the market.
func (t *Trader) off(have, want *core.Order) (bool, float64) {
	generous := core.Bps(have.Px/want.Px-1) * have.Side.F()
	if want.Slot == "x" {
		return math.Abs(generous) > 5, generous
	}
	unit := t.Quotes.Swing * t.tol
	if generous > t.Params.TolIn*unit || generous < -t.Params.TolOut*unit {
		return true, generous
	}
	if generous < 0 {
		want.Px = have.Px
	}
	return have.Sz < 0.5*want.Sz || have.Sz > 1.3*want.Sz, generous
}

func find(orders []core.Order, slot string) *core.Order {
	for i := range orders {
		if orders[i].Slot == slot {
			return &orders[i]
		}
	}
	return nil
}

// governor makes the trader less fussy about its prices when it uses more actions
// than the exchange gives it, and fussy again when there is room.
func (t *Trader) governor(now int64) {
	if min := now / 60_000; min != t.minute {
		for i := t.minute + 1; i <= min && i < t.minute+61; i++ {
			t.sent[i%60] = 0
		}
		t.minute = min
	}
	if now-t.tolAt < 60_000 {
		return
	}
	t.tolAt = now
	used := 0
	for _, n := range t.sent {
		used += n
	}
	// Spread what is left over two days; trading earns more on the way.
	perHour := math.Max(float64(t.Venue.Quota()-reserve)/48, steady)
	// An order that may stray twice as far moves about a quarter as often. The count is
	// of the whole last hour, so change slowly.
	need := math.Pow(math.Max(float64(used)/perHour, 0.1), 1.0/60)
	t.tol = math.Min(math.Max(t.tol*need, 1), loosest)
}

func (t *Trader) send(now int64, out []change) {
	if left := t.Venue.Quota(); left < reserve {
		out = t.ration(now, left, out)
	}
	if len(out) == 0 {
		return
	}
	acts := make([]core.Action, len(out))
	for i, c := range out {
		acts[i] = c.Action
	}
	t.sent[t.minute%60] += len(acts)
	t.Venue.Submit(now, acts)
}

// ration chooses what to send when few actions are left: cancels, which are always
// possible, then hedges and exits, and one of the others every ten seconds.
func (t *Trader) ration(now, left int64, out []change) []change {
	slices.SortStableFunc(out, func(a, b change) int { return cmp.Compare(b.rank, a.rank) })
	keep := out[:0]
	for _, c := range out {
		switch {
		case c.Cancel != "":
		case c.rank >= rankHedge/2 && left > 0:
			left--
		case now-t.slowAt >= slowly:
			t.slowAt = now
		case c.Modify != nil && c.rank > 2*t.Params.TolIn*t.Quotes.Swing:
			// Far too generous and it cannot move now, so take it down.
			c = change{core.Action{Cancel: c.Modify.Cloid}, rankCancel}
		default:
			continue
		}
		keep = append(keep, c)
	}
	return keep
}

// PaperMark is the mark of simulated orders.
const PaperMark = "0x77677962"

// LiveMark derives the mark of real orders from a secret. A mark that all users
// share would tell the world who runs WagyuBot.
func LiveMark(secret []byte) string {
	h := sha256.Sum256(append([]byte("wagyubot order mark"), secret...))
	return "0x" + hex.EncodeToString(h[:4])
}

func (t *Trader) cloid(slot string) string {
	t.seq++
	var b [12]byte
	b[0] = t.id
	copy(b[1:4], slot)
	binary.BigEndian.PutUint64(b[4:], t.seq)
	return t.Mark + hex.EncodeToString(b[:])
}

// Tolerance is how much the governor has relaxed our prices, 1 when not at all.
func (t *Trader) Tolerance() float64 { return t.tol }
