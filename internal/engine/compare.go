package engine

import (
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/paper"
)

// Compared is a real account with paper copies of its orders beside it, to tell how
// far the simulation is from the truth.
type Compared struct {
	Venue
	Shadow *paper.Shadow
}

// Submit implements Venue.
func (c Compared) Submit(now int64, acts []core.Action) {
	c.Venue.Submit(now, acts)
	c.Shadow.Submit(now, acts)
}

// Handle implements Venue.
func (c Compared) Handle(now int64, ev core.Event) []core.Event {
	out := c.Venue.Handle(now, ev)
	link, ok := ev.(core.LinkEvent)
	if down := ok && !link.Up && link.Feed == "hyperliquid"; c.Venue.Ready() && !down {
		c.Shadow.Handle(now, ev, out, c.Venue.Open())
	} else {
		c.Shadow.Forget() // trades or orders may be missing
	}
	return out
}
