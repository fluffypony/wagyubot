package drain

import (
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Amounts of coins are whole numbers of the smallest unit of a coin, and never floats:
// an ordinary amount of a meme coin does not fit in 64 bits, and the last unit counts.

// parseAmount reads an amount of a coin as a person types it: 1330200.5 means that many
// whole coins.
func parseAmount(text string, decimals int) (*big.Int, error) {
	text = strings.TrimSpace(text)
	whole, fraction, _ := strings.Cut(text, ".")
	digits := whole + fraction
	switch {
	case digits == "" || strings.Trim(digits, "0123456789") != "":
		return nil, errors.New("write the amount with digits only, with a point before the decimals and no commas")
	case len(strings.TrimRight(fraction, "0")) > decimals:
		return nil, fmt.Errorf("this coin has at most %d decimals", decimals)
	case len(strings.TrimLeft(whole, "0"))+decimals > 78:
		return nil, errors.New("that amount is too large")
	}
	fraction = strings.TrimRight(fraction, "0")
	n, _ := new(big.Int).SetString(whole+fraction+strings.Repeat("0", decimals-len(fraction)), 10)
	if n == nil || n.Sign() <= 0 {
		return nil, errors.New("type an amount above zero")
	}
	return n, nil
}

// wholes writes an amount of the smallest unit in whole coins, exactly.
func wholes(atomic string, decimals int) string {
	atomic = strings.TrimLeft(atomic, "0")
	if decimals > 0 {
		if len(atomic) <= decimals {
			atomic = strings.Repeat("0", decimals-len(atomic)+1) + atomic
		}
		atomic = strings.TrimRight(atomic[:len(atomic)-decimals]+"."+atomic[len(atomic)-decimals:], "0")
		return strings.TrimSuffix(atomic, ".")
	}
	if atomic == "" {
		return "0"
	}
	return atomic
}

// grouped puts commas between the thousands, for reading.
func grouped(number string) string {
	whole, fraction, point := strings.Cut(number, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if point {
		return whole + "." + fraction
	}
	return whole
}

// amount is how much of a coin, for a sentence.
func amount(atomic string, c Coin) string { return grouped(wholes(atomic, c.Decimals)) }

// remaining is what is left of an amount after what arrived, or "" when nothing is.
func remaining(asked, arrived string) string {
	a, ok := new(big.Int).SetString(asked, 10)
	b, ok2 := new(big.Int).SetString(arrived, 10)
	if !ok || !ok2 || a.Sub(a, b).Sign() <= 0 {
		return ""
	}
	return a.String()
}

// usdc is an amount of USDC on Hyperliquid in dollars, rounded down to the cent.
func usdc(atomic string) string {
	n, ok := new(big.Int).SetString(atomic, 10)
	if !ok {
		return ""
	}
	cents := n.Div(n, big.NewInt(1_000_000)).String() // 8 places, of which 2 stay
	return grouped(wholes(cents, 2))
}

// dollars reads a figure in dollars that Wagyu sent, or nil.
func dollars(s string) *big.Rat {
	if len(s) > 40 || strings.Trim(s, "0123456789.") != "" {
		return nil
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil
	}
	return r
}

// inUSDC is an amount of USDC on Hyperliquid as a number.
func inUSDC(atomic string) *big.Rat {
	n, ok := new(big.Int).SetString(atomic, 10)
	if !ok {
		return new(big.Rat)
	}
	return new(big.Rat).SetFrac(n, new(big.Int).Exp(big.NewInt(10), big.NewInt(wagyu.USDCDecimals), nil))
}
