package main

import (
	"log"

	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/tape"
)

// play plays a tape folder between two Unix times. It calls watch every second, and
// report every so many.
func play(dir string, from, to int64, e *engine.Engine, watch func(now int64), every int64, report func(now int64)) (first, last int64) {
	t, err := tape.Read(dir)
	if err != nil {
		log.Fatal(err)
	}
	p := tape.From(t, from)
	e.Market.Seed(p.Premium.Slow)
	s := from
	for ; s < to && s-t.Start < int64(len(t.Perp)); s++ {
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
	if s%every == 0 { // the end of the last period
		report(s * 1000)
	}
	return first, last
}
