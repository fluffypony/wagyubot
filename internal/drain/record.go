package drain

import (
	"regexp"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// The states of an order. Once the bot has read an order back and found it as asked, its
// state is the kind that Wagyu gives: what the person is to be shown.
const (
	asking   = "asking"   // the order is being made
	refused  = "refused"  // Wagyu did not make it
	lost     = "lost"     // no answer that could be used came; no address was shown
	checking = "checking" // made, and not yet read back
	wrong    = "wrong"    // what Wagyu says is not what was asked for
	locked   = "locked"   // only Wagyu's support can see or change it
	unknown  = "unknown"  // Wagyu gives a kind that the bot does not know

	awaitingDeposit = "awaiting_deposit"
	processing      = "processing"
	actionRequired  = "action_required"
	paused          = "paused"
	completed       = "completed"
	refunded        = "refunded"
	expired         = "expired"
	failed          = "failed"

	// Of Monero out, before the HXMR has left. From then on Wagyu's kind is the state.
	stilling  = "stilling"  // the orders come down
	signing   = "signing"   // the person's wallet is to sign the transfer
	sending   = "sending"   // the signed transfer went to Hyperliquid, and nobody has seen it yet
	unsent    = "unsent"    // the HXMR did not leave
	cancelled = "cancelled" // it ended before anything was signed
)

const (
	// seen is a summary only: the order waits for coins that Wagyu has seen, and no more are
	// to be sent.
	seen = "seen"
	// tooLate is a summary only: nothing more is to be sent for a deposit of Monero, and what
	// may have been sent is still waited for.
	tooLate = "too_late"
)

const (
	// hideBefore is how long before the deadline the address goes away. A payment sent
	// later could come after the deadline, and then only Wagyu's support can help.
	hideBefore = 15 * time.Minute
	// An order is read every followEvery while something can still happen, and after it
	// expired or failed every followLate for followFor: Wagyu can still finish it.
	followEvery = 30 * time.Second
	followLate  = 10 * time.Minute
	followFor   = 7 * 24 * time.Hour
	// Monero that was sent in time takes some minutes to show. So long after Wagyu's
	// deadline a deposit is still waited for, when Wagyu does not say how it ended.
	arriveFor = 15 * time.Minute
	// A transfer whose answer was lost is looked for every ledgerEvery, and after that
	// every followEvery for lostFollow: it can only have been late.
	ledgerEvery = 3 * time.Second
	lostFollow  = time.Hour
	// lifetime is how long Wagyu keeps an order open. A deadline further off is not believed.
	lifetime = time.Hour
)

// record is what the bot writes down about an order.
type record struct {
	ID    int64  `json:"-"`
	Dir   string `json:"dir,omitempty"` // "" for a swap, or wagyu.Deposit or wagyu.Withdraw
	State string `json:"state"`
	Made  int64  `json:"made"`
	Since int64  `json:"since"` // when the state began

	// What was asked for, written down before the request.
	Swap     wagyu.Swap `json:"swap"`
	Coin     Coin       `json:"coin"`
	Expected string     `json:"expected"` // USDC that the quote promised nobody

	// What Wagyu answered. The session owns the order: it goes into this record and into
	// requests to Wagyu, and nowhere else.
	OrderID string `json:"orderId,omitempty"`
	Session string `json:"sessionId,omitempty"`
	Address string `json:"depositAddress,omitempty"`
	Expires int64  `json:"expires,omitempty"`

	Read    *wagyu.Order `json:"read,omitempty"`    // the newest read that agreed
	Problem string       `json:"problem,omitempty"` // why it is refused or wrong, or Wagyu's words
	// Doubt is what a later read once said that was not as asked. The address is never
	// shown again after that.
	Doubt string `json:"doubt,omitempty"`
	// Paid says that a read that agreed saw money for the order.
	Paid bool `json:"paid,omitempty"`
	// Most is the most that any read that agreed saw arrive. A later one can say less.
	Most  string `json:"most,omitempty"`
	Noted string `json:"noted,omitempty"` // what the journal was last told

	// Of an order of the bridge. Swap.To is the live account, Swap.Amount the XMR or HXMR
	// in atomic units, and Address the address to send to.
	Monero string `json:"monero,omitempty"` // where a withdrawal pays, or a deposit is refunded to
	Time   uint64 `json:"time,omitempty"`   // the one that the wallet signs for a withdrawal
	// Signed is written down before it goes to Hyperliquid. It moves exactly this much to
	// exactly that address, once.
	Signed *hl.SignedSpotSend `json:"signed,omitempty"`
	Left   int64              `json:"left,omitempty"` // when the HXMR was seen to have left

	checked int64 // when it was last read
}

// interval is how long to wait between two reads of an order; 0 when nothing more can
// happen to it.
func (r *record) interval(now int64) time.Duration {
	if r.held() {
		switch {
		case r.State == sending:
			return ledgerEvery
		case r.State == unsent && r.Signed != nil && now-r.Since < lostFollow.Milliseconds():
			return followEvery
		}
		return 0
	}
	switch r.State {
	case checking, awaitingDeposit, processing, actionRequired, paused, unknown:
		return followEvery
	case wrong:
		// Only an order that was once as asked: then money may be on its way, and a later
		// read that agrees says what became of it.
		if r.Read == nil {
			return 0
		}
		fallthrough
	case expired, failed, locked:
		if now-r.Since < followFor.Milliseconds() {
			return followLate
		}
	}
	return 0
}

// held says that the HXMR of a withdrawal has not been seen to leave, so that Wagyu's
// order says nothing yet.
func (r *record) held() bool { return r.Dir == wagyu.Withdraw && r.Left == 0 }

// late says that it is too late to send anything to the address.
func (r *record) late(now int64) bool { return now >= r.Expires-hideBefore.Milliseconds() }

// arrived is what Wagyu has seen of the deposit, or "".
func (r *record) arrived() string {
	if r.Read == nil {
		return ""
	}
	return r.Read.Arrived
}

// fell says that Wagyu now tells of less than it has told before. Then nothing more is
// asked for: what did arrive could be sent a second time.
func (r *record) fell() bool {
	return r.Paid && r.arrived() == "" || remaining(r.Most, r.arrived()) != ""
}

// larger is the larger of two amounts, where "" is nothing.
func larger(a, b string) string {
	if a == "" || remaining(b, a) != "" {
		return b
	}
	return a
}

// open says that money may still come of an order. Of a deposit of Monero that is longer
// than a person may send: until Wagyu says that it is completed, refunded, expired or
// failed, and no longer than arriveFor after its deadline when Wagyu does not answer.
func (r *record) open(now int64) bool {
	if r.unfinished(now) {
		return true
	}
	// Read says that there was an address to send to.
	if r.Dir != wagyu.Deposit || r.Read == nil {
		return false
	}
	switch r.State {
	case awaitingDeposit, wrong, locked, unknown:
		return now < r.Expires+arriveFor.Milliseconds()
	}
	return false
}

// unfinished says that the person may still send, or that Wagyu has the money and is not
// done with it: no other order may be made yet.
func (r *record) unfinished(now int64) bool {
	if r.Dir == wagyu.Withdraw {
		switch r.State {
		case stilling, asking, checking, signing, sending, awaitingDeposit, processing, actionRequired, paused, unknown:
			return true
		case wrong:
			return r.Left > 0 && r.interval(now) > 0
		}
		return false
	}
	switch r.State {
	case asking, processing, actionRequired, paused:
		return true
	case checking:
		return !r.late(now)
	case awaitingDeposit, unknown:
		return !r.late(now) || r.Paid
	case wrong:
		return r.interval(now) > 0 && (!r.late(now) || r.Paid)
	}
	return false
}

// goingBack says that Wagyu is returning the Monero of a deposit, so no HXMR will come.
func (r *record) goingBack() bool {
	return r.State == actionRequired && r.Read.State.Action == "refund_address" || r.State == paused && r.Read.State.Reason == "preparing_refund"
}

// short is the notice that less than the amount has arrived.
func (r *record) short() string {
	if r.State != awaitingDeposit || r.arrived() == "" || r.Read.State.Notice == nil {
		return ""
	}
	if k := r.Read.State.Notice.Kind; k == "below_expected" || k == "below_minimum" {
		return k
	}
	return ""
}

// minimum is the least that Wagyu now says the deposit must be, or "".
func (r *record) minimum() string {
	switch {
	case r.short() == "below_minimum":
		return r.Read.State.Notice.Minimum
	case r.State == paused && r.Read.State.Reason == "below_minimum":
		return r.Read.State.Minimum
	}
	return ""
}

// risen says that the minimum is now more than the person chose to send.
func (r *record) risen() bool { return remaining(r.minimum(), r.Swap.Amount) != "" }

// beyond says that Wagyu holds less than its minimum, and that what the person chose to send
// does not reach it any more. Only Wagyu support can help.
func (r *record) beyond() bool { return r.short() != "" && !r.fell() && r.risen() }

// owed is what is still to be sent to the address, in the smallest unit: all of it, or the
// rest when too little arrived. With what arrived it is never more than the person chose to
// sell, whatever Wagyu says is missing. "" says that nothing should be sent.
func (r *record) owed() string {
	switch {
	case r.Read == nil || r.Doubt != "" || r.fell() || r.risen():
	case r.State == awaitingDeposit && r.arrived() == "" && !r.Read.DepositSeen:
		return r.Swap.Amount
	case r.short() == "below_expected":
		return remaining(r.Swap.Amount, r.arrived())
	default:
		return remaining(r.minimum(), r.arrived())
	}
	return ""
}

// differs says what about an order at Wagyu is not what was asked for, or "". The first
// read that agrees decides whether a person is shown the address at all, and every later
// read has to agree too.
func (r *record) differs(o *wagyu.Order, now int64) string {
	sameToken := func(token string) bool { return sameAddress(r.Swap.FromChain, token, r.Swap.FromToken) }
	first := r.Read == nil                              // nothing has confirmed the address yet
	funding := first || o.State.Kind == awaitingDeposit // the deposit can still be sent
	switch {
	case !strings.EqualFold(o.ToAddress, r.Swap.To):
		return "the account that the USDC goes to"
	case o.FromChain != r.Swap.FromChain || o.DepositChain != r.Swap.FromChain:
		return "the chain of the coin"
	case o.ToChain != r.Swap.ToChain:
		return "the chain that the USDC goes to"
	case !sameToken(o.FromToken) || !sameToken(o.DepositToken):
		return "the coin"
	case !strings.EqualFold(o.ToToken, r.Swap.ToToken) || o.ToDecimals != wagyu.USDCDecimals:
		return "what arrives"
	case o.Coinflip:
		return "a bonus flip"
	case o.Decimals != r.Coin.Decimals:
		return "the decimals of the coin"
	case o.FromAmount != "" && o.FromAmount != r.Swap.Amount:
		return "the amount"
	case o.DepositAmount != r.Swap.Amount && (funding || o.DepositAmount != ""):
		return "the amount"
	case o.DepositAddress == "" && funding || o.DepositAddress != "" && !sameAddress(r.Swap.FromChain, o.DepositAddress, r.Address):
		return "the address to send to"
	}
	for _, p := range o.Payees {
		if !strings.EqualFold(p.Address, r.Swap.To) {
			return "who is paid"
		}
	}
	if ends := o.Ends(); first && !ends.After(time.UnixMilli(now)) {
		return "the deadline"
	}
	return ""
}

// The name of a coin that Wagyu paid in instead goes into sentences, and into the journal
// that the AI agent reads, so only a plain short symbol does.
var plainSymbol = regexp.MustCompile(`^[A-Za-z0-9₮.]{1,12}$`)

// take puts a read that agreed into the record.
func (r *record) take(o *wagyu.Order, now int64) {
	if d := o.Delivered; d != nil && !plainSymbol.MatchString(d.Symbol) {
		d.Symbol = "another coin"
	}
	r.Most = larger(r.Most, o.Arrived)
	r.Read, r.Problem = o, ""
	switch o.State.Kind {
	case processing, actionRequired, paused:
		r.Paid = true
	}
	r.Paid = r.Paid || o.DepositSeen || o.Arrived != ""
	if o.DepositAddress != "" && r.Dir != wagyu.Withdraw {
		r.Address = o.DepositAddress // what is shown is what was read back
	}
	// The earlier deadline counts, so that the address never stays too long.
	if ends := o.Ends(); !ends.IsZero() && ends.UnixMilli() < r.Expires {
		r.Expires = ends.UnixMilli()
	}
	switch k := o.State.Kind; k {
	case awaitingDeposit, processing, actionRequired, paused, completed, refunded, expired, failed:
		r.enter(k, now)
	default:
		r.enter(unknown, now)
	}
}

func (r *record) enter(state string, now int64) {
	if r.State != state {
		r.State, r.Since = state, now
	}
}
