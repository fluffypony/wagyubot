package core

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Plain makes text from outside harmless to show: one line, no control characters,
// no invisible ones, not longer than n letters.
func Plain(s string, n int) string {
	var out strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case r == utf8.RuneError, unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Co, unicode.Cs, unicode.Variation_Selector):
			continue
		}
		if space && out.Len() > 0 {
			out.WriteByte(' ')
		}
		space = false
		out.WriteRune(r)
	}
	if t := []rune(out.String()); len(t) > n {
		return strings.TrimSpace(string(t[:n-1])) + "…"
	}
	return out.String()
}
