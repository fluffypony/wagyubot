// Package live trades a real Hyperliquid account. Account keeps the books: it is
// fed by the exchange's stream of fills and compared with the exchange every minute.
// Wire does the talking. Everything the exchange says comes back through the engine
// as a message, so a recorded session replays exactly.
package live

import (
	"math"
	"strings"

	"github.com/fluffypony/wagyubot/internal/core"
)

// Times in ms. Tests make them shorter.
var (
	// answerBy: an answer later than this will not come. It must be longer than the
	// time an action stays valid plus the HTTP timeout.
	answerBy int64 = 20_000
	// fillBy is how long we wait for the fills of an order that is known to be filled.
	fillBy int64 = 5_000
	// checkEvery is the time between two comparisons with the exchange.
	checkEvery int64 = 60_000
)

// Outbox carries requests to the exchange. Its methods must return at once.
type Outbox interface {
	// Act sends changes of orders. The answer comes back as a core.AnswerEvent.
	Act(acts []core.Action)
	// Sync cancels all our orders and then reads the account, with the fills from since
	// on and the funding after paid. The answer is a core.AccountEvent, which also says
	// whether the exchange takes our key.
	Sync(since, paid int64)
	// Check only reads the account.
	Check()
}

// refused is what the user has to hear when the exchange does not take the key.
const refused = "Hyperliquid does not accept the bot's key any more. Approve it again on the dashboard."

type order struct {
	core.Order         // Sz is what is still open
	size       float64 // as placed, or as last changed
	oid        int64
	next       *core.Order // what it becomes when the exchange accepts a change
	asked      int64       // when we asked for a change, 0 when nothing is on its way
	hold       int64       // leave it alone until then: a refusal, or fills on their way
	over       bool        // nothing rests any more; it only keeps its place until hold
	due        float64     // fills that must still arrive before hold, or the books are wrong
}

func (o *order) busy() bool { return o.asked != 0 || o.hold != 0 }

// Account implements engine.Venue. It is not safe for concurrent use.
type Account struct {
	out Outbox

	bal     core.Balance
	fees    core.Fees
	quota   int64
	funding float64
	orders  []*order

	synced   bool
	syncing  bool
	again    bool  // the read that is under way is too old; another follows
	asleep   bool  // the computer sleeps or is about to
	since    int64 // fills up to here are in the books
	paid     int64 // funding up to here is in the books
	at       int64 // when the exchange last told us the whole balance
	seen     map[fillKey]bool
	filled   map[int64]float64 // by Oid
	refused  map[string]int    // refusals in a row by slot, to slow down
	checkAt  int64
	mismatch int
	// Trouble says why the exchange takes nothing from us, which no retry can solve, or
	// "". It ends only when the exchange takes something again.
	Trouble string
	// Resyncs counts how often the books had to be rebuilt.
	Resyncs int
}

type fillKey struct{ time, id int64 }

// Memory says how far the books of an account go, so that after a restart nothing is
// missing and nothing is booked twice. Times are the exchange's, in Unix ms.
type Memory struct {
	Since int64   `json:"since"` // the fills up to here
	Last  []int64 `json:"last"`  // the IDs of those that happened at exactly that time
	Paid  int64   `json:"paid"`  // the funding up to here
}

// New returns an account that goes on from a memory. It does nothing until the first
// tick, when it asks for the state of the account.
func New(out Outbox, m Memory) *Account {
	a := &Account{out: out, since: m.Since, paid: m.Paid, seen: map[fillKey]bool{}, filled: map[int64]float64{}, refused: map[string]int{}}
	for _, id := range m.Last {
		a.seen[fillKey{m.Since, id}] = true
	}
	return a
}

// Memory is how far the books go now.
func (a *Account) Memory() Memory {
	m := Memory{Since: a.since, Paid: a.paid}
	for k := range a.seen {
		if k.time == a.since {
			m.Last = append(m.Last, k.id)
		}
	}
	return m
}

// Ready reports whether the books can be trusted and the exchange takes our orders.
func (a *Account) Ready() bool { return a.Sure() && a.Trouble == "" }

// Sure reports whether we know which of our orders rest at the exchange. While it is
// false, those that Open lists may rest, and so may others that a crash left behind.
func (a *Account) Sure() bool { return a.synced && !a.syncing }

// Known implements engine.Venue.
func (a *Account) Known() bool { return a.synced }

func (a *Account) resync() {
	if a.syncing {
		return
	}
	a.syncing = true // nothing is sent until it is done
	a.Resyncs++
	a.out.Sync(a.since, a.paid)
}

// reread reads the account again, also when a read is under way, because that one may
// have begun too early. Until then nothing is sent.
func (a *Account) reread() {
	switch {
	case a.syncing:
		a.again = true
	case a.synced:
		a.resync()
	}
}

// Submit implements engine.Venue.
func (a *Account) Submit(now int64, acts []core.Action) {
	if !a.Ready() {
		return
	}
	for _, act := range acts {
		switch {
		case act.Place != nil:
			a.orders = append(a.orders, &order{Order: *act.Place, size: act.Place.Sz, asked: now})
		case act.Modify != nil:
			if o := a.find(act.Modify.Cloid); o != nil {
				next := *act.Modify
				o.next, o.asked = &next, now
			}
		case act.Cancel != "":
			if o := a.find(act.Cancel); o != nil {
				o.next, o.asked = nil, now
			}
		}
	}
	a.quota -= int64(len(acts))
	a.out.Act(acts)
}

func (a *Account) find(cloid string) *order {
	for _, o := range a.orders {
		if o.Cloid == cloid {
			return o
		}
	}
	return nil
}

func (a *Account) drop(o *order) {
	for i, x := range a.orders {
		if x == o {
			a.orders = append(a.orders[:i], a.orders[i+1:]...)
			return
		}
	}
}

// Handle implements engine.Venue.
func (a *Account) Handle(now int64, ev core.Event) []core.Event {
	switch e := ev.(type) {
	case core.TickEvent:
		a.tick(now)
	case core.LinkEvent:
		if e.Feed == "hyperliquid" && e.Up && a.synced {
			a.resync() // whatever happened while the line was down is unknown
		}
	case core.PowerEvent:
		// After a sleep the account is read again. A read that began before it shows
		// what was there then.
		a.asleep = e.Sleeping
		if !e.Sleeping {
			a.reread()
		}
	case core.MovedEvent:
		a.reread()
	case core.AnswerEvent:
		a.answer(now, e)
	case core.OrderEvent:
		a.update(now, e)
	case core.FillEvent:
		if a.syncing || !a.synced {
			return nil // the answer to Sync will contain it
		}
		if a.book(e.Fill) {
			return []core.Event{e}
		}
	case core.FundingEvent:
		if a.synced && !a.syncing && e.Time > a.paid {
			a.paid = e.Time
			a.bal.USDC += e.USD
			a.funding += e.USD
		}
	case core.AccountEvent:
		if e.Check {
			a.compare(e)
			return nil
		}
		return a.accept(now, e)
	}
	return nil
}

func (a *Account) tick(now int64) {
	if a.syncing {
		return
	}
	if !a.synced || a.Trouble != "" && now-a.checkAt > checkEvery {
		a.resync()
		return
	}
	if a.Trouble != "" {
		return
	}
	for i := 0; i < len(a.orders); {
		o := a.orders[i]
		switch {
		case o.asked != 0 && now-o.asked > answerBy, o.hold != 0 && now > o.hold && o.due > 0:
			a.resync() // no answer, or a fill we were told about never came
			return
		case o.hold != 0 && now > o.hold && o.over:
			a.drop(o)
			continue
		case o.hold != 0 && now > o.hold:
			o.hold = 0
		}
		i++
	}
	// Not while the computer sleeps: with the check goes the dead man's switch, which
	// would then cancel the orders that the user has placed by hand.
	if now-a.checkAt > checkEvery && !a.asleep {
		a.checkAt = now
		a.out.Check()
	}
}

func (a *Account) answer(now int64, e core.AnswerEvent) {
	if a.syncing {
		return
	}
	if e.Error != "" {
		a.resync()
		return
	}
	var clean []core.Action
	for _, r := range e.Orders {
		o := a.find(r.Cloid)
		if o == nil || o.asked == 0 {
			continue
		}
		next := o.next
		o.next, o.asked = nil, 0
		switch {
		case r.Status == "open":
			if next != nil {
				o.Order, o.size = *next, next.Sz
			}
			o.oid = r.Oid
			delete(a.refused, o.Slot)
			a.settle(o)
		case r.Status == "done" && r.Filled > 0:
			o.oid = r.Oid
			o.over, o.hold, o.due = true, now+fillBy, r.Filled
			delete(a.refused, o.Slot)
			a.settle(o)
		case r.Status == "done":
			a.drop(o) // cancelled, or it found nothing to take
		case r.Status == "gone":
			// Filled, most likely. It keeps its place until we have booked how much.
			o.over, o.hold = true, now+fillBy
		default:
			if keyless(r.Status) {
				a.Trouble = refused
			}
			if next != nil {
				// A change was refused. It is not certain that the old order still rests,
				// so take it down.
				o.asked = now
				clean = append(clean, core.Action{Cancel: o.Cloid})
				continue
			}
			// Wait before the next try, longer each time: 1, 2, 4 … 64 seconds.
			n := min(a.refused[o.Slot], 6)
			a.refused[o.Slot] = n + 1
			o.hold = now + 1000<<n
			o.over = o.oid == 0 // a refused cancel leaves the order where it was
		}
	}
	if len(clean) > 0 {
		a.quota -= int64(len(clean))
		a.out.Act(clean)
	}
}

// update handles news about an order that we did not ask for.
func (a *Account) update(now int64, e core.OrderEvent) {
	o := a.find(e.Cloid)
	if o == nil || o.asked != 0 || o.over || o.oid != 0 && e.Oid != o.oid {
		return // an answer is on its way, or this is about the order before the last change
	}
	switch s := strings.ToLower(e.Status); {
	case s == "open", s == "triggered":
	case s == "filled":
		o.over, o.hold = true, now+fillBy
	default: // cancelled by the exchange: too little margin, traded against ourselves…
		a.drop(o)
	}
}

// book adds a fill and reports whether it was new.
func (a *Account) book(f core.Fill) bool {
	k := fillKey{f.Time, f.ID}
	if a.seen[k] {
		return false
	}
	a.seen[k] = true
	a.since = max(a.since, f.Time)
	a.filled[f.Oid] += f.Sz
	if f.Time > a.at { // an earlier one is already in the balance that we were given
		a.bal.Apply(f)
		a.quota += int64(f.Px * f.Sz)
	}
	if o := a.find(f.Cloid); o != nil {
		if o.oid == 0 {
			o.oid = f.Oid // the fill came faster than the answer
		}
		a.settle(o)
	}
	return true
}

// settle works out what is still open and drops an order that is accounted for.
func (a *Account) settle(o *order) {
	got := a.filled[o.oid]
	o.Sz = o.size - got
	if o.Sz <= 1e-9 || o.over && o.due > 0 && got >= o.due-1e-9 {
		a.drop(o)
	}
}

func (a *Account) accept(now int64, e core.AccountEvent) []core.Event {
	if !a.syncing {
		return nil
	}
	var out []core.Event
	for _, f := range e.Fills {
		if k := (fillKey{f.Time, f.ID}); !a.seen[k] {
			a.seen[k] = true
			out = append(out, core.FillEvent{Fill: f})
		}
	}
	a.bal, a.fees, a.quota = e.Balance, e.Fees, e.Quota
	a.orders, a.Trouble = nil, "" // Sync has cancelled them
	if e.Refused {
		a.Trouble = refused
		for _, o := range e.Open {
			a.orders = append(a.orders, &order{Order: o.Order, size: o.Sz, oid: o.Oid})
		}
	}
	a.funding += e.Funding
	a.since, a.paid, a.at = max(a.since, e.Time), max(a.paid, e.Time), e.Time
	a.synced, a.syncing, a.mismatch, a.checkAt = true, false, 0, now
	clear(a.filled) // what was filled before is not in the size of any order
	clear(a.refused)
	for k := range a.seen {
		if k.time < a.since-600_000 {
			delete(a.seen, k)
		}
	}
	if a.again {
		a.again = false
		a.resync()
	}
	return out
}

// compare looks for differences between our books and the exchange's. A fill that
// is on its way makes one, so it only counts when it is there twice.
func (a *Account) compare(e core.AccountEvent) {
	if a.syncing || !a.synced {
		return
	}
	if e.Refused {
		a.Trouble = refused
		return
	}
	a.fees, a.quota = e.Fees, e.Quota
	if agree(e.Balance, a.bal) {
		a.mismatch = 0
	} else {
		a.mismatch++
	}
	if a.mismatch >= 2 {
		a.resync()
	}
}

// agree reports whether two views of the account are close enough to be the same one.
// The dollars may differ a little: they move with the price of the hedge.
func agree(seen, ours core.Balance) bool {
	scale := math.Abs(seen.USDC) + math.Abs(seen.Perp)*seen.PerpEntry
	return math.Abs(seen.HXMR-ours.HXMR) <= 2e-5 && math.Abs(seen.Perp-ours.Perp) <= 1e-6 && math.Abs(seen.USDC-ours.USDC) <= 0.05+0.0005*scale
}

// Open implements engine.Venue.
func (a *Account) Open() []core.Order {
	out := make([]core.Order, len(a.orders))
	for i, o := range a.orders {
		out[i] = o.Order
		out[i].Busy, out[i].Refused = o.busy(), o.over && o.oid == 0
		if o.next != nil {
			out[i].Next = o.next.Sz
		}
	}
	return out
}

// Balance implements engine.Venue.
func (a *Account) Balance() core.Balance { return a.bal }

// Rates implements engine.Venue.
func (a *Account) Rates() core.Fees { return a.fees }

// Quota implements engine.Venue.
func (a *Account) Quota() int64 { return a.quota }

// FundingPaid implements engine.Venue.
func (a *Account) FundingPaid() float64 { return a.funding }
