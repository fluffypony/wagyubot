package market

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
)

// The home page learns the swing from the same candles, in its own code.
func TestTheHomePageMeasuresTheSameSwing(t *testing.T) {
	js, err := os.ReadFile("../../site/src/market.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{fmt.Sprintf("Math.max(%g * Math.sqrt(variance), ", candleSwing), fmt.Sprintf("MEMORY = %d * HOUR;", slowHalf/3_600_000)} {
		if !strings.Contains(string(js), want) {
			t.Errorf("site/src/market.js does not have %q", want)
		}
	}
}

func book(mid, half float64) core.Book {
	b := core.Book{}
	for i := range 5 {
		d := half * float64(i+1) / 1e4
		b.Bids = append(b.Bids, core.Level{Px: mid * (1 - d), Sz: 1})
		b.Asks = append(b.Asks, core.Level{Px: mid * (1 + d), Sz: 1})
	}
	return b
}

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s = %.4f, want %.4f", what, got, want)
	}
}

// run feeds both books every second from a time, with prices as functions of the second.
func run(m *Market, from, seconds int64, perp, premium func(s int64) float64) {
	for s := range seconds {
		now := (from + s) * 1000
		p := perp(s)
		m.Apply(now, core.BookEvent{Coin: core.XMR, Book: book(p, 1)})
		m.Apply(now, core.BookEvent{Coin: core.HXMR, Book: book(p*(1+premium(s)/1e4), 5)})
		m.Apply(now, core.TickEvent{})
	}
}

func flat(x float64) func(int64) float64 { return func(int64) float64 { return x } }

func TestPremium(t *testing.T) {
	m := New()
	m.Seed(30)
	run(m, 1000, 1, flat(350), flat(30))
	near(t, "fast at the start", m.Fast, 30, 0.01)
	run(m, 1001, 60, flat(350), flat(50))
	near(t, "fast after one half-life", m.Fast, 40, 0.5)
	near(t, "slow hardly moves in a minute", m.Slow, 30, 0.05)
	near(t, "worth", m.Worth(), 350*(1+m.Fast/1e4), 1e-9)
	near(t, "fair", m.Fair(), 350*(1+m.Slow/1e4), 1e-9)
}

func TestSeedFromCandles(t *testing.T) {
	m := New()
	var spot, perp []core.Candle
	for i := range int64(400) { // 5-minute candles, 33 hours: premium 0, then 60 for one half-life
		p := 0.0
		if i >= 400-slowHalf/300_000 {
			p = 60
		}
		perp = append(perp, core.Candle{Time: i * 300_000, Close: 350, Volume: 1})
		spot = append(spot, core.Candle{Time: i * 300_000, Close: 350 * (1 + p/1e4), Volume: 1})
	}
	spot = append(spot, core.Candle{Time: 400 * 300_000, Close: 1, Volume: 0}) // no trades: must be ignored
	m.Apply(1, core.CandlesEvent{Coin: core.HXMR, Candles: spot})
	if m.Problem() == "" || m.seeded {
		t.Fatal("one market alone teaches nothing")
	}
	m.Apply(1, core.CandlesEvent{Coin: core.XMR, Candles: perp})
	near(t, "slow", m.Slow, 30, 0.3)
	if m.Swing() <= 0 {
		t.Fatal("candles must also teach the swing")
	}
	run(m, 200_000, 1, flat(350), flat(10))
	near(t, "live data must not overwrite what history taught", m.Slow, 30, 0.3)
}

func TestSwingFromCandles(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	// The premium wanders; candles see its last trade, on either side of the spread.
	learn := func(move float64) (m, truth *Market) {
		var spot, perp []core.Candle
		m, truth = New(), New()
		truth.Seed(0)
		prem := 0.0
		for i := range int64(2000) {
			prem = prem*0.97 + r.NormFloat64()*move
			perp = append(perp, core.Candle{Time: i * 60_000, Close: 350, Volume: 1})
			spot = append(spot, core.Candle{Time: i * 60_000, Close: 350 * (1 + (prem+float64(1-2*r.IntN(2))*6)/1e4), Volume: float64(r.IntN(2))})
			run(truth, 1_000_000+i*60, 60, flat(350), flat(prem))
		}
		m.Apply(1, core.CandlesEvent{Coin: core.HXMR, Candles: spot})
		m.Apply(1, core.CandlesEvent{Coin: core.XMR, Candles: perp})
		return m, truth
	}
	for _, move := range []float64{20, 8, 5} { // a rough guess is all we need for the first hour
		m, truth := learn(move)
		if q := m.Swing() / truth.Swing(); q < 0.6 || q > 1.6 {
			t.Errorf("moves of %g: candles say %.1f, the live model says %.1f", move, m.Swing(), truth.Swing())
		}
	}

	m, truth := learn(5)
	m.premVar *= 9 // a guess that is three times too large
	for i := range int64(180) {
		run(m, 1_000_000+i*60, 60, flat(350), flat(0))
	}
	if q := m.Swing() / truth.Swing(); q > 1.6 {
		t.Errorf("three hours later a wrong guess still counts: %.1f instead of %.1f", m.Swing(), truth.Swing())
	}

	again := New()
	again.Recall(truth.Memory())
	if again.Swing() != truth.Swing() || again.Slow != truth.Slow {
		t.Fatal("a restart must remember")
	}
}

func TestProblem(t *testing.T) {
	m := New()
	if m.Problem() != "waiting for market data" {
		t.Fatal(m.Problem())
	}
	m.Seed(0)
	run(m, 1000, 60, flat(350), flat(0))
	if m.Problem() != "learning how the premium moves" {
		t.Fatal(m.Problem())
	}
	run(m, 1060, 700, flat(350), flat(0))
	if m.Problem() != "" {
		t.Fatal(m.Problem())
	}
	// Nobody touches the books for a minute, but the exchange still talks.
	for quiet := m.Now; m.Now < quiet+60_000; {
		m.Apply(m.Now+1000, core.CtxEvent{Coin: core.XMR, Oracle: 350})
		m.Apply(m.Now, core.TickEvent{})
		if m.Problem() != "" {
			t.Fatal("a quiet book is not a stale one:", m.Problem())
		}
	}
	for quiet := m.Now; m.Now < quiet+quietAfter; {
		m.Apply(m.Now+1000, core.CtxEvent{Coin: core.XMR, Oracle: 350})
	}
	if m.Problem() != "market data is stale" {
		t.Fatal("no book for minutes:", m.Problem())
	}
	run(m, m.Now/1000+1, 1, flat(350), flat(0))
	last := m.Now
	m.Apply(last+StaleAfter+1, core.TickEvent{})
	if m.Problem() != "market data is stale" {
		t.Fatal(m.Problem())
	}
	run(m, last/1000+60, 1, flat(350), flat(0))
	if m.Problem() != "" {
		t.Fatal(m.Problem())
	}
	m.Apply(m.Now, core.BookEvent{Coin: core.HXMR, Book: core.Book{Bids: []core.Level{{Px: 1, Sz: 1}}}})
	if m.Problem() != "an order book has only one side" {
		t.Fatal(m.Problem())
	}
	run(m, m.Now/1000+1, 1, flat(350), flat(0))
	m.Apply(m.Now, core.LinkEvent{Feed: "hyperliquid"})
	if m.Problem() != "waiting for market data" {
		t.Fatal(m.Problem())
	}
}

func TestSwingFollowsThePremiumOnly(t *testing.T) {
	m := New()
	m.Seed(0)
	// The perp moves while the premium stands still. HXMR follows a second later here,
	// as it does in reality, and that must not look like a moving premium.
	run(m, 1000, 3600, func(s int64) float64 { return 350 + math.Sin(float64(s)/160) }, flat(20))
	near(t, "swing of a constant premium", m.Swing(), 0, 0.1)
	if m.Vol() < 2 {
		t.Fatalf("vol = %.1f, the perp moves a lot", m.Vol())
	}
	// Now the premium steps by 30 bps every ten minutes.
	run(m, 4600, 7200, flat(350), func(s int64) float64 { return 20 + 30*float64(s/600%2) })
	if s := m.Swing(); s < 3 || s > 10 {
		t.Fatalf("swing = %.1f", s)
	}
}

func TestMoveAndGap(t *testing.T) {
	m := New()
	m.Seed(0)
	quote := func(s int64, px float64) {
		m.Apply((1000+s)*1000, core.QuoteEvent{Venue: "kraken", Bid: px - 0.1, Ask: px + 0.1})
	}
	for s := range int64(600) {
		run(m, 1000+s, 1, flat(350), flat(0))
		quote(s, 350.35) // always 10 bps higher: that is normal for this venue
	}
	gap, n := m.Gap()
	near(t, "gap", gap, 0, 0.5)
	if n != 1 {
		t.Fatalf("%d venues", n)
	}
	for s := range int64(30) {
		run(m, 1600+s, 1, flat(357), flat(0))
		quote(600+s, 350.35)
	}
	gap, _ = m.Gap()
	near(t, "gap after only one venue moved", gap, 200, 10)
	near(t, "one-minute move", m.Move(1), 200, 1)
	m.Apply(m.Now+20_000, core.TickEvent{})
	if _, n := m.Gap(); n != 0 {
		t.Fatal("an old quote must not count")
	}
}

// The books from before a sleep say nothing about now.
func TestAfterASleepTheBooksDoNotCount(t *testing.T) {
	m := New()
	m.Seed(30)
	run(m, 1000, 30, flat(350), flat(30))
	m.Apply(1_030_000, core.PowerEvent{Sleeping: true})
	if p := m.Problem(); p == "waiting for market data" {
		t.Fatal("the books count until the computer is awake")
	}
	m.Apply(1_030_100, core.PowerEvent{})
	if p := m.Problem(); p != "waiting for market data" {
		t.Fatalf("%q", p)
	}
	run(m, 1031, 1, flat(350), flat(30))
	if p := m.Problem(); p == "waiting for market data" {
		t.Fatalf("%q", p)
	}
}
