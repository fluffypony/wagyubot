package bot

import (
	"context"

	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/store"
)

// The drain turns a coin that a person has into USDC on their account. It is apart from
// trading: the engine does not know it, and when Wagyu does not answer, the bot trades on.

// Drain is the drain, for the dashboard.
func (b *Bot) Drain() *drain.Service { return b.drain }

// liveAccount is the account of the live bot, or "".
func (b *Bot) liveAccount() string {
	if s := b.State(); s.Mode == Live {
		return s.Money.Account
	}
	return ""
}

func (b *Bot) drainNote(ctx context.Context, level store.Level, text string) {
	_ = b.do(ctx, func() error { b.note(level, "bot", "swap", text); return nil })
}

// drainChanged shows everybody the new state of the drain.
func (b *Bot) drainChanged(ctx context.Context) {
	_ = b.do(ctx, func() error { return nil })
}
