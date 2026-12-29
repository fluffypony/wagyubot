package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/live"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// dozeMost is how long the bot runs, without a break, before it takes it that the
// computer is awake although no word of that came. Without that it would wait for ever
// if the word got lost. Tests make it shorter.
var dozeMost = 2 * time.Minute

// gapMost is how far the clock on the wall may move between two looks of the bot, which
// are a moment apart, before the bot takes it that the computer has slept. Tests make it
// shorter.
var gapMost = 10 * time.Second

var (
	// What the journal says when nobody confirmed that the orders are down. That is no
	// alarm yet: a Linux desktop cuts the network off in the same moment, and the orders
	// are down all the same. What became of them, the bot says when it is awake.
	errUnconfirmed = errors.New("it did not confirm in time that they are down")
	errNoKey       = errors.New("it does not accept the bot's key, so nobody can take them down")
)

// CannotStayAwake says whether the system refuses to keep the computer awake.
func (b *Bot) CannotStayAwake(so bool) { b.noHold.Store(so) }

// CannotHearSleep says whether nobody tells the bot that the computer is about to sleep.
func (b *Bot) CannotHearSleep(so bool) { b.deaf.Store(so) }

// unwatched is what a person has to do about sleep, or "". That is nothing on paper
// money, and nothing once they say that the computer never sleeps: a server may offer
// the bot neither of the two, and never sleep all the same.
func (b *Bot) unwatched() string {
	what := ""
	switch noHold, deaf := b.noHold.Load(), b.deaf.Load(); {
	case b.mem.Mode != Live || b.mem.NeverSleeps:
	case noHold && deaf:
		what = "The bot can neither keep this computer awake nor hear when it goes to sleep, so its orders would stay at Hyperliquid then."
	case deaf:
		what = "The bot cannot hear when this computer goes to sleep, so its orders would stay at Hyperliquid then."
	case noHold:
		what = "The bot cannot keep this computer awake."
	}
	if what != "" {
		what += " Set the computer never to sleep while the bot trades with real money."
	}
	return what
}

// warnSleep writes that into the journal when it is new. It runs in the loop.
func (b *Bot) warnSleep() {
	text := b.unwatched()
	if text != "" && text != b.warned {
		b.note(store.Urgent, "bot", "trouble", text)
	}
	b.warned = text
}

// NeverSleeps is a person's answer to that warning: they have seen to it. It counts until
// the computer sleeps after all, or the bot goes back to paper money.
func (b *Bot) NeverSleeps(ctx context.Context) error {
	return b.change(ctx, func() error {
		if b.unwatched() == "" {
			return nil
		}
		b.mem.NeverSleeps = true
		b.note(store.Info, engine.You, "setting", "You have set this computer never to sleep.")
		b.save()
		return nil
	})
}

// Sleep takes every order down before the computer sleeps. It returns when the
// exchange has confirmed that none of the bot's rests there and the hedge is in place,
// or when ctx is about to end. From then until Woke the bot places nothing.
func (b *Bot) Sleep(ctx context.Context) {
	try := ctx
	if end, ok := ctx.Deadline(); ok { // keep a tenth of the time to write down what came of it
		var stop context.CancelFunc
		try, stop = context.WithDeadline(ctx, end.Add(-time.Until(end)/10))
		defer stop()
	}
	// After a wake in the dark the bot knows that it sleeps, and then it sends nothing.
	var awake bool
	// Fills of an earlier sleep that the journal has not heard of yet. While the account has
	// not been read since then, the bot does not know of all of them.
	var was missed
	var blind bool
	err := b.takeDown(try, func() {
		awake = !b.e.Asleep
		b.sleptAt, b.mayRest = time.Now(), false
		// The books of what is filled begin here: an order can be filled on its way down.
		if b.mem.Mode == Live && b.missed == nil {
			b.missed = &missed{down: true}
		}
		if b.missed != nil {
			was = *b.missed
		}
		blind = b.acc != nil && !b.acc.Sure()
		b.power(true)
	}, func() bool { return b.e.Asleep })
	if errors.Is(err, errStandEnded) {
		// The computer is awake again, and nobody confirmed that the orders came down.
		_ = b.do(ctx, func() error {
			if b.missed != nil {
				b.missed.down, b.missed.left = false, true
			}
			return nil
		})
		return
	}
	var sent, checked bool
	if err == nil {
		sent, checked = b.cover(try, awake)
	}
	// The loop may be busy. The computer does not wait for the line.
	written := make(chan struct{})
	go func() {
		defer close(written)
		if e := b.do(context.Background(), func() error {
			b.slept(err, was, awake, blind, sent, checked)
			return b.store.Flush() // the computer may lose its power before it wakes
		}); e != nil {
			slog.Warn("cannot write down that the computer sleeps", "err", e)
		}
	}()
	select {
	case <-written:
	case <-ctx.Done():
	}
}

// power tells the engine. It runs in the loop.
func (b *Bot) power(sleeping bool) {
	if b.mem.NeverSleeps { // it does
		b.mem.NeverSleeps = false
		b.save()
	}
	d, _ := json.Marshal(core.PowerEvent{Sleeping: sleeping})
	b.step(feed.Raw{T: b.now(), Src: "own.power", Data: d})
}

// cover sends the hedge that fills on the way down have left missing, if send allows it,
// and waits for the answer. checked says that the books showed what the exchange holds,
// so what they say about the hedge is true.
func (b *Bot) cover(ctx context.Context, send bool) (sent, checked bool) {
	var asked time.Time
	for wait := 50 * time.Millisecond; ; wait = min(2*wait, time.Second) {
		var wire *live.Wire
		if b.do(ctx, func() error { wire = b.wire; return nil }) != nil || wire == nil {
			return sent, checked
		}
		held, err := wire.Holds(ctx)
		done := false
		if err == nil && b.do(ctx, func() error {
			checked = false
			if !b.e.Asleep || b.acc == nil || !b.acc.Sure() {
				return nil
			}
			// A fill may still be on its way to the books.
			bal := b.acc.Balance()
			if checked = math.Abs(held.HXMR-bal.HXMR) <= 2e-5 && math.Abs(held.Perp-bal.Perp) <= 1e-6; !checked {
				return nil
			}
			underway := func() bool {
				return slices.ContainsFunc(b.e.Main.Venue.Open(), func(o core.Order) bool { return o.Slot == "h" })
			}
			switch {
			case underway():
			case !send || b.e.Sending || !b.acc.Ready() || b.hedge() == nil:
				done = true
			case time.Since(asked) >= time.Second: // one that found nobody is not repeated at once
				asked = time.Now()
				b.step(feed.Raw{T: b.now(), Src: "own.hedge"})
				sent = sent || underway()
				wait = 50 * time.Millisecond
			}
			return nil
		}) != nil {
			return sent, checked
		}
		if done {
			return sent, checked
		}
		select {
		case <-ctx.Done():
			return sent, checked
		case <-time.After(wait):
		}
	}
}

// hedge is the order that the strategy would send now for the live account, or nil.
func (b *Bot) hedge() *core.Order {
	t := b.e.Main
	return strategy.Hedge(b.e.Market, t.Venue.Balance(), b.grids(), t.Params, t.Limits)
}

// bare is what has no hedge and should have one, in USD, or 0.
func (b *Bot) bare() float64 {
	t := b.e.Main
	usd := math.Abs(t.Venue.Balance().Delta()) * b.e.Market.Price()
	if b.hedge() == nil && usd <= max(t.Params.Band*t.Params.Budget, core.MinOrderUSD+1) {
		return 0
	}
	return usd
}

// slept writes down what became of the orders and the hedge. It runs in the loop.
func (b *Bot) slept(err error, was missed, awake, blind, sent, checked bool) {
	switch {
	case !b.e.Asleep:
	case b.mem.Mode != Live || b.acc == nil:
		b.note(store.Info, "bot", "start", "The computer goes to sleep, so the bot takes its orders down.")
	case err != nil:
		b.mayRest = true
		b.stayed()
		l := store.Notice
		if errors.Is(err, errNoKey) {
			l = store.Urgent
		}
		b.note(l, "bot", "trouble", "The computer goes to sleep, and orders of the bot may still rest at Hyperliquid: "+err.Error()+". Nobody hedges what they buy while it sleeps.")
	default:
		m := b.missed
		if m == nil {
			m = &missed{}
		}
		bare := b.bare()
		// What a blind bot learns now, it may have missed in an earlier sleep.
		m.down = m.down || !blind && !m.left
		m.hedged = m.down && checked && bare == 0
		bought, sold := m.bought-was.bought, m.sold-was.sold
		filled := bought+sold > 0 && !blind
		l, text := store.Notice, "The computer goes to sleep, so the bot has taken its orders down. Hyperliquid shows none."
		if filled {
			text += fmt.Sprintf(" While they came down, it bought %.2f HXMR and sold %.2f.", bought, sold)
		}
		switch {
		case bare > 0 && checked && !awake:
			l = store.Urgent
			text += fmt.Sprintf(" About %.0f dollars have no hedge until the computer is awake.", bare)
		case bare > 0 && checked:
			l = store.Urgent
			text += fmt.Sprintf(" The bot could not hedge in time: about %.0f dollars are bare until the computer is awake.", bare)
		case bare > 0:
			l = store.Urgent
			text += fmt.Sprintf(" The bot could not check the account in time. About %.0f dollars may be bare until the computer is awake.", bare)
		case !checked && filled:
			l = store.Urgent
			text += " The bot could not check the account in time, so it does not know whether the hedge is right."
		case !checked:
			text += " The bot could not check the account in time, so it does not know yet whether any of them was filled."
		case sent && filled:
			text += " The bot has hedged that."
		case sent:
			text += " The bot has sent a hedge that was missing."
		case filled:
			text += " The hedge needs no change."
		default:
			text += " The HXMR and its hedge stay as they are."
		}
		if checked && m.bought+m.sold == 0 {
			b.missed = nil // nothing to say after the wake
		}
		b.note(l, "bot", "trouble", text)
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
	case b.e.Asleep && gap > gapMost:
		// The bot did not run: the computer slept. The clocks of Windows run on then, so
		// the wait begins again.
		b.sleptAt = now
	case b.e.Asleep && full && now.Sub(b.sleptAt) > dozeMost:
		b.woke()
	case b.e.Asleep:
	case !full:
		// A Mac wakes in the dark, for example to fetch mail, and goes back to sleep
		// without a word to us. What rests then would rest until the next time.
		b.sleptAt, b.mayRest = now, false
		b.rested()
		b.power(true)
		go b.darken()
	case gap > gapMost:
		b.client.Rebase()
		b.power(false)
		if b.mem.Mode == Live {
			b.rested()
			b.note(store.Notice, "bot", "trouble", "The clock of this computer has jumped by "+gap.Round(time.Second).String()+". It slept without a warning, or somebody has set the clock. The bot reads the account before it trades.")
		}
	}
}

// darken sees to it that nothing rests after a wake in the dark, and then takes back the
// dead man's switch, as before any other sleep: it would fire while the computer sleeps.
func (b *Bot) darken() {
	ctx, stop := context.WithTimeout(b.ctx, downIn)
	defer stop()
	if err := b.takeDown(ctx, func() {}, func() bool { return b.e.Asleep }); err != nil && !errors.Is(err, errStandEnded) {
		_ = b.do(b.ctx, func() error {
			if b.e.Asleep {
				b.stayed()
			}
			return nil
		})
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

// missed is what orders did that came down for a sleep, or may have rested through it,
// in HXMR. down says that none rested in any sleep that the journal has not told of, and
// hedged that the hedge was then in place. left says that before one of these sleeps the
// exchange did not confirm that they were down: then a later sleep cannot make down true.
type missed struct {
	bought, sold       float64
	down, left, hedged bool
}

// rested says that orders of the live account may have rested while the computer slept.
func (b *Bot) rested() {
	if b.mem.Mode != Live {
		return
	}
	if b.missed == nil {
		b.missed = &missed{}
	}
	b.missed.down = false
}

// stayed says that the exchange did not confirm that they were down before it slept.
func (b *Bot) stayed() {
	b.rested()
	if b.missed != nil {
		b.missed.left = true
	}
}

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
		l, when := store.Urgent, "While the computer slept"
		if m.down {
			when = "As the computer went to sleep"
		}
		if m.hedged {
			l = store.Notice
		}
		b.note(l, "bot", "trouble", fmt.Sprintf("%s, orders of the bot were filled: it bought %.2f HXMR and sold %.2f. The bot looks after the hedge now.", when, m.bought, m.sold))
	}
}
