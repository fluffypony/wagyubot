package engine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/risk"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// Controls are everything a person can set.
type Controls struct {
	Budget float64 `json:"budget"` // USD the bot may use
	Risk   string  `json:"risk"`   // calm, steady or bold
	News   string  `json:"news"`   // off, guard, balanced or fast
	// Calls lets the bot ask the user for Monero that they would sell anyway. It is off
	// unless a person turns it on.
	Calls bool `json:"calls"`
}

// Defaults are the settings of a fresh install.
var Defaults = Controls{Budget: 1000, Risk: "steady", News: "guard"}

// The choices, from the most careful to the least. For news it is the other way
// round: every step up reacts to more news, and news can only make the bot careful.
var (
	RiskLevels = []string{"calm", "steady", "bold"}
	NewsLevels = []string{"off", "guard", "balanced", "fast"}
)

// Budget limits. Below the minimum the exchange's 10 dollar orders do not fit. The
// market pays all bots together a few hundred dollars a day, so one account larger
// than the maximum would take most of it.
const (
	MinBudget = 100
	MaxBudget = 25_000
)

// Check reports what is wrong with the controls.
func (c Controls) Check() error {
	switch {
	case !(c.Budget >= MinBudget && c.Budget <= MaxBudget):
		return fmt.Errorf("budget must be between %d and %d dollars", MinBudget, MaxBudget)
	case !slices.Contains(RiskLevels, c.Risk):
		return fmt.Errorf("risk must be one of %v", RiskLevels)
	case !slices.Contains(NewsLevels, c.News):
		return fmt.Errorf("news must be one of %v", NewsLevels)
	}
	return nil
}

// Riskier names every way in which these controls allow more than old does, or "",
// so that whoever agrees knows all of it. An agent may only make changes that return
// "".
func (c Controls) Riskier(old Controls) string {
	var more []string
	if c.Budget > old.Budget {
		more = append(more, "a larger budget")
	}
	if slices.Index(RiskLevels, c.Risk) > slices.Index(RiskLevels, old.Risk) {
		more = append(more, "more risk")
	}
	if slices.Index(NewsLevels, c.News) < slices.Index(NewsLevels, old.News) {
		more = append(more, "a weaker reaction to news")
	}
	if c.Calls && !old.Calls {
		more = append(more, "calls that ask you to sell your Monero")
	}
	if n := len(more); n > 1 {
		return strings.Join(more[:n-1], ", ") + " and " + more[n-1]
	}
	return strings.Join(more, "")
}

// Steady is the default way to trade.
var Steady = strategy.Params{
	Budget: 1000, Cap: 0.4, Clip: 0.15, Levels: 3, Edge: 3.5, Step: 3, Skew: 2.5,
	Give: 10, Band: 0.08, TolIn: 1, TolOut: 2,
}

// Params are the strategy settings behind the controls.
func (c Controls) Params() strategy.Params {
	p := Steady
	p.Budget = c.Budget
	switch c.Risk {
	case "calm":
		p.Cap, p.Clip, p.Band = 0.25, 0.10, 0.05
	case "bold":
		p.Cap, p.Clip, p.Band = 0.60, 0.20, 0.12
	}
	return p
}

// Losses are the loss limits behind the controls.
func (c Controls) Losses() risk.Losses {
	switch c.Risk {
	case "calm":
		return risk.Losses{Day: 0.01, Total: 0.03}
	case "bold":
		return risk.Losses{Day: 0.04, Total: 0.12}
	}
	return risk.Losses{Day: 0.02, Total: 0.06}
}
