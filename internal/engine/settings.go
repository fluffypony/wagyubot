package engine

import "github.com/fluffypony/wagyubot/internal/strategy"

// Steady is the default way to trade.
var Steady = strategy.Params{
	Budget: 1000, Cap: 0.4, Clip: 0.15, Levels: 2, Edge: 7, Step: 3, Skew: 1.5, Rho: 0.25,
	Give: 10, Band: 0.08, TolIn: 1.5, TolOut: 3,
}
