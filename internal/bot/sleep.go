package bot

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/live"
	"github.com/fluffypony/wagyubot/internal/store"
)

// dozeMost is how long the bot waits, awake, for word that the computer is awake
// again. Tests make it shorter.
var dozeMost = 2 * time.Minute

var errAwake = errors.New("the computer is awake again")

// Sleep takes every order down before the computer sleeps. It returns when the
// exchange has confirmed that none of the bot's rests there, or when ctx is about to
// end. From then until Woke the bot places nothing.
func (b *Bot) Sleep(ctx context.Context) {
	try := ctx
	if end, ok := ctx.Deadline(); ok { // keep a tenth of the time to write down what came of it
		var stop context.CancelFunc
		try, stop = context.WithDeadline(ctx, end.Add(-time.Until(end)/10))
		defer stop()
	}
	err := b.takeDown(try)
	if errors.Is(err, errAwake) {
		return
	}
	// The loop may be busy. The computer does not wait for the line.
	written := make(chan struct{})
	go func() {
		defer close(written)
		if e := b.do(context.Background(), func() error { b.slept(err); return nil }); e != nil {
			slog.Warn("cannot write down that the computer sleeps", "err", e)
		}
	}()
	select {
	case <-written:
	case <-ctx.Done():
	}
}

// takeDown returns nil when no order of the bot rests.
func (b *Bot) takeDown(ctx context.Context) error {
	if err := b.do(ctx, func() error {
		b.sleptAt, b.mayRest = time.Now(), false
		b.power(true)
		return nil
	}); err != nil {
		return err
	}
	why := errors.New("Hyperliquid did not answer in time")
	// Past half of the time, ask the exchange although an answer is still missing.
	late := time.Now().Add(time.Hour)
	if end, ok := ctx.Deadline(); ok {
		late = time.Now().Add(time.Until(end) / 2)
	}
	for {
		var wire *live.Wire
		var quiet, down bool // nothing is on its way; the main account shows no quote
		err := b.do(ctx, func() error {
			if !b.e.Asleep {
				return errAwake
			}
			wire = b.wire
			quiet = wire == nil || wire.Settled()
			down = !slices.ContainsFunc(b.e.Main.Venue.Open(), func(o core.Order) bool { return o.Tif == core.PostOnly && !o.Refused })
			return nil
		})
		switch {
		case ctx.Err() != nil:
			return why
		case err != nil:
			return err
		case wire == nil:
			if down {
				return nil
			}
		case quiet || time.Now().After(late):
			// The books are not enough: only the exchange knows what rests there.
			n, err := wire.CancelAll(ctx)
			switch {
			case errors.Is(err, live.ErrKey):
				return err
			case err != nil:
				if ctx.Err() == nil {
					why = err
				}
			case n == 0 && quiet:
				wire.Unarm(ctx)
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return why
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// power tells the engine. It runs in the loop.
func (b *Bot) power(sleeping bool) {
	d, _ := json.Marshal(core.PowerEvent{Sleeping: sleeping})
	b.step(feed.Raw{T: b.now(), Src: "own.power", Data: d})
}

// slept writes down what became of the orders. It runs in the loop.
func (b *Bot) slept(err error) {
	switch {
	case !b.e.Asleep:
	case err != nil && b.mem.Mode == Live:
		b.mayRest = true
		b.note(store.Urgent, "bot", "trouble", "The computer goes to sleep, and orders of the bot may still rest at Hyperliquid ("+err.Error()+"). Nobody hedges what they buy until it is awake again.")
	case b.mem.Mode == Live:
		b.note(store.Notice, "bot", "trouble", "The computer goes to sleep, so the bot has taken its orders down. Hyperliquid shows none. The HXMR and its hedge stay as they are.")
	default:
		b.note(store.Info, "bot", "start", "The computer goes to sleep, so the bot takes its orders down.")
	}
}

// Woke ends the pause after a sleep. The bot reads the account again before it trades.
func (b *Bot) Woke() {
	b.client.Rebase() // or all that was heard before the sleep would look fresh
	_ = b.do(context.Background(), func() error { b.woke(); return nil })
}

func (b *Bot) woke() {
	if !b.e.Asleep {
		return
	}
	b.mayRest = false
	b.power(false)
	b.phaseAt = b.now() // how long it slept says nothing about what is wrong now
	l, text := store.Info, "The computer is awake again."
	if b.mem.Mode == Live {
		l, text = store.Notice, "The computer is awake again. The bot reads the account before it trades."
	}
	b.note(l, "bot", "start", text)
}
