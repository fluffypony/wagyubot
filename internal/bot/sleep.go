package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/live"
	"github.com/fluffypony/wagyubot/internal/store"
)

// dozeMost is how long the bot waits for word that the computer is awake again when it
// seems to be. Without that it would wait for ever if the word got lost. Tests make it
// shorter.
var dozeMost = 2 * time.Minute

// gapMost is how far the clock on the wall may move between two looks of the bot, which
// are a moment apart, before the bot takes it that the computer has slept.
const gapMost = 10 * time.Second

var (
	errAwake = errors.New("the computer is awake again")
	// What the journal says when nobody confirmed that the orders are down. That is no
	// alarm yet: a Linux desktop cuts the network off in the same moment, and the orders
	// are down all the same. What became of them, the bot says when it is awake.
	errUnconfirmed = errors.New("it did not confirm in time that they are down")
	errNoKey       = errors.New("it does not accept the bot's key, so nobody can take them down")
)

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
	var failed error  // the last one, for the log
	var ask time.Time // not before then: an exchange that refuses must not be flooded
	wait := 250 * time.Millisecond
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
			return unconfirmed(failed)
		case err != nil:
			return err
		case wire == nil:
			if down {
				return nil
			}
		case time.Now().After(ask) && (quiet || time.Now().After(late)):
			// The books are not enough: only the exchange knows what rests there.
			n, err := wire.CancelAll(ctx)
			ask, wait = time.Now().Add(wait), min(2*wait, 2*time.Second)
			switch {
			case errors.Is(err, live.ErrKey):
				return errNoKey
			case err != nil:
				if ctx.Err() == nil {
					failed = err
				}
			case n == 0 && quiet:
				wire.Unarm(ctx)
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return unconfirmed(failed)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func unconfirmed(failed error) error {
	if failed != nil {
		slog.Warn("cannot take the orders down before the computer sleeps", "err", failed)
	}
	return errUnconfirmed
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
		b.mayRest, b.missed = true, &missed{}
		l := store.Notice
		if errors.Is(err, errNoKey) {
			l = store.Urgent
		}
		b.note(l, "bot", "trouble", "The computer goes to sleep, and orders of the bot may still rest at Hyperliquid: "+err.Error()+". Nobody hedges what they buy while it sleeps.")
	case b.mem.Mode == Live:
		b.note(store.Notice, "bot", "trouble", "The computer goes to sleep, so the bot has taken its orders down. Hyperliquid shows none. The HXMR and its hedge stay as they are.")
	default:
		b.note(store.Info, "bot", "start", "The computer goes to sleep, so the bot takes its orders down.")
	}
}

// mind looks after what the system does not say. It runs in the loop, all the time.
func (b *Bot) mind() {
	now := time.Now()
	wall := now.Round(0) // or Sub would leave out the time asleep, as macOS and Linux do
	gap := wall.Sub(b.wall)
	b.wall = wall
	full := b.opt.Full == nil || b.opt.Full()
	switch {
	case b.e.Asleep && full && now.Sub(b.sleptAt) > dozeMost:
		b.woke()
	case b.e.Asleep:
	case !full:
		// A Mac wakes in the dark, for example to fetch mail, and goes back to sleep
		// without a word to us. What rests then would rest until the next time.
		b.sleptAt, b.mayRest = now, false
		b.power(true)
	case gap > gapMost:
		b.client.Rebase()
		b.power(false)
		if b.mem.Mode == Live {
			b.missed = &missed{}
			b.note(store.Notice, "bot", "trouble", "The clock of this computer has jumped by "+gap.Round(time.Second).String()+". It slept without a warning, or somebody has set the clock. The bot reads the account before it trades.")
		}
	}
}

// Woke ends the pause after a sleep. The bot reads the account again before it trades.
func (b *Bot) Woke() {
	_ = b.do(context.Background(), func() error { b.woke(); return nil })
}

func (b *Bot) woke() {
	if !b.e.Asleep {
		return
	}
	b.mayRest = false
	b.client.Rebase() // or all that was heard before the sleep would look fresh
	b.power(false)
	b.phaseAt = b.now() // how long it slept says nothing about what is wrong now
	l, text := store.Info, "The computer is awake again."
	if b.mem.Mode == Live {
		l, text = store.Notice, "The computer is awake again. The bot reads the account before it trades."
	}
	b.note(l, "bot", "start", text)
}

// missed is what orders did that may have rested while the computer slept, in HXMR.
type missed struct{ bought, sold float64 }

func (m *missed) add(f core.Fill) {
	switch {
	case m == nil || f.Coin != core.HXMR:
	case f.Side == core.Buy:
		m.bought += f.Sz
	default:
		m.sold += f.Sz
	}
}

// back says what they did, as soon as the account has been read again. It runs in the loop.
func (b *Bot) back() {
	m := b.missed
	if m == nil || b.e.Asleep || b.acc != nil && !b.acc.Sure() {
		return
	}
	b.missed = nil
	switch {
	case b.acc == nil: // the user has gone back to paper money
	case m.bought+m.sold == 0:
		b.note(store.Notice, "bot", "start", "None of the bot's orders was filled while the computer slept.")
	default:
		b.note(store.Urgent, "bot", "trouble", fmt.Sprintf("While the computer slept, orders of the bot were filled: it bought %.2f HXMR and sold %.2f. The bot looks after the hedge now.", m.bought, m.sold))
	}
}
