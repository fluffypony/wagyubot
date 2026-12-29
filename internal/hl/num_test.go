//go:build !js

package hl

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

var (
	hxmr = Market{Coin: "@1193", Asset: 11193, SzDecimals: 5, Spot: true}
	xmr  = Market{Coin: "XMR", Asset: 224, SzDecimals: 3}
)

func TestRoundPx(t *testing.T) {
	for _, c := range []struct {
		m    Market
		px   float64
		buy  bool
		want string
	}{
		{hxmr, 354.4567, true, "354.45"},  // 5 significant figures, bid rounds down
		{hxmr, 354.4512, false, "354.46"}, // ask rounds up
		{hxmr, 354.10, true, "354.1"},     // already on the grid, both ways
		{hxmr, 354.10, false, "354.1"},    //
		{hxmr, 99.98765, true, "99.987"},  // 3 decimals is the limit for szDecimals 5
		{hxmr, 1234.56, false, "1234.6"},  //
		{hxmr, 123456.7, true, "123456"},  // integers are always valid
		{hxmr, 0.0123456, true, "0.012"},  // decimals win over significant figures
		{xmr, 354.4567, false, "354.46"},  //
		{xmr, 99.98765, true, "99.987"},   // 6-3 decimals
		{xmr, 0, true, "0"},               // unknown price stays zero
	} {
		if got := wire(c.m.RoundPx(c.px, c.buy)); got != c.want {
			t.Errorf("%s %v buy=%v: got %s want %s", c.m.Coin, c.px, c.buy, got, c.want)
		}
	}
}

func TestRoundPxNeverMoreAggressive(t *testing.T) {
	for px := 0.5; px < 2000; px *= 1.0137 {
		for _, m := range []Market{hxmr, xmr} {
			bid, ask := m.RoundPx(px, true), m.RoundPx(px, false)
			if bid > px+1e-9 || ask < px-1e-9 {
				t.Fatalf("%s %v rounds to bid %v ask %v", m.Coin, px, bid, ask)
			}
			if ask-bid > m.Tick(px)*1.0001 {
				t.Fatalf("%s %v: grid wider than one tick: %v %v", m.Coin, px, bid, ask)
			}
		}
	}
}

func TestRoundSzAndWire(t *testing.T) {
	for _, c := range []struct {
		got, want string
	}{
		{wire(hxmr.RoundSz(0.123456789)), "0.12345"},
		{wire(xmr.RoundSz(0.123999)), "0.123"},
		{wire(xmr.RoundSz(0.3)), "0.3"},
		{wire(100), "100"},
		{wire(0.0147), "0.0147"},
		{wire(1670.1), "1670.1"},
		{wire(0), "0"},
	} {
		if c.got != c.want {
			t.Errorf("got %s want %s", c.got, c.want)
		}
	}
}

func TestOneErrorForTheWholeBatch(t *testing.T) {
	raw := func(s ...string) (out []json.RawMessage) {
		for _, x := range s {
			out = append(out, json.RawMessage(x))
		}
		return
	}
	res, err := orderResults(3, raw(`{"error":"Price must be divisible by tick size."}`))
	if err != nil || len(res) != 3 || res[2].Err == nil {
		t.Fatalf("%+v %v", res, err)
	}
	if res, err := orderResults(3, raw(`{"resting":{"oid":7}}`)); err == nil {
		t.Fatalf("one order was accepted, and the answer was used for three: %+v", res)
	}
	if res, err := orderResults(2, nil); err == nil {
		t.Fatalf("no answer counted as success: %+v", res)
	}
}

func TestClockFollowsTheExchange(t *testing.T) {
	c := NewClient("")
	sent := c.here()
	date := func(d time.Duration) string { return sent.Add(d).UTC().Format(http.TimeFormat) }
	c.learnClock(date(90*time.Second), sent)
	was := c.ahead.Load()
	if was < 88_000 || was > 92_000 {
		t.Fatalf("ahead by %d ms, want 90 s", was)
	}
	c.learnClock("nonsense", sent)
	c.learnClock(date(91*time.Second), sent)
	if now := c.ahead.Load(); now != was {
		t.Fatalf("a second of rounding is no difference: %d, and before %d", now, was)
	}
	c.learnClock(date(0), sent)
	if now := c.ahead.Load(); now < -1000 || now > 1000 {
		t.Fatalf("still %d ms off", now)
	}
}
