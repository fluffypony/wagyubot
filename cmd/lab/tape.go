package main

import (
	"bufio"
	"encoding/csv"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/tape"
)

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

// read loads a tape folder. perp.csv has one row for every second.
func read(dir string) *tape.Tape {
	t := &tape.Tape{}
	rows(filepath.Join(dir, "perp.csv"), func(v []float64) {
		if t.Perp == nil {
			t.Start = int64(v[0])
		}
		t.Perp = append(t.Perp, v[1])
	})
	rows(filepath.Join(dir, "trades.csv"), func(v []float64) {
		t.Trades = append(t.Trades, tape.Trade{Ms: int64(v[0]), Px: v[1], Sz: v[2], Side: core.Side(v[3])})
	})
	return t
}

// play plays a tape folder between two Unix times. It calls watch every second, and
// report every so many.
func play(dir string, from, to int64, e *engine.Engine, watch func(now int64), every int64, report func(now int64)) (first, last int64) {
	t := read(dir)
	p := tape.From(t, from)
	e.Market.Seed(p.Premium.Slow)
	for s := from; s < to && s-t.Start < int64(len(t.Perp)); s++ {
		ms := s * 1000
		if first == 0 {
			first = ms
		}
		last = ms
		if s%every == 0 {
			report(ms)
		}
		p.Second(e, s, watch)
	}
	return first, last
}
