// Package risk holds the rules that stop or slow the bot. They are fixed code: no
// model and no text from outside takes part. A rule can only make trading safer.
package risk

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// Alarm is one active rule.
type Alarm struct {
	Key    string          `json:"key"`
	Text   string          `json:"text"` // what happened and what the bot does about it
	Limits strategy.Limits `json:"limits"`
	Since  int64           `json:"since"`
	// Latched alarms stay until a person clears them, even when the cause is gone.
	Latched bool `json:"latched"`
}

// Issuer describes the accounts that hold Wagyu's HXMR, and what is normal for them.
type Issuer struct {
	// Reserve accounts hold the HXMR that nobody owns yet. They never trade, and they
	// send only to Known accounts, at most MaxSend at a time.
	Reserve []string
	Known   []string
	MaxSend float64
	// Hot pays people who bring Monero. HotMax is well above its largest payment so far.
	Hot    string
	HotMax float64
	// Threshold of Signers controls each reserve account.
	Threshold int
	Signers   []string
}

// Wagyu is how HXMR was set up on 23 December 2026, read from the public ledger.
var Wagyu = Issuer{
	Reserve: []string{"0x3980feaade07f42cd5b93916996a4b1afdc113d9", "0x429c7679b01c8f27c4e38b2d04b176f13d2be9ba"},
	Known: []string{"0x19c46f4bb8f50a74e4cc14d97ac070a0d8bc5221", "0x3980feaade07f42cd5b93916996a4b1afdc113d9",
		"0x4c6d679eac539bf7c5a0b7ebd8949ae93b1e5ee9"},
	MaxSend:   20_000,
	Hot:       "0x19c46f4bb8f50a74e4cc14d97ac070a0d8bc5221",
	HotMax:    3_000,
	Threshold: 2,
	Signers: []string{"0x4f04b7edd8e26b0fa5bd97b289ac2b62f95ce5fb", "0xb05f8bdac0bd5e9238fb2b9d022968b27938a3ef",
		"0xcee2023314ba49fec76d6d63d74c36c1b63418b5"},
}

// Watched lists the accounts whose transfers the bot follows.
func (i Issuer) Watched() []string { return append(slices.Clone(i.Reserve), i.Hot) }

const (
	// deepDiscount: anyone may turn HXMR into real Monero for 2%. When it trades
	// more than this below Monero, people doubt that they would get paid.
	deepDiscount = -250
	// highPremium: anyone may turn Monero into HXMR for free. When it trades this
	// far above, deposits are stuck or somebody is squeezed; do not buy more.
	highPremium = 400
	// broken: beyond this in either direction the price means nothing.
	broken = 700
)

// Guard applies the rules to the event stream.
type Guard struct {
	Issuer Issuer
	// ClearedAt is when a person last looked at the issuer's transfers and accepted
	// them. Transfers before that do not raise the alarm again.
	ClearedAt int64

	alarms map[string]*Alarm
	since  map[string]int64 // when a condition with a delay became true
	hotAt  int64            // last large payment out of the hot wallet
	hotSum float64
}

// New returns a guard for an issuer.
func New(i Issuer) *Guard {
	return &Guard{Issuer: i, alarms: map[string]*Alarm{}, since: map[string]int64{}}
}

// Alarms lists what is active, strictest first.
func (g *Guard) Alarms() []Alarm {
	out := make([]Alarm, 0, len(g.alarms))
	for _, a := range g.alarms {
		out = append(out, *a)
	}
	slices.SortFunc(out, func(a, b Alarm) int {
		if d := severity(b.Limits) - severity(a.Limits); d != 0 {
			return d
		}
		return strings.Compare(a.Key, b.Key)
	})
	return out
}

func severity(l strategy.Limits) int {
	switch {
	case l.Exit != strategy.Stay:
		return 3 + int(l.Exit)
	case l.Pause:
		return 3
	case l.NoBids || l.NoAsks:
		return 2
	}
	return 1
}

// Limits is the strictest combination of all active rules.
func (g *Guard) Limits() (l strategy.Limits) {
	for _, a := range g.alarms {
		l = l.And(a.Limits)
	}
	return l
}

// Clear removes latched alarms. Only a person may ask for this.
func (g *Guard) Clear(now int64) {
	for k, a := range g.alarms {
		if a.Latched {
			delete(g.alarms, k)
		}
	}
	g.ClearedAt = now
}

// Latch raises an alarm that only a person can clear.
func (g *Guard) Latch(now int64, key, text string, l strategy.Limits) {
	if a := g.alarms[key]; a == nil || !a.Latched {
		g.alarms[key] = &Alarm{Key: key, Text: text, Limits: l, Since: now, Latched: true}
	}
}

// set turns a rule on or off. A condition must hold for hold ms before it counts,
// and an active rule ends once the condition has been false for calm ms.
func (g *Guard) set(now int64, key string, on bool, hold, calm int64, text string, l strategy.Limits) {
	a := g.alarms[key]
	if a != nil && a.Latched {
		return
	}
	// since remembers when the condition last changed to the state it is in.
	k := key + map[bool]string{true: "+", false: "-"}[on]
	delete(g.since, key+map[bool]string{true: "-", false: "+"}[on])
	if g.since[k] == 0 {
		g.since[k] = now
	}
	held := now - g.since[k]
	switch {
	case on && a == nil && held >= hold:
		g.alarms[key] = &Alarm{Key: key, Text: text, Limits: l, Since: now}
	case on && a != nil:
		a.Text, a.Limits = text, l
	case !on && a != nil && held >= calm:
		delete(g.alarms, key)
	}
}

// Apply looks at one event after the market model has seen it.
func (g *Guard) Apply(now int64, m *market.Market, ev core.Event) {
	switch e := ev.(type) {
	case core.IssuerEvent:
		g.transfer(now, e)
	case core.SignersEvent:
		g.signers(now, e)
	case core.TradeEvent:
		if e.Coin == core.HXMR && slices.Contains(g.Issuer.Reserve, strings.ToLower(e.Seller)) {
			g.Latch(now, "issuer", "Wagyu's own HXMR reserve is being sold on the market. That must never happen. Selling all HXMR.", strategy.Limits{Exit: strategy.Urgent})
		}
	case core.TickEvent:
		g.look(now, m)
	}
}

func (g *Guard) transfer(now int64, e core.IssuerEvent) {
	if e.Time <= g.ClearedAt || now-e.Time > 86_400_000 {
		return
	}
	known := slices.Contains(g.Issuer.Known, e.To)
	if !slices.Contains(g.Issuer.Reserve, e.From) {
		if e.From == g.Issuer.Hot && !known && e.HXMR > g.Issuer.HotMax {
			g.hotAt, g.hotSum = e.Time, e.HXMR
		}
		return
	}
	switch {
	case !known:
		g.Latch(now, "issuer", fmt.Sprintf("%.0f HXMR left Wagyu's reserve for an account it never used before (%s). XMR1 was stolen this way. Selling all HXMR.", e.HXMR, short(e.To)),
			strategy.Limits{Exit: strategy.Urgent})
	case e.HXMR > g.Issuer.MaxSend:
		g.Latch(now, "issuer", fmt.Sprintf("%.0f HXMR left Wagyu's reserve in one transfer, more than ever before. Selling all HXMR.", e.HXMR),
			strategy.Limits{Exit: strategy.Urgent})
	}
}

func (g *Guard) signers(now int64, e core.SignersEvent) {
	if !slices.Contains(g.Issuer.Reserve, strings.ToLower(e.Account)) {
		return
	}
	same := e.Threshold >= g.Issuer.Threshold && len(e.Signers) == len(g.Issuer.Signers)
	for _, s := range e.Signers {
		same = same && slices.Contains(g.Issuer.Signers, strings.ToLower(s))
	}
	if !same {
		g.Latch(now, "signers", "The keys that control Wagyu's HXMR reserve have changed. The bot buys no more HXMR until you have checked why.",
			strategy.Limits{NoBids: true})
	}
}

func short(addr string) string {
	if len(addr) < 12 {
		return addr
	}
	return addr[:6] + "…" + addr[len(addr)-4:]
}

func (g *Guard) look(now int64, m *market.Market) {
	noBids := strategy.Limits{NoBids: true}
	pause := strategy.Limits{Pause: true}

	fresh := m.Problem() == ""
	g.set(now, "data", !fresh, 0, 2_000, sentence(m.Problem())+". No quotes until it is back.", pause)
	if fresh {
		p := m.Fast
		g.set(now, "broken", math.Abs(p) > broken, 10_000, 600_000,
			fmt.Sprintf("HXMR trades %.1f%% away from Monero. That price means nothing, so the bot waits.", p/100), pause)
		g.set(now, "discount", p < deepDiscount, 60_000, 600_000,
			fmt.Sprintf("HXMR trades %.1f%% below Monero, more than it costs to withdraw. The bot buys no more until that ends.", -p/100), noBids)
		g.set(now, "premium", p > highPremium, 60_000, 600_000,
			fmt.Sprintf("HXMR trades %.1f%% above Monero although deposits are free. The bot buys no more until that ends.", p/100), noBids)

		gap, venues := m.Gap()
		g.set(now, "venues", venues > 0 && math.Abs(gap) > 100, 5_000, 60_000,
			fmt.Sprintf("Hyperliquid's Monero price is %.1f%% away from other exchanges.", gap/100), pause)

		move, usual := math.Abs(m.Move(1)), m.Vol()
		g.set(now, "fast", usual > 0 && move > math.Max(80, 6*usual), 0, 300_000,
			fmt.Sprintf("Monero moved %.1f%% in a minute. Quotes stand further out for a while.", move/100), strategy.Limits{Wider: 1, Shrink: 0.5})
	}
	g.set(now, "hot", g.hotAt != 0 && now-g.hotAt < 3_600_000, 0, 0,
		fmt.Sprintf("Wagyu's payout account sent %.0f HXMR at once, far more than usual. The bot buys no more HXMR for an hour.", g.hotSum), noBids)
	g.set(now, "bridge", m.Bridge != nil && !m.Bridge.CanWithdraw, 0, 600_000,
		"Wagyu's bridge does not pay out Monero right now. The bot buys no more HXMR until it does.", noBids)
	g.set(now, "status", m.Status.Problem != "", 0, 600_000,
		"Wagyu reports a problem ("+m.Status.Problem+"). The bot buys no more HXMR until it is solved.", noBids)
}

func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Losses are the limits on the user's own account, as shares of the budget.
type Losses struct {
	Day   float64 // lost since midnight UTC
	Total float64 // lost since the best moment
}

// Account applies the money rules. day and total are losses in USD (positive), cover
// is the free USDC divided by the size of the perp position.
func (g *Guard) Account(now int64, budget float64, lim Losses, day, total, cover float64) {
	g.set(now, "day", day > lim.Day*budget, 0, 0,
		fmt.Sprintf("The bot lost %.1f%% of its budget today. It buys no more HXMR until midnight UTC.", 100*day/budget), strategy.Limits{NoBids: true, Wider: 0.5})
	if total > lim.Total*budget {
		g.Latch(now, "drawdown", fmt.Sprintf("The bot is %.1f%% of its budget below its best point. It sells its HXMR and stops.", 100*total/budget),
			strategy.Limits{Exit: strategy.Orderly})
	}
	g.set(now, "margin", cover < 0.35, 0, 60_000,
		"The dollars behind the hedge are getting low. The bot buys no more HXMR.", strategy.Limits{NoBids: true})
	if cover < 0.2 {
		g.Latch(now, "margin", "The dollars behind the hedge are nearly used up. The bot sells its HXMR and closes the hedge.", strategy.Limits{Exit: strategy.Orderly})
	}
}
