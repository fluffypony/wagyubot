//go:build !js

package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const dayFile = "../../site/src/try/day.bin"

// The result of 26 November 2026 for $1,000, to the cent, as cmd/lab prints it on the
// same tape: -from 2026-11-25 -adapt -set give=0 -sweep edge=3.5. A change of the
// engine or the strategy changes these, and then the page shows other numbers too.
var pinned = map[string]struct {
	profit, fall float64
	fills        int
}{
	"calm":   {35.60, 73.03, 182},
	"steady": {55.93, 116.58, 190},
	"bold":   {99.65, 170.41, 218},
}

func load(t testing.TB) *day {
	t.Helper()
	raw, err := os.ReadFile(dayFile)
	if err != nil {
		t.Fatal(err)
	}
	d, err := decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func play(t testing.TB, d *day, budget float64, level string) (*replay, []float64, []event) {
	r := newReplay(d, budget, level)
	var frames []float64
	var events []event
	// In pieces, as the page asks for it.
	for more := true; more; {
		more = r.step(600)
		f, e := r.b.take()
		frames, events = append(frames, f...), append(events, e...)
	}
	return r, frames, events
}

func cents(x float64) int64 { return int64(math.Round(x * 100)) }

func TestDay(t *testing.T) {
	d := load(t)
	if day := time.Unix(d.Mark, 0).UTC().Format(time.DateTime); day != "2026-11-26 00:00:00" || d.Mark-d.From != 86_400 || d.To-d.Mark != 86_400 {
		t.Fatal(day, d.From, d.Mark, d.To)
	}
	for level, want := range pinned {
		t.Run(level, func(t *testing.T) {
			t.Parallel()
			r, frames, events := play(t, d, 1000, level)
			s := r.summary()
			if cents(s.Profit) != cents(want.profit) || cents(s.Fall) != cents(want.fall) || s.Fills != want.fills {
				t.Errorf("profit %.2f, fall %.2f, %d fills; want %.2f, %.2f, %d", s.Profit, s.Fall, s.Fills, want.profit, want.fall, want.fills)
			}
			if at := time.Unix(s.FallAt, 0).UTC().Format(time.TimeOnly); at != "15:11:32" {
				t.Error("largest fall at", at)
			}
			// What the page draws agrees with the summary.
			if len(frames) != width*86_400/frameEvery {
				t.Fatal(len(frames)/width, "frames")
			}
			end := frames[len(frames)-width:]
			if int64(end[0]) != d.To || end[11] != s.Value || end[13] != s.Fall || int64(end[14]) != s.FallAt {
				t.Error("last frame", end)
			}
			fills, rules := 0, map[string]bool{}
			for _, e := range events {
				switch e.Kind {
				case "fill":
					fills++
				case "on":
					if e.Text == "" {
						t.Error("a rule without a reason", e.Key)
					}
					rules[e.Key] = true
				}
			}
			// Frames without a trade say so, and the crash shows in those with one.
			low, none := math.Inf(1), 0
			for i := 0; i < len(frames); i += width {
				if math.IsNaN(frames[i+3]) {
					none++
				} else {
					low = math.Min(low, frames[i+3])
				}
			}
			if low > 260 || none == 0 {
				t.Error("lowest trade", low, "and", none, "frames without one")
			}
			if fills != s.Fills || !rules["day"] || !rules["discount"] || !rules["broken"] {
				t.Error(fills, "fills, rules", rules)
			}
		})
	}
}

// The browser build and this one agree to the cent. They differ in the last digits on
// some computers, which fuse a multiplication with an addition.
func TestBrowserBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds for the browser")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs Node")
	}
	wasm := filepath.Join(t.TempDir(), "bot.wasm")
	build := exec.Command("go", "build", "-o", wasm, ".")
	build.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	glue := filepath.Join(strings.TrimSpace(string(root)), "lib", "wasm", "wasm_exec.js")
	d := load(t)
	for level := range pinned {
		t.Run(level, func(t *testing.T) {
			t.Parallel()
			r, _, _ := play(t, d, 1000, level)
			want := r.summary()
			out, err := exec.Command(node, "node.mjs", glue, wasm, dayFile, "1000", level).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			var got summary
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			show := func(s summary) string {
				return fmt.Sprint(cents(s.Start), cents(s.Value), cents(s.Profit), cents(s.Fall), s.FallAt, s.Fills)
			}
			if show(got) != show(want) {
				t.Errorf("the browser build says %s, this one %s", show(got), show(want))
			}
		})
	}
}

// What is cut from a tape folder comes back from the file as it was.
func TestCut(t *testing.T) {
	const mark = 1_795_651_200 // 26 November 2026
	dir := t.TempDir()
	var perp, trades strings.Builder
	for s := mark - 90_000; s < mark+86_400; s++ {
		fmt.Fprintf(&perp, "%d,%.4f\n", s, 400+float64(s%7)/10_000)
	}
	trades.WriteString("1795564000000,401.125,0.00001,1\n") // before the warm-up
	trades.WriteString("1795564800123,399.987,12.34567,-1\n")
	trades.WriteString("1795651200000,400.000,1.00000,1\n")
	os.WriteFile(filepath.Join(dir, "perp.csv"), []byte(perp.String()), 0o644)
	os.WriteFile(filepath.Join(dir, "trades.csv"), []byte(trades.String()), 0o644)
	os.WriteFile(filepath.Join(dir, "funding.csv"), []byte("1795561200,0.5\n1795564800,0.0000125\n1795651200,-0.0010074627\n"), 0o644)
	d, err := cut(dir, mark)
	if err != nil {
		t.Fatal(err)
	}
	file := d.encode()
	back, err := decode(file)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Tape.Trades) != 2 || back.Tape.Trades[0] != d.Tape.Trades[0] || back.Tape.Trades[1] != d.Tape.Trades[1] ||
		back.Premium != d.Premium || d.Premium.At == 0 || back.Tape.Start != d.From-1 || len(back.Tape.Perp) != len(d.Tape.Perp) {
		t.Fatal(d.Premium, back.Premium, back.Tape.Trades)
	}
	if f := back.Tape.Funding; len(f) != 48 || f[1795564800] != 0.0000125 || f[mark] != -0.0010074627 {
		t.Fatal(f)
	}
	for i, v := range d.Tape.Perp {
		if back.Tape.Perp[i] != v {
			t.Fatal("price", i, back.Tape.Perp[i], v)
		}
	}
	for _, bad := range [][]byte{nil, []byte("<html>not found</html>"), file[:len(file)/2], append([]byte{}, file[:len(file)-1]...)} {
		if _, err := decode(bad); err == nil {
			t.Fatal("took a damaged file of", len(bad), "bytes")
		}
	}
}

// The live account quotes, and copes with a clock that is wrong.
func TestLive(t *testing.T) {
	const exchange = int64(1_800_000_000_000)
	for _, off := range []int64{0, 600_000, -600_000} {
		l := newLive(1000, "steady")
		here := exchange + off
		// Two days of candles, from which the market learns the premium and its swing.
		for _, coin := range []string{"@1193", "XMR"} {
			var bars []string
			for i := range 600 {
				px := 400.0
				if coin != "XMR" {
					px = 401 + float64(i%3)
				}
				bars = append(bars, fmt.Sprintf(`{"t":%d,"c":"%v","v":"1"}`, exchange-int64(600-i)*60_000, px))
			}
			l.take(here, "hl.candles", json.RawMessage(fmt.Sprintf(`{"coin":%q,"candles":[%s]}`, coin, strings.Join(bars, ","))))
		}
		for i := range 120 {
			ms := int64(i) * 500
			for coin, px := range map[string]float64{"@1193": 402, "XMR": 400} {
				l.message(here+ms+200, fmt.Appendf(nil, `{"channel":"l2Book","data":{"coin":%q,"time":%d,"levels":[[{"px":"%v","sz":"50"}],[{"px":"%v","sz":"50"}]]}}`, coin, exchange+ms, px-0.2, px+0.2))
			}
			l.tick(here + ms + 210)
		}
		frames, _ := l.b.take()
		if len(frames) == 0 {
			t.Fatal(off, "no frames:", l.b.e.Market.Problem())
		}
		end := frames[len(frames)-width:]
		// It holds no HXMR yet, so it only offers to buy, below what others pay.
		if !(end[5] < 401.8) || !(end[6] < end[5]) || !math.IsNaN(end[8]) || end[11] != 1000 {
			t.Fatal(off, "no quotes", end, l.b.e.Market.Problem())
		}
		if d := l.now(here) - exchange; d < -1000 || d > 1000 {
			t.Fatal(off, "clock is off by", d, "ms")
		}
	}
}
