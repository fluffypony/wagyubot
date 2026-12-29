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
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// A standstill keeps the bot from placing orders. It has a reason: the computer sleeps,
// or a person takes HXMR out of the account. A stop of the person is a third one, which
// the engine knows as a hold. Each ends by itself, and the orders come back only when
// none holds any longer.

// errStandEnded means that the reason of a standstill ended while its orders came down.
var errStandEnded = errors.New("the standstill has ended")

// takeDown starts a standstill with begin and returns nil when no order of the bot rests.
// standing says whether its reason still holds. Both run in the loop.
func (b *Bot) takeDown(ctx context.Context, begin func(), standing func() bool) error {
	if err := b.do(ctx, func() error { begin(); return nil }); err != nil {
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
			if !standing() {
				return errStandEnded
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
		slog.Warn("cannot take the orders down", "err", failed)
	}
	return errUnconfirmed
}

// standWithin is how long the orders get to come down before HXMR is sent. Tests make it
// shorter.
var standWithin = 15 * time.Second

// stand begins the standstill for sending HXMR out, and returns when the exchange has
// confirmed that no order of the bot rests. The standstill holds until resume, also
// when this fails.
func (b *Bot) stand(ctx context.Context) error {
	within, stop := context.WithTimeout(ctx, standWithin)
	defer stop()
	var no error
	err := b.takeDown(within, func() {
		switch {
		case b.mem.Mode != Live:
			no = errors.New("the bot trades on paper")
		case b.trouble != "" || !b.acc.Ready():
			no = errors.New("the bot cannot use the account right now")
		case b.e.Asleep:
			no = errors.New("the computer is going to sleep")
		default:
			b.mem.Outflow = b.watchOutflow()
			b.save()
			b.sending(true)
		}
	}, func() bool { return b.e.Sending })
	switch {
	case no != nil:
		return no
	case errors.Is(err, errUnconfirmed):
		return errors.New("Hyperliquid did not confirm in time that the bot's orders are down")
	case errors.Is(err, errNoKey):
		return errors.New("Hyperliquid does not accept the bot's key, so the orders cannot be taken down")
	}
	return err
}

// resume ends the standstill for sending.
func (b *Bot) resume(ctx context.Context) {
	_ = b.do(ctx, func() error {
		if b.e.Sending {
			b.sending(false)
		}
		return nil
	})
}

// sending tells the engine. It runs in the loop.
func (b *Bot) sending(yes bool) {
	d, _ := json.Marshal(core.SendingEvent{Sending: yes})
	b.step(feed.Raw{T: b.now(), Src: "own.sending", Data: d})
}

// mustSell says why a standstill for sending has to end now, or "".
func (b *Bot) mustSell(ctx context.Context) (why string) {
	_ = b.do(ctx, func() error {
		if b.e.Sending && b.e.Main.Limits.Exit != strategy.Stay {
			why = "The bot has to sell its HXMR now, so it stopped this."
		}
		return nil
	})
	return why
}

// moved has the live account read again, because money left or reached it outside
// trading, or may have.
func (b *Bot) moved(ctx context.Context, out bool) {
	_ = b.do(ctx, func() error {
		// A transfer that is seen long after it was given up on.
		if out && b.mem.Outflow == nil {
			b.mem.Outflow = b.watchOutflow()
		}
		b.step(feed.Raw{T: b.now(), Src: "own.moved"})
		return nil
	})
}

// outflow is what the loss limits of the live account looked like before HXMR left it.
type outflow struct {
	Budget float64 `json:"budget"` // that the account used
	In     float64 `json:"in"`     // what had been put into it, which money that leaves makes less
	// A loss limit that holds anyway is not for the money that leaves to lift.
	Day   bool `json:"day,omitempty"`
	Total bool `json:"total,omitempty"`
}

// watchOutflow begins to watch, before HXMR leaves. It runs in the loop.
func (b *Bot) watchOutflow() *outflow {
	o := &outflow{Budget: b.e.Main.Params.Budget, In: b.e.Main.Score.USD}
	o.Day, o.Total = b.lossAlarms()
	return o
}

// lossAlarms says which loss limits hold.
func (b *Bot) lossAlarms() (day, total bool) {
	for _, a := range b.e.Purse.Alarms() {
		day = day || a.Key == "day"
		total = total || a.Key == "drawdown" || a.Key == "loss"
	}
	return day, total
}

// recountLeft counts a loss limit from here when what was lost already passes it only
// because money that left made the budget smaller. That is judged once, when the books
// show the money gone and the budget has its new size, which can be before anybody
// knows that the transfer went through. A budget that a person changes is not money that
// left. It runs in the loop, after the budget has taken its size.
func (b *Bot) recountLeft() {
	w := b.mem.Outflow
	if w == nil || !b.seen() || b.acc == nil || !b.acc.Sure() {
		return
	}
	t := b.e.Main
	// Every transfer takes at least Hyperliquid's charge of 1 USDC.
	if w.In-t.Score.USD > 0.9 && t.Params.Budget < w.Budget {
		profit := t.Score.Profit(t.Equity(b.e.Market))
		day, total := t.Score.Update(b.now(), profit)
		passed := func(loss, share float64) bool { return loss > share*t.Params.Budget && loss <= share*w.Budget }
		newDay, newTotal := !w.Day && passed(day, b.e.Losses.Day), !w.Total && passed(total, b.e.Losses.Total)
		if newDay || newTotal {
			t.Score.Forgive(profit, newDay, newTotal)
			what := "the loss limits count"
			switch {
			case !newTotal:
				what = "the limit on a day's loss counts"
			case !newDay:
				what = "the limit on the total loss counts"
			}
			b.note(store.Info, "bot", "setting", "Money left the account, so "+what+" from here.")
		}
	} else {
		w.Day, w.Total = b.lossAlarms()
		if b.e.Sending || b.drain.Leaving() {
			return
		}
	}
	b.mem.Outflow = nil
	b.save()
}
