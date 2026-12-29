package core

import (
	"math"
	"math/rand"
	"strings"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9*math.Max(1, math.Abs(b)) }

func TestBalanceApplySpotFeeInBase(t *testing.T) {
	b := Balance{USDC: 1000}
	// A spot buy pays its 4 bps in HXMR: USDC falls by the full notional only.
	b.Apply(Fill{Coin: HXMR, Side: Buy, Px: 350, Sz: 1, FeeUSD: 0.14, FeeBase: 0.0004})
	if !near(b.HXMR, 0.9996) || !near(b.USDC, 650) {
		t.Fatalf("%+v", b)
	}
	b.Apply(Fill{Coin: HXMR, Side: Sell, Px: 351, Sz: 0.5, FeeUSD: 0.0702})
	if !near(b.HXMR, 0.4996) || !near(b.USDC, 650+175.5-0.0702) {
		t.Fatalf("%+v", b)
	}
}

func TestBalancePerpFlip(t *testing.T) {
	b := Balance{USDC: 1000}
	b.Apply(Fill{Coin: XMR, Side: Sell, Px: 350, Sz: 2})
	b.Apply(Fill{Coin: XMR, Side: Sell, Px: 360, Sz: 2})
	if !near(b.Perp, -4) || !near(b.PerpEntry, 355) {
		t.Fatalf("%+v", b)
	}
	b.Apply(Fill{Coin: XMR, Side: Buy, Px: 345, Sz: 1}) // +10
	if !near(b.USDC, 1010) || !near(b.PerpEntry, 355) {
		t.Fatalf("%+v", b)
	}
	b.Apply(Fill{Coin: XMR, Side: Buy, Px: 365, Sz: 5}) // closes 3 at -10 each, opens 2 long
	if !near(b.USDC, 980) || !near(b.Perp, 2) || !near(b.PerpEntry, 365) {
		t.Fatalf("%+v", b)
	}
}

// The exchange closes a small position only with an order of exactly its size, so the
// position must be exactly what the exchange writes, however many trades made it.
func TestPositionKeepsItsDecimals(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	b, lots := Balance{USDC: 10000}, 0
	for range 20_000 {
		f := Fill{Coin: XMR, Side: Buy, Px: 350}
		n := 1 + r.Intn(400)
		if r.Intn(2) == 0 {
			f.Side = Sell
		}
		f.Sz = float64(n) / 1000
		b.Apply(f)
		lots += int(f.Side.F()) * n
		if want := float64(lots) / 1000; b.Perp != want {
			t.Fatalf("%.20f, not %.20f", b.Perp, want)
		}
	}
}

// Equity at a fixed price may only change by fees and by the distance between
// fill price and that price, whatever the order of the fills.
func TestEquityConservation(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	b := Balance{USDC: 10000}
	want := 10000.0
	const px = 350.0
	for i := 0; i < 5000; i++ {
		f := Fill{Coin: HXMR, Side: Buy, Px: px * (1 + (r.Float64()-0.5)*0.02), Sz: r.Float64()}
		if r.Intn(2) == 0 {
			f.Side = Sell
		}
		if r.Intn(2) == 0 {
			f.Coin = XMR
			f.Sz = math.Round(f.Sz*1000) / 1000 // it trades in whole lots
			f.FeeUSD = f.Px * f.Sz * 0.00045
			want -= f.FeeUSD
		} else if f.Side == Buy {
			f.FeeBase = f.Sz * 0.0004
			f.FeeUSD = f.FeeBase * f.Px
			want -= f.FeeBase * px
		} else {
			f.FeeUSD = f.Px * f.Sz * 0.0004
			want -= f.FeeUSD
		}
		want += f.Side.F() * f.Sz * (px - f.Px)
		b.Apply(f)
	}
	if got := b.Equity(px, px); math.Abs(got-want) > 1e-6 {
		t.Fatalf("equity %v want %v", got, want)
	}
}

func TestTake(t *testing.T) {
	b := Book{Bids: []Level{{99, 1}, {98, 2}}, Asks: []Level{{101, 1}, {102, 2}}}
	if avg, n := b.Take(Buy, 2, 0); !near(avg, 101.5) || !near(n, 2) {
		t.Fatal(avg, n)
	}
	if avg, n := b.Take(Buy, 2, 101); !near(avg, 101) || !near(n, 1) {
		t.Fatal(avg, n)
	}
	if avg, n := b.Take(Sell, 5, 0); !near(avg, (99+2*98)/3.0) || !near(n, 3) {
		t.Fatal(avg, n)
	}
	if b.SizeAt(Buy, 98) != 2 || b.SizeAt(Sell, 101.5) != 0 {
		t.Fatal("SizeAt")
	}
}

func TestPlain(t *testing.T) {
	for in, want := range map[string]string{
		"  a\n\tb  ": "a b", "x\u200b\u202ey\u0007": "xy", "": "", strings.Repeat("é", 30): strings.Repeat("é", 9) + "…", "a\U000E0041b": "ab",
	} {
		if got := Plain(in, 10); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
