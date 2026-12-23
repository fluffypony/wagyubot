package main

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// Colour only says what the words say already. Blue is the buy side and orange the
// sell side, as everywhere in WagyuBot.
func (c *cli) paint(code, s string) string {
	if !c.color || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (c *cli) bold(s string) string   { return c.paint("1", s) }
func (c *cli) dim(s string) string    { return c.paint("2", s) }
func (c *cli) good(s string) string   { return c.paint("32", s) }
func (c *cli) bad(s string) string    { return c.paint("31", s) }
func (c *cli) warn(s string) string   { return c.paint("33", s) }
func (c *cli) buy(s string) string    { return c.paint("34", s) }
func (c *cli) sell(s string) string   { return c.paint("38;5;208", s) }
func (c *cli) line(a ...any)          { fmt.Fprintln(c.out, a...) }
func (c *cli) say(f string, a ...any) { c.wrapped("", fmt.Sprintf(f, a...)) }

// row prints a label and its text, wrapped under the text's own start. Only the first
// row of a group has a label.
func (c *cli) row(label, text string) {
	const col = 14
	for i, l := range wrap(text, c.width-col) {
		if i > 0 {
			label = ""
		}
		fmt.Fprintf(c.out, "%s%s%s\n", c.dim(label), strings.Repeat(" ", max(col-utf8.RuneCountInString(label), 1)), l)
	}
}

func (c *cli) wrapped(indent, text string) {
	for _, l := range wrap(text, c.width-len(indent)) {
		fmt.Fprintln(c.out, indent+l)
	}
}

// numbered prints a list whose lines after the first stand under the text.
func (c *cli) numbered(items ...string) {
	for i, item := range items {
		for j, l := range wrap(item, c.width-3) {
			if j == 0 {
				c.line(fmt.Sprintf("%d. %s", i+1, l))
			} else {
				c.line("   " + l)
			}
		}
	}
}

// visible is how many columns a text takes, without its colour codes.
func visible(s string) int {
	n, code := 0, false
	for _, r := range s {
		switch {
		case r == '\x1b':
			code = true
		case code:
			code = r != 'm'
		default:
			n++
		}
	}
	return n
}

// wrap breaks a text at spaces. A word that is too long, such as a path, stays whole.
func wrap(s string, width int) []string {
	width = max(width, 20)
	var out []string
	for _, para := range strings.Split(s, "\n") {
		// Spaces at the start and runs of them line up columns, so they stay.
		l := ""
		for i, w := range strings.Split(para, " ") {
			switch {
			case i == 0:
				l = w
			case w != "" && visible(l)+1+visible(w) > width && strings.TrimSpace(l) != "":
				out = append(out, strings.TrimRight(l, " "))
				l = w
			default:
				l += " " + w
			}
		}
		out = append(out, strings.TrimRight(l, " "))
	}
	return out
}

// table prints columns of equal width. right says which ones hold figures.
func (c *cli) table(head []string, rows [][]string, right ...int) {
	width := make([]int, len(head))
	for _, r := range append([][]string{head}, rows...) {
		for i, v := range r {
			width[i] = max(width[i], visible(v))
		}
	}
	isRight := map[int]bool{}
	for _, i := range right {
		isRight[i] = true
	}
	print := func(r []string, paint func(string) string) {
		var b strings.Builder
		for i, v := range r {
			pad := strings.Repeat(" ", width[i]-visible(v))
			if i > 0 {
				b.WriteString("  ")
			}
			if isRight[i] {
				b.WriteString(pad + v)
			} else {
				b.WriteString(v + pad)
			}
		}
		c.line(paint(strings.TrimRight(b.String(), " ")))
	}
	print(head, c.dim)
	for _, r := range rows {
		print(r, func(s string) string { return s })
	}
}

// usd writes dollars: with cents while they matter.
func usd(x float64) string {
	sign := ""
	if x < 0 {
		sign, x = "-", -x
	}
	if x < 99.995 && x != math.Trunc(x) {
		if s := fmt.Sprintf("%.2f", x); s != "0.00" {
			return sign + "$" + s
		}
		return "$0"
	}
	s := fmt.Sprintf("%.0f", x)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if s == "0" {
		sign = ""
	}
	return sign + "$" + s
}

// gain is usd with a sign and the colour of it.
func (c *cli) gain(x float64) string {
	switch s := usd(x); {
	case s == "$0":
		return s
	case x > 0:
		return c.good("+" + s)
	default:
		return c.bad(s)
	}
}

// when writes a time in the reader's zone: the hour, and the day if it is not today.
func when(ms int64) string {
	t, now := time.UnixMilli(ms), time.Now()
	switch {
	case t.Format(time.DateOnly) == now.Format(time.DateOnly):
		return t.Format("15:04")
	case t.Year() == now.Year():
		return t.Format("2 Jan 15:04")
	}
	return t.Format("2 Jan 2006 15:04")
}

func ago(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return fmt.Sprintf("%.0f seconds", d.Seconds())
	case d < 2*time.Hour:
		return fmt.Sprintf("%.0f minutes", d.Minutes())
	}
	return fmt.Sprintf("%.0f hours", d.Hours())
}

// short is an address that fits on a line.
func short(addr string) string {
	if len(addr) < 12 {
		return addr
	}
	return addr[:6] + "…" + addr[len(addr)-4:]
}
