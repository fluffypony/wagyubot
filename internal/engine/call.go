package engine

import (
	"math"

	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// A call asks the user for Monero that they would sell anyway. It stands while the
// bot has no HXMR to sell and HXMR trades above Monero. Nothing here moves money.

// CallRule are the numbers of the rule. The lab tries others.
type CallRule struct {
	Premium float64 // bps that HXMR must trade above Monero, usually and now
	Cool    int64   // ms from one call to the next, and how long one stands at most
	Delay   int64   // ms that the paper twin takes to send
	Way     int64   // ms that its Monero is then on its way
}

// Calling is the rule that the bot uses.
var Calling = CallRule{Premium: 30, Cool: 8 * 3_600_000, Delay: 100 * 60_000, Way: 20 * 60_000}

const (
	// MinCall is the least Monero worth asking for, in USD.
	MinCall = 100
	// hedgeRoom is how far Monero must still be able to rise once the Monero of a call is
	// hedged. It is well above where the rules of the margin stop the buying.
	hedgeRoom = 0.5
	// termsOld is when the terms of Wagyu's bridge are too old to rely on, ms. The bot
	// reads them every two minutes.
	termsOld = 10 * 60_000
	// settle is how long the market must have been there after a start or a sleep before a
	// call from before it is judged, ms: the alarm about missing data takes a moment to end.
	settle = 10_000
	// Proof is how many calls the paper twin must have followed before the user gets one.
	Proof = 5
)

// Call is the call of one trader.
type Call struct {
	At   int64   `json:"at"`   // when the last one began
	XMR  float64 `json:"xmr"`  // what it asks for now; 0 when none stands
	Made int     `json:"made"` // how many there were

	// Coming is set while Monero is on its way. Nobody who sends it exists yet.
	Coming bool `json:"-"`

	from   int64 // when the market was first there after a start or a sleep
	up     bool  // the call has been judged since then
	unsure bool  // the account is being read again
}

// Stands says whether there is a call that may be shown: one that was judged since the
// last start or sleep, for an account that is certain.
func (c *Call) Stands() bool { return c.up && !c.unsure && c.XMR > 0 }

// Withdraw ends the call that stands. The time until the next one goes on.
func (c *Call) Withdraw() { c.XMR = 0 }

// Step judges the call. Without allowed none may stand. It must run after the trader
// has decided, because what limits the trader ends a call.
func (c *Call) Step(now int64, m *market.Market, t *Trader, r CallRule, allowed bool) {
	t.Expects = c.Coming
	// A clock that was set back would leave the call and its pause to run far too long.
	if c.At-now > 60_000 {
		c.At, c.XMR = now, 0
	}
	if !c.up {
		if m.Problem() != "" || m.Bridge == nil || m.Now-m.BridgeAt > termsOld {
			c.from = 0
			return
		}
		if c.from == 0 || now < c.from {
			c.from = now
		}
		if now-c.from < settle {
			return
		}
		c.up = true
	}
	// While a live account is read again, what it holds is not certain: no call begins
	// and none is shown. The market and the limits still end one.
	c.unsure = !t.Venue.Ready()
	xmr := 0.0
	if allowed && !c.Coming && wants(m, t, r, c.XMR > 0) {
		if xmr = c.XMR; !c.unsure {
			xmr = amount(m, t)
		}
	}
	switch {
	case c.XMR > 0 && now-c.At >= r.Cool:
		c.XMR = 0
	case c.XMR > 0:
		c.XMR = xmr
	case xmr > 0 && !c.unsure && now-c.At >= r.Cool:
		c.At, c.XMR = now, xmr
		c.Made++
	}
}

// wants says whether the market and the trader call for Monero. A call that stands ends
// later than one would begin, at half of the premium: a dip of a minute, or an order of
// HXMR that the bot buys meanwhile, takes nothing from the person who is about to send.
func wants(m *market.Market, t *Trader, r CallRule, stands bool) bool {
	premium, most := r.Premium, t.Params.Clip // less than one order
	if stands {
		premium, most = r.Premium/2, t.Params.Cap
	}
	return m.Problem() == "" && m.Bridge != nil && m.Bridge.CanDeposit && m.Now-m.BridgeAt <= termsOld &&
		m.Bridge.DepositFee == 0 && // the premium asked for leaves no room for a fee
		t.Limits == (strategy.Limits{}) && // nobody's hold, no alarm, and the ladder does not rest
		t.Venue.Balance().HXMR*m.Worth() < most*t.Params.Budget &&
		m.Slow >= premium && m.Fast >= premium
}

// amount is how much XMR a call asks for, or 0 when that is too little to ask, or less than
// Wagyu's bridge takes. It is
// the room below the HXMR limit, but no more than the account can hedge: with the
// short on the perp grown by it, Room must still be hedgeRoom.
func amount(m *market.Market, t *Trader) float64 {
	price, b := m.Price(), t.Venue.Balance()
	room := (t.Params.Cap*t.Params.Budget - b.HXMR*math.Max(m.Worth(), price)) / m.Worth()
	collateral := b.USDC + b.Perp*(price-b.PerpEntry)
	hedge := collateral/(price*(maintenance+(1+maintenance)*hedgeRoom)) - b.HXMR
	xmr := math.Floor(math.Min(room, hedge)*100) / 100
	if xmr*price < MinCall || xmr < m.Bridge.MinXMR {
		return 0
	}
	return xmr
}

// CallTwin is a paper account that follows its own calls, like a slow person: after
// the delay it looks again, and sends only if the call still stands. What it sent
// arrives some blocks later, whatever the premium does. Another account that is like it
// in all else shows what that was worth.
type CallTwin struct {
	Since    int64   `json:"since"` // when this record began
	Call     Call    `json:"call"`
	Followed int     `json:"followed"`
	XMR      float64 `json:"xmr"` // arrived in all
	// Sent is what is on its way, and SentAt since when.
	Sent   float64 `json:"sent"`
	SentAt int64   `json:"sentAt"`
	// Premium is what that Monero was worth more as HXMR than on the perp when it
	// arrived, in USD. The books of the account take HXMR that arrives at its worth, like
	// those of a live account, so profit does not jump; Earned adds this to them.
	Premium float64 `json:"premium"`

	Trader *Trader `json:"-"`
	Alone  *Trader `json:"-"`
}

// Step judges the twin's call, sends the Monero and lets it arrive when it is time.
func (w *CallTwin) Step(now int64, m *market.Market, r CallRule, allowed bool) {
	w.Call.Coming = w.Sent > 0
	w.Call.Step(now, m, w.Trader, r, allowed)
	switch {
	case w.Sent == 0 && w.Call.Stands() && now-w.Call.At >= r.Delay:
		w.Sent, w.SentAt = w.Call.XMR, now
		w.Call.Withdraw()
	case w.Sent > 0 && now-w.SentAt >= r.Way && w.Trader.Receive(m, w.Sent):
		w.Followed++
		w.XMR += w.Sent
		w.Premium += w.Sent * (m.Worth() - m.Price())
		w.Sent = 0
	}
}

// Earned is what the followed calls earned, in USD: the twin's profit less that of the
// other account, with the Monero counted at what it was worth on the perp when it
// arrived, which is what the person gave.
func (w *CallTwin) Earned(m *market.Market) float64 {
	if m.Price() == 0 {
		return 0
	}
	return w.Trader.Score.Profit(w.Trader.Equity(m)) - w.Alone.Score.Profit(w.Alone.Equity(m)) + w.Premium
}

// Proven says whether the calls have shown on paper that they pay.
func (w *CallTwin) Proven(m *market.Market) bool { return w.Followed >= Proof && w.Earned(m) > 0 }
