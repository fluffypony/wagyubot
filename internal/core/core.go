// Package core holds the types shared by the market model, the strategy, the
// venues and the engine. Nothing in here does I/O or reads the clock.
package core

import "math"

// Coins as Hyperliquid names them.
const (
	HXMR = "@1193" // HXMR/USDC spot, Wagyu's Monero market
	XMR  = "XMR"   // the XMR perpetual, used as the hedge
	// HXMRToken identifies the token itself; a name can be copied, an ID cannot.
	HXMRToken = "0x700beac50c950503f401d218e52014e7"
)

// Side is +1 for buy and -1 for sell, so it can be used in arithmetic.
type Side int

const (
	Buy  Side = 1
	Sell Side = -1
)

func (s Side) F() float64 { return float64(s) }

func (s Side) String() string {
	if s == Buy {
		return "buy"
	}
	return "sell"
}

// Bps converts a fraction to basis points.
func Bps(x float64) float64 { return x * 1e4 }

// Level is one price level of a book.
type Level struct{ Px, Sz float64 }

// Book is an order book, best prices first. Time is the exchange's block time.
type Book struct {
	Time       int64
	Bids, Asks []Level
}

// Ok reports whether the book has two sides that do not cross.
func (b *Book) Ok() bool {
	return len(b.Bids) > 0 && len(b.Asks) > 0 && b.Bids[0].Px < b.Asks[0].Px
}

// Bid and Ask are the best prices, or 0.
func (b *Book) Bid() float64 {
	if len(b.Bids) == 0 {
		return 0
	}
	return b.Bids[0].Px
}

func (b *Book) Ask() float64 {
	if len(b.Asks) == 0 {
		return 0
	}
	return b.Asks[0].Px
}

// Mid is the middle of the book, or 0 when one side is empty.
func (b *Book) Mid() float64 {
	if !b.Ok() {
		return 0
	}
	return (b.Bids[0].Px + b.Asks[0].Px) / 2
}

// SetTop merges a newer best bid and ask into the book. Levels beyond the new top
// are gone; the rest stays until the next full update.
func (b *Book) SetTop(e TopEvent) {
	if e.Time < b.Time {
		return
	}
	b.Time = e.Time
	b.Bids = setBest(b.Bids, e.Bid, Buy)
	b.Asks = setBest(b.Asks, e.Ask, Sell)
}

func setBest(old []Level, best Level, s Side) []Level {
	if best.Px == 0 {
		return nil
	}
	i := 0
	for i < len(old) && s.F()*(old[i].Px-best.Px) > -1e-9 {
		i++
	}
	return append([]Level{best}, old[i:]...)
}

// Side returns the levels an order of this side would rest among.
func (b *Book) Side(s Side) []Level {
	if s == Buy {
		return b.Bids
	}
	return b.Asks
}

// SizeAt is the size shown at a price on one side.
func (b *Book) SizeAt(s Side, px float64) float64 {
	for _, l := range b.Side(s) {
		if SamePx(l.Px, px) {
			return l.Sz
		}
		if s.F()*(px-l.Px) > 0 {
			break
		}
	}
	return 0
}

// Depth is the USD value resting within a distance of the mid on one side.
func (b *Book) Depth(s Side, within float64) float64 {
	mid, usd := b.Mid(), 0.0
	for _, l := range b.Side(s) {
		if math.Abs(l.Px/mid-1) > within {
			break
		}
		usd += l.Px * l.Sz
	}
	return usd
}

// Take walks the book as an order of side s would and returns the average price
// for size sz, and how much of it could fill at limit px or better (0 = no limit).
func (b *Book) Take(s Side, sz, limit float64) (avg, filled float64) {
	var cost float64
	for _, l := range b.Side(-s) {
		if limit > 0 && s.F()*(l.Px-limit) > 1e-9 {
			break
		}
		q := math.Min(l.Sz, sz-filled)
		filled += q
		cost += q * l.Px
		if filled >= sz-1e-12 {
			break
		}
	}
	if filled == 0 {
		return 0, 0
	}
	return cost / filled, filled
}

// Without returns the book as it would be without one resting order.
func (b Book) Without(o Order) Book {
	side := &b.Bids
	if o.Side == Sell {
		side = &b.Asks
	}
	for i, l := range *side {
		if !SamePx(l.Px, o.Px) {
			continue
		}
		rest := append([]Level(nil), (*side)[:i]...)
		if l.Sz -= o.Sz; l.Sz > 1e-9 {
			rest = append(rest, l)
		}
		*side = append(rest, (*side)[i+1:]...)
		break
	}
	return b
}

// SamePx compares prices that went through float formatting.
func SamePx(a, b float64) bool { return math.Abs(a-b) < 1e-7*math.Max(1, math.Abs(a)) }

// Event is anything the engine reacts to. The time it arrived travels beside it.
type Event interface{ event() }

type (
	// BookEvent replaces the known depth of a book.
	BookEvent struct {
		Coin string
		Book Book
	}
	// TopEvent is the best bid and ask after a block. It arrives faster than depth.
	TopEvent struct {
		Coin     string
		Time     int64
		Bid, Ask Level
	}
	// TradeEvent is one public trade. Side is the taker's side.
	TradeEvent struct {
		Coin          string
		Time          int64
		Side          Side
		Px, Sz        float64
		ID            int64
		Buyer, Seller string
	}
	// CtxEvent carries the perp's funding (per hour) and reference prices.
	CtxEvent struct {
		Coin                                     string
		Funding, Oracle, Mark, OpenInterest, Vol float64
	}
	// CandlesEvent is recent history, oldest first. It teaches the usual premium at start.
	CandlesEvent struct {
		Coin    string
		Candles []Candle
	}
	// QuoteEvent is the best bid and ask on another venue.
	QuoteEvent struct {
		Venue    string
		Bid, Ask float64
	}
	// BridgeEvent is the state of the XMR to HXMR bridge.
	BridgeEvent struct {
		DepositFee, WithdrawFee float64 // fractions
		MinXMR                  float64
		CanDeposit, CanWithdraw bool
	}
	// StatusEvent is Wagyu's own status page and notice. Problem is empty when all is well.
	StatusEvent struct {
		Problem string
		Notice  string
	}
	// IssuerEvent is HXMR leaving one of the accounts that hold Wagyu's reserve of it.
	IssuerEvent struct {
		Time     int64
		From, To string
		HXMR     float64
		Hash     string
	}
	// SignersEvent is who controls an issuer account.
	SignersEvent struct {
		Account   string
		Threshold int
		Signers   []string
	}
	// PowerEvent says that the computer is about to sleep, or that it is awake again.
	PowerEvent struct {
		Sleeping bool
	}
	// HedgeEvent asks the main account, in the pause before a sleep, for the hedge that
	// is missing.
	HedgeEvent struct{}
	// SendingEvent says that a person is about to take HXMR out of the live account, or
	// that this is over.
	SendingEvent struct {
		Sending bool
	}
	// MovedEvent says that money left or reached the live account other than by trading,
	// so that the account is to be read again.
	MovedEvent struct{}
	// LinkEvent says that a feed went up or down.
	LinkEvent struct {
		Feed string
		Up   bool
	}
	// TickEvent lets time pass when nothing else happens.
	TickEvent struct{}
	// FillEvent is one of our own executions, live or simulated.
	FillEvent struct{ Fill Fill }
	// OrderEvent is a change of one of our own orders.
	OrderEvent struct {
		Cloid  string
		Oid    int64  // a modified order keeps its Cloid and gets a new Oid
		Status string // "open", "filled", "canceled", "rejected" and variants
		Left   float64
	}
	// AnswerEvent is what the exchange said to a batch of our actions. Error is set
	// when nobody knows what became of the batch.
	AnswerEvent struct {
		Orders []OrderAnswer `json:"orders"`
		Error  string        `json:"error,omitempty"`
	}
	// AccountEvent is our whole live account as the exchange sees it, read while none
	// of our orders were open.
	AccountEvent struct {
		// Refused is set when the exchange does not take our key. Then nobody could cancel
		// our orders, and Open lists those that rest.
		Refused bool      `json:"refused,omitempty"`
		Open    []Resting `json:"open,omitempty"`

		Time    int64   `json:"time"` // no fill before this is missing from Balance
		Balance Balance `json:"balance"`
		Fees    Fees    `json:"fees"`
		Quota   int64   `json:"quota"`
		Fills   []Fill  `json:"fills,omitempty"` // since the last time we looked
		Funding float64 `json:"funding"`         // USD received since the last time we looked
		// Check marks a routine look while orders are open; it only compares.
		Check bool `json:"check,omitempty"`
	}
	// FundingEvent is a funding payment to (or, negative, from) our live account.
	FundingEvent struct {
		Time int64
		USD  float64
	}
)

func (BookEvent) event()    {}
func (TopEvent) event()     {}
func (TradeEvent) event()   {}
func (CtxEvent) event()     {}
func (CandlesEvent) event() {}
func (QuoteEvent) event()   {}
func (BridgeEvent) event()  {}
func (StatusEvent) event()  {}
func (IssuerEvent) event()  {}
func (SignersEvent) event() {}
func (LinkEvent) event()    {}
func (PowerEvent) event()   {}
func (HedgeEvent) event()   {}
func (SendingEvent) event() {}
func (MovedEvent) event()   {}
func (TickEvent) event()    {}
func (FillEvent) event()    {}
func (OrderEvent) event()   {}
func (AnswerEvent) event()  {}
func (AccountEvent) event() {}
func (FundingEvent) event() {}

// OrderAnswer is the exchange's answer about one order.
type OrderAnswer struct {
	Cloid string `json:"cloid"`
	Oid   int64  `json:"oid,omitempty"`
	// Status is "open", "done" (filled at once, or cancelled as asked), "gone" (it had
	// already been filled or cancelled) or "rejected: why".
	Status string  `json:"status"`
	Filled float64 `json:"filled,omitempty"` // size filled at once; the fills themselves come later
}

// Resting is one of our orders as the exchange has it.
type Resting struct {
	Order
	Oid int64 `json:"oid"`
}

// Candle is one bar.
type Candle struct {
	Time          int64
	Close, Volume float64
}

// Fill is one of our executions.
type Fill struct {
	Time   int64   `json:"time"`
	Coin   string  `json:"coin"`
	Side   Side    `json:"side"`
	Px     float64 `json:"px"`
	Sz     float64 `json:"sz"`
	Maker  bool    `json:"maker"`
	FeeUSD float64 `json:"feeUsd"` // negative for a rebate
	// FeeBase is the part of the fee that was charged in the base token. Spot buys
	// pay their fee in HXMR, so the balance grows by Sz-FeeBase.
	FeeBase float64 `json:"feeBase,omitempty"`
	Cloid   string  `json:"cloid,omitempty"`
	Oid     int64   `json:"oid,omitempty"`
	ID      int64   `json:"id,omitempty"`
	// Forced means that nobody ordered it: the exchange closed the position.
	Forced bool `json:"forced,omitempty"`
}

// Balance is what an account holds.
type Balance struct {
	USDC float64 `json:"usdc"` // spot and perp USDC together, without open perp profit
	HXMR float64 `json:"hxmr"`
	Perp float64 `json:"perp"` // signed XMR perp size
	// PerpEntry is the average entry price of the perp position.
	PerpEntry float64 `json:"perpEntry"`
	// LiqPx is the perp liquidation price, 0 when there is none.
	LiqPx float64 `json:"liqPx,omitempty"`
}

// Equity values the account at a spot and a perp price.
func (b Balance) Equity(spot, perp float64) float64 {
	return b.USDC + b.HXMR*spot + b.Perp*(perp-b.PerpEntry)
}

// Delta is the exposure to the Monero price, in XMR.
func (b Balance) Delta() float64 { return b.HXMR + b.Perp }

// Apply books a fill.
func (b *Balance) Apply(f Fill) {
	q := f.Side.F() * f.Sz
	switch f.Coin {
	case HXMR:
		b.HXMR += q - f.FeeBase
		b.USDC -= q * f.Px
		b.USDC -= f.FeeUSD - f.FeeBase*f.Px
	case XMR:
		b.USDC -= f.FeeUSD
		switch next := b.Perp + q; {
		case b.Perp == 0 || b.Perp*q > 0: // open or add
			b.PerpEntry = (b.PerpEntry*b.Perp + f.Px*q) / next
			b.Perp = next
		case next*b.Perp > 0: // reduce
			b.USDC -= q * (f.Px - b.PerpEntry)
			b.Perp = next
		default: // close, or close and flip
			b.USDC += b.Perp * (f.Px - b.PerpEntry)
			b.Perp, b.PerpEntry = next, f.Px
		}
		// The exchange writes at most eight decimals. A sum of floats drifts away from
		// them, and then an order for the whole position looks larger than the position.
		if b.Perp = math.Round(b.Perp*1e8) / 1e8; b.Perp == 0 {
			b.Perp, b.PerpEntry = 0, 0
		}
	}
}

// Fees are rates as fractions. A negative maker rate is a rebate.
type Fees struct {
	SpotMaker float64 `json:"spotMaker"`
	SpotTaker float64 `json:"spotTaker"`
	PerpMaker float64 `json:"perpMaker"`
	PerpTaker float64 `json:"perpTaker"`
}

// BaseFees are Hyperliquid's rates for an account with no volume.
var BaseFees = Fees{SpotMaker: 0.0004, SpotTaker: 0.0007, PerpMaker: 0.00015, PerpTaker: 0.00045}

// Time in force.
const (
	PostOnly = "Alo"
	Taker    = "Ioc"
)

// MinOrderUSD is the exchange's smallest order.
const MinOrderUSD = 10

// Order is one of our orders. Slot names its job ("bid1", "ask1", "hedge"), so that
// a new price replaces the old order of the same job.
type Order struct {
	Cloid      string  `json:"cloid"`
	Slot       string  `json:"slot"`
	Coin       string  `json:"coin"`
	Side       Side    `json:"side"`
	Px         float64 `json:"px"`
	Sz         float64 `json:"sz"` // what is still open
	Tif        string  `json:"tif"`
	ReduceOnly bool    `json:"reduceOnly,omitempty"`
	Busy       bool    `json:"busy,omitempty"`    // a change is on its way to the exchange
	Next       float64 `json:"-"`                 // the size that this change gives it, if it gives one
	Refused    bool    `json:"refused,omitempty"` // it does not rest: it only keeps its job until the next try
}

// Action asks a venue to change orders. Exactly one field is used.
type Action struct {
	Place  *Order
	Modify *Order // replaces the resting order with the same Cloid
	Cancel string // Cloid
}
