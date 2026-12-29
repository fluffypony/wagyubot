package hl

import (
	"math"
	"strconv"
	"strings"
)

// Num is a number that the API sends as a JSON string.
type Num float64

func (n *Num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" || s == "" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	*n = Num(f)
	return err
}

// F returns the plain float.
func (n Num) F() float64 { return float64(n) }

// Market describes one order book and its price and size grid.
type Market struct {
	Coin       string // name in the info and WebSocket APIs: "@1193" or "XMR"
	Asset      int    // asset ID used in orders
	Token      int    // index of the base token, spot only
	SzDecimals int
	Spot       bool
	Name       string // display name: "HXMR/USDC"
	MaxLev     int    // perps only
}

func (m Market) pxDecimals() int {
	if m.Spot {
		return 8 - m.SzDecimals
	}
	return 6 - m.SzDecimals
}

// RoundPx moves a price onto the grid: at most 5 significant figures and a
// market-specific number of decimals. Bids round down and asks round up, so
// rounding never makes a quote more aggressive than asked. Integers are always valid.
func (m Market) RoundPx(px float64, buy bool) float64 {
	if px <= 0 || math.IsNaN(px) || math.IsInf(px, 0) {
		return 0
	}
	decimals := m.pxDecimals()
	if sig := 4 - int(math.Floor(math.Log10(px))); sig < decimals {
		decimals = max(sig, 0)
	}
	return roundDir(px, decimals, !buy)
}

// RoundSz rounds a size down to the lot size.
func (m Market) RoundSz(sz float64) float64 { return roundDir(sz, m.SzDecimals, false) }

// Tick is the smallest price step at px.
func (m Market) Tick(px float64) float64 {
	if px <= 0 {
		return 0
	}
	decimals := m.pxDecimals()
	if sig := 4 - int(math.Floor(math.Log10(px))); sig < decimals {
		decimals = max(sig, 0)
	}
	return math.Pow10(-decimals)
}

// roundDir rounds to a number of decimals, up or down, and ignores float noise
// far below one step so that 354.10 stays 354.10.
func roundDir(x float64, decimals int, up bool) float64 {
	scale := math.Pow10(decimals)
	scaled := x * scale
	nearest := math.Round(scaled)
	if math.Abs(scaled-nearest) > 1e-6 {
		if up {
			nearest = math.Ceil(scaled)
		} else {
			nearest = math.Floor(scaled)
		}
	}
	return nearest / scale
}

// wire formats a number the way the exchange hashes it: no exponent, no trailing zeros.
func wire(x float64) string {
	s := strconv.FormatFloat(x, 'f', 8, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}
