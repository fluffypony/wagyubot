//go:build !js

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/fluffypony/wagyubot/internal/tape"
)

// Natively the program makes the recorded day and replays it:
//
//	go run ./cmd/web -cut <tape folder of cmd/lab> -o site/src/try/day.bin
//	go run ./cmd/web -day site/src/try/day.bin -budget 1000 -risk steady
func main() {
	cutDir := flag.String("cut", "", "tape folder to make the recorded day from")
	out := flag.String("o", "", "file to write it to")
	mark := flag.String("day", "site/src/try/day.bin", "recorded day to replay")
	on := flag.String("on", "2026-11-26", "with -cut: the day to show, after one day of warm-up")
	budget := flag.Float64("budget", 1000, "USD")
	level := flag.String("risk", "steady", "calm, steady or bold")
	flag.Parse()
	if *cutDir != "" {
		at, err := time.Parse(time.DateOnly, *on)
		if err != nil {
			log.Fatal(err)
		}
		d, err := cut(*cutDir, at.Unix())
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(*out, d.encode(), 0o644); err != nil {
			log.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(*mark)
	if err != nil {
		log.Fatal(err)
	}
	d, err := decode(raw)
	if err != nil {
		log.Fatal(err)
	}
	r := newReplay(d, *budget, *level)
	r.step(int(d.To - d.From))
	b, _ := json.Marshal(r.summary())
	fmt.Println(string(b))
}

// cut takes the day before mark and the day of mark from a tape folder.
func cut(dir string, mark int64) (*day, error) {
	d := &day{From: mark - 86_400, Mark: mark, To: mark + 86_400}
	all, err := tape.Read(dir)
	if err != nil {
		return nil, err
	}
	// The premium that the start of the warm-up knows is learned from all that came before.
	d.Premium = tape.From(all, d.From).Premium
	first := d.From - 1 - all.Start // the price of the second before the start
	d.Tape.Start, d.Tape.Funding = d.From-1, all.Funding
	d.Tape.Perp = all.Perp[first:min(d.To-all.Start, int64(len(all.Perp)))]
	for _, t := range all.Trades {
		if t.Ms >= d.From*1000 && t.Ms < d.To*1000 {
			d.Tape.Trades = append(d.Tape.Trades, t)
		}
	}
	return d, nil
}
