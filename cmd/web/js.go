//go:build js

package main

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"syscall/js"

	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/risk"
)

// hand puts the new frames and events into an object for the page: the frames as the
// bytes of a Float64Array, the events as JSON.
func hand(b *bot, out map[string]any) map[string]any {
	frames, events := b.take()
	raw := make([]byte, 0, 8*len(frames))
	for _, v := range frames {
		raw = binary.LittleEndian.AppendUint64(raw, math.Float64bits(v))
	}
	bytes := js.Global().Get("Uint8Array").New(len(raw))
	js.CopyBytesToJS(bytes, raw)
	out["frames"] = bytes
	out["events"] = text(events)
	return out
}

func text(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only our own numbers and texts go out
	}
	return string(b)
}

// main offers the engine to the worker as the object "wagyubot" and waits.
func main() {
	var (
		day_ *day
		run  *replay
		now  *live
	)
	here := func(v js.Value) int64 { return int64(v.Float()) }
	api := map[string]func(a []js.Value) any{
		// tape takes the recorded day. It answers with what is wrong with it, or "".
		"tape": func(a []js.Value) any {
			b := make([]byte, a[0].Length())
			js.CopyBytesToGo(b, a[0])
			d, err := decode(b)
			if err != nil {
				return err.Error()
			}
			day_ = d
			return ""
		},
		"replay": func(a []js.Value) any {
			run = newReplay(day_, a[0].Float(), a[1].String())
			return nil
		},
		// step plays up to n seconds of the recorded day.
		"step": func(a []js.Value) any {
			more := run.step(a[0].Int())
			return hand(run.b, map[string]any{
				"at": float64(run.s), "from": float64(run.d.From), "mark": float64(run.d.Mark), "to": float64(run.d.To),
				"done": !more, "summary": text(run.summary()),
			})
		},
		"live": func(a []js.Value) any {
			now = newLive(a[0].Float(), a[1].String())
			return nil
		},
		"subscriptions": func([]js.Value) any { return text(feed.Subscriptions("", risk.Wagyu.Watched())) },
		// message takes one frame of the socket and the browser's time.
		"message": func(a []js.Value) any {
			now.message(here(a[1]), []byte(a[0].String()))
			return nil
		},
		// take takes what did not come through the socket: "hl.candles" or "link".
		"take": func(a []js.Value) any {
			now.take(here(a[2]), a[0].String(), json.RawMessage(a[1].String()))
			return nil
		},
		"tick": func(a []js.Value) any {
			now.tick(here(a[0]))
			m, t := now.b.e.Market, now.b.e.Main
			return hand(now.b, map[string]any{
				"problem": m.Problem(), "fair": m.Fair(), "bid": m.Spot.Bid(), "ask": m.Spot.Ask(),
				"budget": t.Params.Budget, "fills": now.b.fills,
			})
		},
	}
	o := js.Global().Get("Object").New()
	for k, f := range api {
		o.Set(k, js.FuncOf(func(_ js.Value, a []js.Value) any { return f(a) }))
	}
	js.Global().Set("wagyubot", o)
	select {}
}
