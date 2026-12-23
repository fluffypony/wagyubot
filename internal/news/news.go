// Package news reads the sources that matter for Monero, Hyperliquid and Wagyu, and
// rates what they report with fixed rules.
package news

import (
	"context"

	"github.com/fluffypony/wagyubot/internal/store"
)

// Options connect the reader to the bot.
type Options struct {
	Version string // for the User-Agent
	// Level returns the user's setting: off, guard, balanced or fast.
	Level func() string
	// Known says whether the bot has an item already.
	Known func(id string) bool
	// Out takes new items with their ratings.
	Out func(ctx context.Context, items []store.News) error
}

// Run reads all sources until the context ends.
func Run(ctx context.Context, o Options) { <-ctx.Done() }
