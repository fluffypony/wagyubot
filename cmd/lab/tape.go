package main

import (
	"bufio"
	"encoding/csv"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
)

// A tape is a list of real trades and a price of the perp for every second. There
// is no order book, so one is drawn around the last trades. That is enough to learn
// which trades would have reached an order at a given distance, but not who else stood
// there: our order is the first at its price, unless -ahead says otherwise.

func rows(path string, each func([]float64)) {
	f, err := os.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	in := csv.NewReader(bufio.NewReaderSize(f, 1<<20))
	in.ReuseRecord = true
	for {
		rec, err := in.Read()
		if err == io.EOF {
			return
		}
		if err != nil {
			log.Fatal(err)
		}
		v := make([]float64, len(rec))
		for i, s := range rec {
			if v[i], err = strconv.ParseFloat(s, 64); err != nil {
				log.Fatal(err)
			}
		}
		each(v)
	}
}

const (
	delay      = 450 // ms from the exchange to us
	halfSpread = 6   // bps, of the drawn HXMR book
)

// tape plays trades between two Unix times. It calls watch every second, and report
// every so many.
func tape(dir string, from, to int64, e *engine.Engine, watch func(now int64), every int64, report func(now int64)) (first, last int64) {
	var perp, trades [][]float64
	rows(filepath.Join(dir, "perp.csv"), func(v []float64) { perp = append(perp, v) })
	rows(filepath.Join(dir, "trades.csv"), func(v []float64) { trades = append(trades, v) })
	start := int64(perp[0][0])

	// Learn the usual premium from everything before the start.
	var slow, fast float64
	var at float64
	i := 0
	prem := func(tr []float64) float64 {
		k := int64(tr[0])/1000 - start - 1 // a second's price is its last one, so use the second before
		if k < 0 || k >= int64(len(perp)) {
			return math.NaN()
		}
		return core.Bps(tr[1]/perp[k][1]-1) - tr[3]*halfSpread
	}
	learn := func(tr []float64) {
		p := prem(tr)
		if math.IsNaN(p) {
			return
		}
		if at == 0 {
			slow, fast = p, p
		} else {
			dt := tr[0] - at
			slow += (fast - slow) * (1 - math.Exp2(-dt/(6*3_600_000)))
			fast += (p - fast) * (1 - math.Exp2(-(dt+5000)/60_000))
		}
		at = tr[0]
	}
	for ; i < len(trades) && int64(trades[i][0]) < from*1000; i++ {
		learn(trades[i])
	}
	e.Market.Seed(slow)

	book := func(ms int64, mid, half float64, sizes ...float64) core.Book {
		b := core.Book{Time: ms}
		for n, usd := range sizes {
			d := half * float64(int(1)<<n) / 1e4
			b.Bids = append(b.Bids, core.Level{Px: mid * (1 - d), Sz: usd / mid})
			b.Asks = append(b.Asks, core.Level{Px: mid * (1 + d), Sz: usd / mid})
		}
		return b
	}
	for s := from; s < to && s-start < int64(len(perp)); s++ {
		p := perp[s-start-1][1]
		ms := s * 1000
		if first == 0 {
			first = ms
		}
		last = ms
		if s%every == 0 {
			report(ms)
		}
		// The tick comes last. A hedge that is on its way must meet the first price after
		// it arrives, not the one before.
		events := []core.Event{
			core.BookEvent{Coin: core.XMR, Book: book(ms, p, 1, 5000, 20000)},
			core.BookEvent{Coin: core.HXMR, Book: book(ms, p*(1+fast/1e4), halfSpread, 300, 500, 1000, 2000, 4000)},
			core.TickEvent{},
		}
		if s%3600 == 0 {
			events = append(events, core.CtxEvent{Coin: core.XMR, Funding: 0.0000125, Oracle: p})
		}
		e.Apply(ms+delay, events)
		watch(ms)
		for ; i < len(trades) && int64(trades[i][0]) < ms+1000; i++ {
			tr := trades[i]
			if int64(tr[0]) >= ms {
				e.Apply(int64(tr[0])+delay, []core.Event{core.TradeEvent{Coin: core.HXMR, Time: int64(tr[0]), Side: core.Side(tr[3]), Px: tr[1], Sz: tr[2], ID: int64(i)}})
			}
			learn(tr)
		}
	}
	return first, last
}
