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
	// Hot pays people who bring Monero. HotMax is far more than it ever paid to
	// strangers within ten minutes.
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
	// confirmed: when the issuer alarm is on and HXMR trades this far below Monero,
	// the alarm was right.
	confirmed = -500
	// patience is how long the bot must watch a large loss before it sells because of
	// it. In November HXMR fell by half and was back within a quarter of an hour.
	patience = 1_800_000
	// unseen: a longer time between two looks at the account was not watched.
	unseen = 60_000
)

// Guard applies the rules to the event stream.
type Guard struct {
	Issuer Issuer
	// ClearedAt is when a person last looked at the issuer's transfers and accepted
	// them. Transfers before that do not raise the alarm again.
	ClearedAt int64

	alarms   map[string]*Alarm
	since    map[string]int64 // when a condition with a delay became true
	over     int64            // for how long we watched the total loss above its limit, ms
	looked   int64            // when we last looked at the account
	paid     []payment        // out of the hot wallet to strangers, last day
	hotAt    int64            // when that was last too much
	hotSum   float64
	suspects map[string]bool // accounts that received HXMR from the reserve
}

type payment struct {
	at   int64
	sz   float64
	hash string
}

// New returns a guard for an issuer.
func New(i Issuer) *Guard {
	return &Guard{Issuer: i, alarms: map[string]*Alarm{}, since: map[string]int64{}, suspects: map[string]bool{}}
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
	g.ClearedAt, g.over = now, 0
	clear(g.suspects)
	clear(g.since)
}

// Latched lists the alarms that wait for a person.
func (g *Guard) Latched() []Alarm {
	return slices.DeleteFunc(g.Alarms(), func(a Alarm) bool { return !a.Latched })
}

// Memory is what a guard must know again after a restart.
type Memory struct {
	Alarms    []Alarm `json:"alarms"` // those that do not come back by themselves
	ClearedAt int64   `json:"clearedAt"`
	Over      int64   `json:"over"`
}

// Memory returns what must survive a restart.
func (g *Guard) Memory() Memory {
	return Memory{ClearedAt: g.ClearedAt, Over: g.over,
		// The loss of a day ends at half of the limit where it began.
		Alarms: slices.DeleteFunc(g.Alarms(), func(a Alarm) bool { return !a.Latched && a.Key != "day" })}
}

// Next is the guard of another account. What was wrong with the money of this one does
// not concern it, but it writes to the same disk.
func (g *Guard) Next() *Guard {
	n := New(Issuer{})
	if a := g.alarms["disk"]; a != nil {
		n.alarms["disk"] = a
	}
	return n
}

// Recall brings it back.
func (g *Guard) Recall(m Memory) {
	g.ClearedAt, g.over = m.ClearedAt, m.Over
	for _, a := range m.Alarms {
		g.alarms[a.Key] = &a
	}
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
	held := g.held(now, key, on)
	switch {
	case on && a == nil && held >= hold:
		g.alarms[key] = &Alarm{Key: key, Text: text, Limits: l, Since: now}
	case on && a != nil:
		a.Text, a.Limits = text, l
	case !on && a != nil && held >= calm:
		delete(g.alarms, key)
	}
}

// held says for how long a condition has been in the state it is in.
func (g *Guard) held(now int64, key string, on bool) int64 {
	k := key + map[bool]string{true: "+", false: "-"}[on]
	delete(g.since, key+map[bool]string{true: "-", false: "+"}[on])
	if g.since[k] == 0 {
		g.since[k] = now
	}
	return now - g.since[k]
}

// Apply looks at one event after the market model has seen it.
func (g *Guard) Apply(now int64, m *market.Market, ev core.Event) {
	switch e := ev.(type) {
	case core.IssuerEvent:
		g.transfer(now, e)
	case core.SignersEvent:
		g.signers(now, e)
	case core.TradeEvent:
		seller := strings.ToLower(e.Seller)
		// The exchange sends the last trades again after every reconnect.
		if e.Coin == core.HXMR && e.Time > g.ClearedAt && (g.suspects[seller] || slices.Contains(g.Issuer.Reserve, seller)) {
			g.Latch(now, "flee", "HXMR from Wagyu's reserve is being sold on the market. That must never happen. The bot sells its HXMR at any price.", strategy.Limits{Exit: strategy.Flee})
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
		if e.From == g.Issuer.Hot && !known {
			g.pay(now, e)
		}
		return
	}
	if !known {
		g.suspects[e.To] = true
	}
	switch {
	case !known:
		g.Latch(now, "issuer", fmt.Sprintf("%.0f HXMR left Wagyu's reserve for an account it never used before (%s). XMR1 was stolen this way. The bot sells its HXMR, but not more than 3%% below the fair price.", e.HXMR, short(e.To)),
			strategy.Limits{Exit: strategy.Urgent})
	case e.HXMR > g.Issuer.MaxSend:
		g.Latch(now, "issuer", fmt.Sprintf("%.0f HXMR left Wagyu's reserve in one transfer, more than ever before. The bot sells its HXMR, but not more than 3%% below the fair price.", e.HXMR),
			strategy.Limits{Exit: strategy.Urgent})
	}
}

// pay adds up what the hot wallet pays to strangers within ten minutes. The exchange
// sends the last payments again after every reconnect, and in no certain order.
func (g *Guard) pay(now int64, e core.IssuerEvent) {
	p := payment{e.Time, e.HXMR, e.Hash}
	if slices.Contains(g.paid, p) {
		return
	}
	g.paid = append(slices.DeleteFunc(g.paid, func(p payment) bool { return now-p.at > 86_400_000 }), p)
	for _, end := range g.paid { // the ten minutes that end with any payment from this one on
		if end.at < p.at || end.at >= p.at+600_000 || end.at < g.hotAt {
			continue
		}
		sum := 0.0
		for _, x := range g.paid {
			if x.at <= end.at && x.at > end.at-600_000 {
				sum += x.sz
			}
		}
		if sum > g.Issuer.HotMax {
			g.hotAt, g.hotSum = end.at, sum
		}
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
		if g.alarms["issuer"] != nil && p < confirmed {
			g.Latch(now, "flee", fmt.Sprintf("HXMR left Wagyu's reserve and now trades %.0f%% below Monero. The bot sells its HXMR at any price.", -p/100), strategy.Limits{Exit: strategy.Flee})
		}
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
		fmt.Sprintf("Wagyu's payout account sent %.0f HXMR to strangers within ten minutes, far more than usual. The bot buys no more HXMR for an hour.", g.hotSum), noBids)
	g.set(now, "bridge", m.Bridge != nil && !m.Bridge.CanWithdraw, 0, 600_000,
		"Wagyu's bridge does not pay out Monero right now. The bot buys no more HXMR until it does.", noBids)
	g.set(now, "status", m.Status.Problem != "", 0, 600_000,
		fmt.Sprintf("Wagyu's status page reports %q. The bot buys no more HXMR until it is solved.", m.Status.Problem), noBids)
}

func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Disk keeps the orders away while the bot cannot write anything down: after a restart
// it would not know what it did, nor what it was told.
func (g *Guard) Disk(now int64, err error) {
	g.set(now, "disk", err != nil, 3_000, 3_000, fmt.Sprintf("The bot cannot write to its disk (%v). It places no orders until it can.", err), strategy.Limits{Pause: true})
}

// Key ends the trading while the bot can still sell. Without its key it could no longer
// take its orders down, hedge, or flee when Wagyu's reserve is robbed.
func (g *Guard) Key(now int64, ends bool) {
	g.set(now, "key", ends, 0, 0, "The key that lets the bot trade ends within a day. The bot sells its HXMR and closes the hedge while it still can, and trades again once you approve a new key.", strategy.Limits{Exit: strategy.Orderly})
}

// Losses are the limits on the user's own account, as shares of the budget.
type Losses struct {
	Day   float64 // below the best moment of the last 24 hours
	Total float64 // below the best moment ever
}

// Money is the state of the user's account that the rules look at.
type Money struct {
	Budget     float64
	Day, Total float64 // losses in USD, in the terms of Losses
	Room       float64 // how far the Monero price can move before the exchange closes the hedge
	Bare       float64 // Monero exposure without a hedge, 1 is as much as is normal
}

// Account applies the money rules. A loss limit that was reached counts until the loss
// is below half of it: otherwise it would come and go with every move of the price.
func (g *Guard) Account(now int64, a Money, lim Losses) {
	noBids := strategy.Limits{NoBids: true}
	most := lim.Day
	if g.alarms["day"] != nil {
		most /= 2
	}
	g.set(now, "day", a.Day > most*a.Budget, 0, 0,
		fmt.Sprintf("The bot lost %.1f%% of its budget within a day. It buys no more HXMR until that is less than %g%%.", 100*a.Day/a.Budget, 50*lim.Day), noBids)

	over := a.Total > lim.Total*a.Budget
	if d := now - g.looked; !over {
		g.over = 0
	} else if d > 0 && d < unseen {
		g.over += d
	}
	g.looked = now
	switch {
	case over:
		g.Latch(now, "drawdown", fmt.Sprintf("The bot is %.1f%% of its budget below its best point. It buys no more HXMR until that is less than %g%%, or until you clear this.", 100*a.Total/a.Budget, 50*lim.Total), noBids)
		if g.over >= patience {
			g.Latch(now, "loss", "The large loss has lasted for half an hour. The bot sells its HXMR and stops.", strategy.Limits{Exit: strategy.Orderly})
		}
	case a.Total < lim.Total*a.Budget/2:
		// The price came back, which needs nobody's judgement. Once the bot has sold,
		// the other alarm stays.
		delete(g.alarms, "drawdown")
	}

	g.Position(now, a.Room, a.Bare)
}

// Position applies the rules about the hedge, which need no price of HXMR. Room and
// bare are those of Money.
func (g *Guard) Position(now int64, room, bare float64) {
	noBids := strategy.Limits{NoBids: true}
	g.set(now, "margin", room < 0.35, 0, 60_000,
		fmt.Sprintf("If Monero moves another %.0f%%, the exchange closes the hedge. The bot buys no more HXMR.", 100*room), noBids)
	if room < 0.2 {
		g.Latch(now, "liquidation", fmt.Sprintf("If Monero moves another %.0f%%, the exchange closes the hedge. The bot sells its HXMR and closes the hedge itself.", 100*room), strategy.Limits{Exit: strategy.Orderly})
	}

	g.set(now, "hedge", bare > 2, 30_000, 10_000,
		"The bot cannot get its hedge done, so it carries a Monero price risk. It buys no more HXMR.", noBids)
}
