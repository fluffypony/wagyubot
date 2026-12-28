package bot

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/store"
)

// A forecast says that Monero will rise or fall, and until when. Two make them: a
// fixed rule, when an exchange removes Monero, and the user's AI agent. The bot scores
// each one with play money, so that the user sees what they are worth.

// Delisting is the kind of news that the rule goes by.
const Delisting = "delisting"

const (
	// costs are what it takes to open and close such a trade, as a fraction.
	costs = 0.0015
	// tooWrong is the move against a forecast that ends it.
	tooWrong = 0.08
	// The agent makes one forecast at a time, and few of them.
	forecastsADay = 3
	maxForecast   = 48 * hour
	// enough forecasts, and this many standard errors above nothing: from there on a
	// record is more than luck.
	enough    = 20
	certainty = 2
)

// The rule: a coin that an exchange removes goes on falling for a day, but not in the
// first half hour. That comes from 118 notices of six exchanges.
const (
	ruleWaits = 30 * minute // after the notice
	ruleSees  = 10 * minute // and so long after the bot saw it, so that somebody can object
	ruleLate  = 2 * hour    // after that there is no forecast any more
	ruleLasts = day
)

// Rule is who makes the forecasts that no agent makes.
const Rule = "rule"

// Forecast is one of them.
type Forecast struct {
	Who   string  `json:"who"`  // rule or agent
	Side  int     `json:"side"` // 1 when Monero should rise, -1 when it should fall
	Why   string  `json:"why"`
	News  string  `json:"news,omitempty"` // the item behind it
	Opens int64   `json:"opens"`          // when it begins to count
	Ends  int64   `json:"ends"`
	From  float64 `json:"from,omitempty"` // the price of Monero at the beginning, 0 before that
	To    float64 `json:"to,omitempty"`   // the price now, or at the end
	Gain  float64 `json:"gain"`           // what the move is worth after costs, as a fraction
}

// Says puts it into words.
func (f Forecast) Says() string {
	return "Monero " + map[int]string{1: "rises", -1: "falls"}[f.Side]
}

// by is who says it in the journal.
func (f Forecast) by() string {
	if f.Who == Rule {
		return engine.News
	}
	return f.Who
}

// Record is what the forecasts of one maker were worth.
type Record struct {
	N     int     `json:"n"`     // how many are over
	Right int     `json:"right"` // how many of them made money
	Mean  float64 `json:"mean"`  // what one made after costs, as a fraction
	Skill bool    `json:"skill"` // too good for luck
}

// tally is what the bot remembers for a Record.
type tally struct {
	N       int     `json:"n"`
	Right   int     `json:"right"`
	Sum     float64 `json:"sum"`
	Squares float64 `json:"squares"`
}

func (t *tally) add(gain float64) {
	t.N++
	t.Sum += gain
	t.Squares += gain * gain
	if gain > 0 {
		t.Right++
	}
}

func (t tally) record() Record {
	r := Record{N: t.N, Right: t.Right}
	if t.N == 0 {
		return r
	}
	n := float64(t.N)
	r.Mean = t.Sum / n
	if t.N >= enough {
		spread := math.Sqrt(math.Max(t.Squares-n*r.Mean*r.Mean, 0) / (n - 1))
		r.Skill = r.Mean > certainty*spread/math.Sqrt(n)
	}
	return r
}

// forecasts is what the bot remembers about them.
type forecasts struct {
	Now   []Forecast       `json:"now"`  // waiting or running
	Last  []Forecast       `json:"last"` // over, newest first
	Tally map[string]tally `json:"tally"`
	Asked []int64          `json:"asked"` // when the agent made its last ones
}

// Forecasts is what the bot shows of them.
type Forecasts struct {
	Now   []Forecast `json:"now"`
	Last  []Forecast `json:"last"`
	Rule  Record     `json:"rule"`
	Agent Record     `json:"agent"`
}

// shown is how many past forecasts the bot shows.
const shown = 5

// Forecast takes down what the agent expects of Monero.
func (b *Bot) Forecast(ctx context.Context, who, expect string, hours int, why, news string) (f Forecast, err error) {
	err = b.change(ctx, func() error {
		now, side := b.now(), map[string]int{"rise": 1, "fall": -1}[expect]
		x := &b.mem.Forecasts
		x.Asked = slices.DeleteFunc(x.Asked, func(t int64) bool { return t < now-day })
		why = Plain(why, 300)
		switch {
		case who != engine.Agent:
			return errors.New("only the agent makes forecasts")
		case side == 0:
			return errors.New("expect must be rise or fall")
		case hours < 1 || int64(hours)*hour > maxForecast:
			return fmt.Errorf("a forecast lasts from 1 to %d hours", maxForecast/hour)
		case why == "":
			return errors.New("say why, so that the user understands it later")
		case slices.ContainsFunc(x.Now, func(f Forecast) bool { return f.Who == who }):
			return errors.New("your last forecast is still running; the next one comes after it")
		case len(x.Asked) >= forecastsADay:
			return fmt.Errorf("that would be more than %d forecasts in 24 hours", forecastsADay)
		case b.e.Market.Problem() != "":
			return errors.New("the bot sees no price right now, so it cannot score a forecast")
		}
		if news != "" {
			if _, err := b.store.NewsItem(ctx, news); err != nil {
				return err
			}
		}
		px := b.e.Market.Price()
		f = Forecast{Who: who, Side: side, Why: why, News: news, Opens: now, Ends: now + int64(hours)*hour, From: px, To: px, Gain: -costs}
		x.Now, x.Asked = append(x.Now, f), append(x.Asked, now)
		b.note(store.Info, who, "news", fmt.Sprintf("Forecast: %s within %d hours, from $%.2f. %s", f.Says(), hours, px, why))
		b.save()
		return nil
	})
	return f, err
}

// removes makes the rule's forecast when an exchange removes Monero.
func (b *Bot) removes(now int64, n store.News) {
	x := &b.mem.Forecasts
	if n.Tier != Official || n.Kind != Delisting || n.Weight < Critical || now-n.Time > ruleLate || b.blocked[n.ID] ||
		slices.ContainsFunc(x.Now, func(f Forecast) bool { return f.Who == Rule }) {
		return
	}
	f := Forecast{Who: Rule, Side: -1, Why: subject(n), News: n.ID, Opens: max(n.Time+ruleWaits, now+ruleSees)}
	f.Ends = f.Opens + ruleLasts
	x.Now = append(x.Now, f)
	b.note(store.Notice, f.by(), "news", fmt.Sprintf("Forecast: %s after such a notice. It counts from %s on, for %d hours. %s", f.Says(), clock(f.Opens), ruleLasts/hour, f.Why))
}

// foresee begins, scores and ends the forecasts. Without a price it waits.
func (b *Bot) foresee(now int64) {
	x := &b.mem.Forecasts
	if len(x.Now) == 0 || b.e.Market.Problem() != "" {
		return
	}
	px, was := b.e.Market.Price(), len(x.Now)
	for i := range x.Now {
		f := &x.Now[i]
		if f.From == 0 && now >= f.Opens && now < f.Opens+ruleLate-ruleWaits {
			f.From = px
			b.note(store.Info, f.by(), "news", fmt.Sprintf("The forecast that %s counts from now on, from $%.2f.", f.Says(), px))
		}
		if f.From != 0 {
			f.To, f.Gain = px, float64(f.Side)*(px/f.From-1)-costs
		}
	}
	x.Now = slices.DeleteFunc(x.Now, func(f Forecast) bool {
		switch {
		case f.From == 0 && now >= f.Opens+ruleLate-ruleWaits:
			b.note(store.Info, f.by(), "news", "The bot did not see the price in time, so the forecast that "+f.Says()+" does not count.")
			return true
		case f.From == 0:
			return false
		case f.Gain <= -tooWrong:
			b.over(f, "It was too wrong to go on.")
			return true
		case now >= f.Ends:
			b.over(f, "Its time is over.")
			return true
		}
		return false
	})
	if len(x.Now) != was {
		b.save()
	}
}

// over writes down what a forecast was worth.
func (b *Bot) over(f Forecast, why string) {
	x := &b.mem.Forecasts
	f.Ends = min(f.Ends, b.now())
	if x.Tally == nil {
		x.Tally = map[string]tally{}
	}
	t := x.Tally[f.Who]
	t.add(f.Gain)
	x.Tally[f.Who] = t
	x.Last = append([]Forecast{f}, x.Last[:min(len(x.Last), shown-1)]...)
	b.note(store.Info, f.by(), "news", fmt.Sprintf("The forecast that %s has ended. %s Monero moved %+.1f%%, which makes %+.1f%% after costs.", f.Says(), why, 100*(f.To/f.From-1), 100*f.Gain))
}

// forget ends the forecasts that rest on a news item, because somebody says that the
// item is worth nothing.
func (b *Bot) forget(id string) {
	x := &b.mem.Forecasts
	x.Now = slices.DeleteFunc(x.Now, func(f Forecast) bool {
		if f.News != id {
			return false
		}
		if f.From != 0 {
			b.over(f, "The news behind it was judged harmless.")
		}
		return true
	})
}

func (b *Bot) forecasts() Forecasts {
	x := b.mem.Forecasts
	return Forecasts{Now: append([]Forecast{}, x.Now...), Last: append([]Forecast{}, x.Last...),
		Rule: x.Tally[Rule].record(), Agent: x.Tally[engine.Agent].record()}
}

func clock(ms int64) string { return time.UnixMilli(ms).Format("15:04") }
