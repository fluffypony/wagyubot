package risk

import (
	"math"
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
	g.Apply(1, m, core.TradeEvent{Coin: core.HXMR, Side: core.Buy, Px: 350, Sz: 1, Buyer: vault, Seller: thief})
	if keys(g) != "" {
		t.Fatal("only selling is an alarm")
	}
	g.Apply(1, m, core.TradeEvent{Coin: core.HXMR, Side: core.Sell, Px: 350, Sz: 1, Buyer: thief, Seller: strings.ToUpper(vault)})
	if g.Limits().Exit != strategy.Urgent {
		t.Fatal("no alarm")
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
	lim := Losses{Day: 0.02, Total: 0.06}
	g := New(Wagyu)
	g.Account(1, 1000, lim, 19, 19, 9)
	if keys(g) != "" {
		t.Fatal(keys(g))
	}
	g.Account(2, 1000, lim, 21, 21, 9)
	if !g.Limits().NoBids || g.Limits().Exit != strategy.Stay {
		t.Fatalf("%+v", g.Limits())
	}
	g.Account(3, 1000, lim, 0, 21, 9) // midnight
	if keys(g) != "" {
		t.Fatal("the daily rule must end with the day")
	}
	g.Account(4, 1000, lim, 0, 61, 9)
	g.Account(5, 1000, lim, 0, 0, 9)
	if keys(g) != "drawdown" || g.Limits().Exit != strategy.Orderly {
		t.Fatal("a drawdown stop must stay")
	}
	g = New(Wagyu)
	g.Account(1, 1000, lim, 0, 0, 0.3)
	if !g.Limits().NoBids || g.Limits().Exit != strategy.Stay {
		t.Fatalf("%+v", g.Limits())
	}
	g.Account(2, 1000, lim, 0, 0, 0.1)
	if g.Limits().Exit != strategy.Orderly {
		t.Fatal("thin margin must close the position even when the softer rule was already active")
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
