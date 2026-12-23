package risk

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

const (
	vault   = "0x3980feaade07f42cd5b93916996a4b1afdc113d9"
	hot     = "0x19c46f4bb8f50a74e4cc14d97ac070a0d8bc5221"
	refunds = "0x4c6d679eac539bf7c5a0b7ebd8949ae93b1e5ee9"
	thief   = "0x00000000000000000000000000000000000000ff"
	hour    = 3_600_000
)

func keys(g *Guard) string {
	var k []string
	for _, a := range g.Alarms() {
		if a.Key != "data" { // these tests have no market data
			k = append(k, a.Key)
		}
	}
	return strings.Join(k, ",")
}

func TestIssuerWatch(t *testing.T) {
	now := int64(100 * hour)
	for _, c := range []struct {
		name     string
		from, to string
		hxmr     float64
		ago      int64
		alarm    string
		exit     strategy.Exit
	}{
		{"top-up of the hot wallet", vault, hot, 15_000, 0, "", strategy.Stay},
		{"to the refund wallet", vault, refunds, 8_652, 0, "", strategy.Stay},
		{"to a stranger", vault, thief, 1, 0, "issuer", strategy.Urgent},
		{"known account, unknown size", vault, hot, 19_896_338, 0, "issuer", strategy.Urgent},
		{"to a stranger, just before we started", vault, thief, 500, 5 * hour, "issuer", strategy.Urgent},
		{"old news", vault, thief, 500, 25 * hour, "", strategy.Stay},
		{"normal payout", hot, thief, 1_466, 0, "", strategy.Stay},
		{"huge payout", hot, thief, 6_000, 0, "hot", strategy.Stay},
		{"hot wallet to the refund wallet", hot, refunds, 10_000, 0, "", strategy.Stay},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, m := New(Wagyu), market.New()
			g.Apply(now, m, core.IssuerEvent{Time: now - c.ago, From: c.from, To: c.to, HXMR: c.hxmr})
			g.Apply(now, m, core.TickEvent{})
			if keys(g) != c.alarm || g.Limits().Exit != c.exit {
				t.Fatalf("alarms %q, limits %+v", keys(g), g.Limits())
			}
		})
	}
}

func TestIssuerAlarmStaysUntilAPersonClearsIt(t *testing.T) {
	g, m := New(Wagyu), market.New()
	theft := core.IssuerEvent{Time: 100 * hour, From: vault, To: thief, HXMR: 9}
	g.Apply(100*hour, m, theft)
	for i := range int64(48) {
		g.Apply((100+i)*hour, m, core.TickEvent{})
	}
	if keys(g) != "issuer" {
		t.Fatal("the alarm went away on its own")
	}
	g.Clear(150 * hour)
	g.Apply(150*hour, m, theft) // a reconnect replays the old transfer
	if keys(g) != "" {
		t.Fatal("a transfer that a person has accepted must not raise the alarm again")
	}
	theft.Time = 151 * hour
	if g.Apply(151*hour, m, theft); keys(g) != "issuer" {
		t.Fatal("a new transfer must raise it again")
	}
}

func TestReserveMustNeverTrade(t *testing.T) {
	g, m := New(Wagyu), market.New()
	g.Apply(1, m, core.TradeEvent{Coin: core.HXMR, Time: 1, Side: core.Buy, Px: 350, Sz: 1, Buyer: vault, Seller: thief})
	if keys(g) != "" {
		t.Fatal("only selling is an alarm")
	}
	sale := core.TradeEvent{Coin: core.HXMR, Time: 1, Side: core.Sell, Px: 350, Sz: 1, Buyer: thief, Seller: strings.ToUpper(vault)}
	g.Apply(1, m, sale)
	if g.Limits().Exit != strategy.Flee {
		t.Fatal("no alarm")
	}
	g.Clear(5)
	g.Apply(6, m, sale) // a reconnect replays the old trade
	if keys(g) != "" {
		t.Fatal("a sale that a person has accepted must not raise the alarm again")
	}
	sale.Time = 7
	if g.Apply(7, m, sale); keys(g) != "flee" {
		t.Fatal("a new sale must raise it again")
	}
}

// First a transfer that may be innocent, then the proof that it was not.
func TestIssuerAlarmInTwoSteps(t *testing.T) {
	alarmed := func() (*Guard, *market.Market) {
		g, m := New(Wagyu), quiet(0)
		g.Apply(m.Now, m, core.IssuerEvent{Time: m.Now, From: vault, To: thief, HXMR: 9000})
		g.Apply(m.Now, m, core.TickEvent{})
		if g.Limits().Exit != strategy.Urgent {
			t.Fatalf("%+v", g.Alarms())
		}
		return g, m
	}
	g, m := alarmed()
	g.Apply(m.Now, m, core.TradeEvent{Coin: core.HXMR, Time: m.Now, Side: core.Sell, Px: 350, Sz: 1, Buyer: hot, Seller: thief})
	if g.Limits().Exit != strategy.Flee {
		t.Fatal("the thief sells and the bot waits")
	}
	g, m = alarmed()
	m.Fast = -600
	g.Apply(m.Now, m, core.TickEvent{})
	if g.Limits().Exit != strategy.Flee {
		t.Fatal("the price confirms the theft and the bot waits")
	}
	if n := len(g.Latched()); n != 2 {
		t.Fatalf("%d alarms to remember", n)
	}
	again := New(Wagyu)
	again.Recall(g.Memory())
	if again.Limits() != g.Limits() || !again.Alarms()[0].Latched {
		t.Fatal("a restart cleared the alarm")
	}
	// The same price without an alarm at the issuer is no reason to flee.
	g, m = New(Wagyu), quiet(-600)
	g.Apply(m.Now, m, core.TickEvent{})
	if g.Limits().Exit != strategy.Stay {
		t.Fatal("fled from a cheap price")
	}
}

// quiet is a market with good data and a given premium.
func quiet(premium float64) *market.Market {
	m := market.New()
	m.Recall(market.Memory{Variance: 9, Samples: 100})
	b := core.Book{Bids: []core.Level{{Px: 349.9, Sz: 9}}, Asks: []core.Level{{Px: 350.1, Sz: 9}}}
	m.Apply(100*hour, core.BookEvent{Coin: core.XMR, Book: b})
	m.Apply(100*hour, core.BookEvent{Coin: core.HXMR, Book: b})
	m.Fast = premium
	return m
}

func TestManyPayoutsAddUp(t *testing.T) {
	g, m := New(Wagyu), market.New()
	pay := func(minute int64) {
		at := 100*hour + minute*60_000
		g.Apply(at, m, core.IssuerEvent{Time: at, From: hot, To: thief, HXMR: Wagyu.HotMax * 0.4})
		g.Apply(at, m, core.TickEvent{})
	}
	pay(0)
	pay(6)
	pay(12) // the first is older than ten minutes
	if keys(g) != "" {
		t.Fatal(keys(g))
	}
	pay(13)
	if keys(g) != "hot" || !g.Limits().NoBids {
		t.Fatal("no alarm")
	}
}

// After a reconnect the exchange sends the last payments again, maybe the newest first.
func TestPayoutsCountOnce(t *testing.T) {
	now := int64(100 * hour)
	var day []core.IssuerEvent
	for i := range int64(23) {
		day = append(day, core.IssuerEvent{Time: now - i*hour, From: hot, To: thief, HXMR: Wagyu.HotMax * 0.6, Hash: string(rune('a' + i))})
	}
	g, m := New(Wagyu), market.New()
	for range 3 {
		for _, e := range day {
			g.Apply(now, m, e)
		}
		slices.Reverse(day)
	}
	if g.Apply(now, m, core.TickEvent{}); keys(g) != "" {
		t.Fatalf("%s: %.0f", keys(g), g.hotSum)
	}
	// Two that belong together count together, also when the earlier one comes last.
	g.Apply(now, m, core.IssuerEvent{Time: now - 5*60_000, From: hot, To: thief, HXMR: Wagyu.HotMax * 0.6, Hash: "z"})
	if g.Apply(now, m, core.TickEvent{}); keys(g) != "hot" || math.Abs(g.hotSum-1.2*Wagyu.HotMax) > 1e-9 {
		t.Fatalf("%q: %.0f", keys(g), g.hotSum)
	}
}

func TestSigners(t *testing.T) {
	for _, c := range []struct {
		name  string
		e     core.SignersEvent
		alarm string
	}{
		{"as known", core.SignersEvent{Account: vault, Threshold: 2, Signers: Wagyu.Signers}, ""},
		{"one key is enough", core.SignersEvent{Account: vault, Threshold: 1, Signers: Wagyu.Signers}, "signers"},
		{"a new key", core.SignersEvent{Account: vault, Threshold: 2, Signers: []string{Wagyu.Signers[0], Wagyu.Signers[1], thief}}, "signers"},
		{"no longer a multisig", core.SignersEvent{Account: vault}, "signers"},
		{"somebody else", core.SignersEvent{Account: thief, Threshold: 1}, ""},
	} {
		g := New(Wagyu)
		g.Apply(1, market.New(), c.e)
		if keys(g) != c.alarm {
			t.Errorf("%s: %q", c.name, keys(g))
		}
	}
}

// set must wait before it starts, wait before it ends, and survive flicker.
func TestRuleTiming(t *testing.T) {
	g := New(Wagyu)
	step := func(at int64, on bool, want string) {
		t.Helper()
		g.set(at, "x", on, 10, 20, "", strategy.Limits{Pause: true})
		if keys(g) != want {
			t.Fatalf("at %d: %q, want %q", at, keys(g), want)
		}
	}
	step(100, true, "")
	step(109, true, "")
	step(110, false, "") // flicker starts the wait again
	step(111, true, "")
	step(120, true, "")
	step(121, true, "x")
	step(130, false, "x")
	step(149, false, "x")
	step(150, true, "x") // and also keeps it going
	step(151, false, "x")
	step(170, false, "x")
	step(171, false, "")
}

func TestMoneyRules(t *testing.T) {
	const minute = 60_000
	lim := Losses{Day: 0.02, Total: 0.06}
	g := New(Issuer{})
	at := func(now int64, day, total, room, bare float64) string {
		g.Account(now, Money{Budget: 1000, Day: day, Total: total, Room: room, Bare: bare}, lim)
		return keys(g)
	}
	if k := at(1*minute, 19, 19, 9, 0.5); k != "" {
		t.Fatal(k)
	}
	if k := at(2*minute, 21, 21, 9, 0.5); k != "day" || !g.Limits().NoBids || g.Limits().Exit != strategy.Stay {
		t.Fatalf("%q %+v", k, g.Limits())
	}
	if k := at(3*minute, 11, 21, 9, 0.5); k != "day" {
		t.Fatal("the daily rule comes and goes with the price")
	}
	if k := at(4*minute, 9, 21, 9, 0.5); k != "" {
		t.Fatal("more than half of the loss is gone, and the bot still waits")
	}
	if k := at(4*minute, 19, 21, 9, 0.5); k != "" {
		t.Fatal("the daily rule starts too early the second time")
	}

	// watch looks at the same loss again and again, from one minute to another.
	watch := func(from, to int64, total float64) (k string) {
		for now := from * minute; now <= to*minute; now += minute / 2 {
			k = at(now, 0, total, 9, 0.5)
		}
		return k
	}
	watch(4, 20, 61)
	if k := at(21*minute, 0, 31, 9, 0.5); k != "drawdown" || g.Limits() != (strategy.Limits{NoBids: true}) || !g.Alarms()[0].Latched {
		t.Fatalf("half of the loss is still there: %q %+v", k, g.Limits())
	}
	if k := at(22*minute, 0, 29, 9, 0.5); k != "" {
		t.Fatalf("the price came back within half an hour, and the bot still waits: %q", k)
	}
	watch(50, 60, 61)
	// For two hours the bot sees nothing. Then it starts again.
	if k := watch(180, 190, 61); k != "drawdown" {
		t.Fatalf("sold because of a loss that it did not watch: %q", k)
	}
	old := g
	g = New(Issuer{})
	g.Recall(old.Memory())
	if k := watch(191, 200, 61); k != "drawdown" {
		t.Fatalf("sold too early: %q", k)
	}
	if watch(200, 202, 61); g.Limits().Exit != strategy.Orderly {
		t.Fatal("a loss that stays must close the position, also when the bot starts again in between")
	}
	if at(203*minute, 0, 0, 9, 0.5); g.Limits().Exit != strategy.Orderly {
		t.Fatal("only a person may start the bot again")
	}
	if g.Clear(204 * minute); at(204*minute, 0, 0, 9, 0.5) != "" {
		t.Fatal("not cleared")
	}
	if k := watch(204, 206, 61); k != "drawdown" {
		t.Fatalf("the half hour must begin again: %q", k)
	}
	g.Clear(207 * minute)

	if k := at(210*minute, 0, 0, 0.3, 0.5); k != "margin" || g.Limits().Exit != strategy.Stay {
		t.Fatalf("%q %+v", k, g.Limits())
	}
	if at(211*minute, 0, 0, 0.1, 0.5); g.Limits().Exit != strategy.Orderly {
		t.Fatal("close to liquidation and still in")
	}

	g = New(Issuer{})
	at(1*minute, 0, 0, 9, 3)
	if k := at(1*minute+5_000, 0, 0, 9, 3); k != "" {
		t.Fatal("a hedge needs a few seconds")
	}
	if k := at(2*minute, 0, 0, 9, 3); k != "hedge" {
		t.Fatal("no alarm although the hedge fails")
	}
}

func TestLimitsOnlyTighten(t *testing.T) {
	a := strategy.Limits{Wider: 1, NoBids: true}
	b := strategy.Limits{Shrink: 0.5, Exit: strategy.Orderly}
	got := a.And(b)
	if got != (strategy.Limits{Wider: 1, Shrink: 0.5, NoBids: true, Exit: strategy.Orderly}) || got != b.And(a) || math.Abs(got.Wider) != 1 {
		t.Fatalf("%+v", got)
	}
}
