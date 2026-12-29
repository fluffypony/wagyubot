package bot

import (
	"context"
	"errors"
	"time"

	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// The drain turns a coin that a person has into USDC on their account. It is apart from
// trading: the engine does not know it, and when Wagyu does not answer, the bot trades on.

// Drain is the drain, for the dashboard.
func (b *Bot) Drain() *drain.Service { return b.drain }

// drainNow is the time for the drain. The bot's own clock stands while the computer
// sleeps, until the exchange answers again, and an address must not stay up for as long as
// that. So the later of the two clocks counts, which takes an address away early rather
// than late.
func (b *Bot) drainNow() int64 { return max(b.now(), time.Now().UnixMilli()) }

// liveAccount is the account of the live bot, or "".
func (b *Bot) liveAccount() string {
	if s := b.State(); s.Mode == Live {
		return s.Money.Account
	}
	return ""
}

// holdings is what the live account holds, for taking Monero out.
func (b *Bot) holdings() drain.Holdings {
	s := b.State()
	if s.Mode != Live {
		return drain.Holdings{}
	}
	h := drain.Holdings{HXMR: s.Money.HXMR, Worth: s.Market.Fair, Hedge: strategy.HedgeCost(s.Money.Fees)}
	if h.HXMR > 0 && s.Money.HXMRUSD > 0 {
		h.Worth = s.Money.HXMRUSD / h.HXMR
	}
	return h
}

// asked is the most Monero that a standing call asks the live account for, or 0.
func (b *Bot) asked() float64 {
	if s := b.State(); s.Mode == Live && s.Calls.Now != nil {
		return s.Calls.Now.XMR
	}
	return 0
}

// bridgeTakes is the least XMR that Wagyu's bridge takes now, or 0 while unknown.
func (b *Bot) bridgeTakes() float64 {
	if g := b.State().Market.Bridge; g != nil {
		return g.Least
	}
	return 0
}

// stillAsks says why the bot asks Wagyu for no Monero after all, or nil. It asks in the
// loop, so that going back to paper money either has happened or finds the deposit coming.
func (b *Bot) stillAsks(ctx context.Context, account string, xmr float64) error {
	return b.do(ctx, func() error {
		switch c := &b.mem.Call; {
		case b.mem.Mode != Live || b.mem.Account != account:
			return errors.New("the bot no longer trades on that account, so it asked for no Monero")
		case b.trouble != "" || !c.Stands() || xmr > c.XMR+1e-9:
			return errors.New("the call has changed, so the bot asked for no Monero")
		}
		return nil
	})
}

// drainNote writes a line in the journal and waits until the file has it.
func (b *Bot) drainNote(ctx context.Context, level store.Level, text string) error {
	if err := b.do(ctx, func() error { b.note(level, "bot", "swap", text); return nil }); err != nil {
		return err
	}
	return b.store.Flush()
}

// drainChanged shows everybody the new state of the drain.
func (b *Bot) drainChanged(ctx context.Context) {
	_ = b.do(ctx, func() error { return nil })
}
