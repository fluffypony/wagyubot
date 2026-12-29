package bot

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/risk"
	"github.com/fluffypony/wagyubot/internal/store"
)

// Who may do what: the agent and the news can only hold the bot back, for a limited
// time. Everything that allows more, and everything that sells, needs a person. The
// rule is enforced here and nowhere else, whatever an AI model was told.

// Confirm is returned when something can cost real money and the person has not said
// yet that they mean it.
type Confirm struct {
	What string // in a few words, such as "a larger budget"
	Text string // what will happen
}

func (c *Confirm) Error() string { return c.Text }

// MoreRisk asks for a yes to settings that allow more.
func MoreRisk(what string) *Confirm {
	return &Confirm{What: what, Text: "This allows " + what + " with real money. Confirm it to go ahead"}
}

const (
	// minHold and maxHold are how long the agent may hold the bot back at a time.
	minHold = 5 * minute
	maxHold = 6 * hour
	// maxHeld is how many minutes in 24 hours it may do so altogether. Somebody who
	// fools the agent with planted news must not be able to switch the bot off.
	maxHeld = 8 * 60
)

// Set changes the controls.
func (b *Bot) Set(ctx context.Context, c engine.Controls, sure bool) error {
	return b.change(ctx, func() error {
		if err := c.Check(); err != nil {
			return err
		}
		old := b.mem.Controls
		if c == old {
			return nil
		}
		if what := c.Riskier(old); what != "" && b.mem.Mode == Live && !sure {
			return MoreRisk(what)
		}
		seen, was := b.seen(), b.tooMuch()
		b.apply(c)
		text := changes(old, c)
		// Less risk has smaller limits. What was lost before must not pass them now, or
		// the wish to be careful would end in a sale.
		smaller := c.Losses().Day*c.Budget < old.Losses().Day*old.Budget
		switch {
		case was || !smaller:
		case !seen:
			b.recount()
			text += " The loss limits count from here."
		case b.tooMuch():
			b.recount()
			text += " More than these settings allow is lost already, so the loss limits count from here."
		}
		b.note(store.Info, engine.You, "setting", text)
		b.save()
		return nil
	})
}

// seen says whether the bot knows what the account is worth right now.
func (b *Bot) seen() bool { return b.e.Market.Problem() == "" && b.e.Main.Venue.Ready() }

// recount makes the loss limits count from here, or from when the bot next knows what
// the account is worth.
func (b *Bot) recount() {
	t := b.e.Main
	t.Score.Anew = true
	if b.seen() {
		t.Score.Update(b.now(), t.Score.Profit(t.Equity(b.e.Market)))
	}
}

// tooMuch says whether the account has lost more than the settings allow. While the
// bot does not see it, the alarms say what it was.
func (b *Bot) tooMuch() bool {
	t := b.e.Main
	if !b.seen() {
		return slices.ContainsFunc(b.e.Purse.Alarms(), func(a risk.Alarm) bool { return a.Key == "day" || a.Key == "drawdown" })
	}
	day, total := t.Score.Update(b.now(), t.Score.Profit(t.Equity(b.e.Market)))
	return day > b.e.Losses.Day*t.Params.Budget || total > b.e.Losses.Total*t.Params.Budget
}

// apply puts the controls into force. The edge stays with the ladder.
func (b *Bot) apply(c engine.Controls) {
	b.mem.Controls = c
	b.e.Losses, b.e.Asks = c.Losses(), c.Calls
	if !c.Calls {
		b.mem.Call.Withdraw()
	}
	p := c.Params()
	for _, t := range b.e.Traders {
		q := p
		q.Budget, q.Edge = t.Params.Budget, t.Params.Edge
		t.Params = q
	}
	if b.e.Market.Problem() == "" {
		b.scale = 0 // forget the old size
		b.budget(b.now())
	}
}

func changes(old, c engine.Controls) string {
	var s []string
	if c.Budget != old.Budget {
		s = append(s, fmt.Sprintf("the budget from %.0f to %.0f dollars", old.Budget, c.Budget))
	}
	if c.Risk != old.Risk {
		s = append(s, "the risk from "+old.Risk+" to "+c.Risk)
	}
	if c.News != old.News {
		s = append(s, "the reaction to news from "+old.News+" to "+c.News)
	}
	if c.Calls != old.Calls {
		s = append(s, "calls for Monero from "+onOff(old.Calls)+" to "+onOff(c.Calls))
	}
	return "Changed " + strings.Join(s, " and ") + "."
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// Stop takes the orders down until a person starts the bot again. With sell it also
// sells the HXMR and closes the hedge; without it, the hedge stays and is kept in
// balance. An alarm that sells still does so.
func (b *Bot) Stop(ctx context.Context, sell bool) error {
	return b.change(ctx, func() error {
		kind, text := KindPause, "Stopped. The bot takes its orders down and places no new ones. It keeps the HXMR and its hedge, unless an alarm makes it sell them."
		if sell {
			kind, text = KindSell, "Stopped. The bot sells its HXMR and closes the hedge."
		}
		b.lift(engine.You)
		b.hold(engine.You, kind, 0, text, "")
		b.note(store.Notice, engine.You, "hold", text)
		b.save()
		return nil
	})
}

// Start ends the stop that a person made. Alarms that need a person stay.
func (b *Bot) Start(ctx context.Context) error {
	return b.change(ctx, func() error {
		if b.lift(engine.You) {
			b.note(store.Notice, engine.You, "hold", "Started again.")
			b.save()
		}
		return nil
	})
}

// Clear ends the alarms that wait for a person.
func (b *Bot) Clear(ctx context.Context) error {
	return b.change(ctx, func() error {
		n := len(b.e.Guard.Latched()) + len(b.e.Purse.Latched())
		if n == 0 {
			return nil
		}
		now := b.now()
		b.e.Guard.Clear(now)
		b.e.Purse.Clear(now)
		b.recount() // or the same alarm would come straight back
		b.note(store.Notice, engine.You, "alarm", "The alarms were checked and cleared. The loss limits count from here.")
		b.save()
		return nil
	})
}

// Hold lets somebody keep the bot back for some minutes. A new hold of the agent
// replaces its last one. The agent gets no more time than it has left.
func (b *Bot) Hold(ctx context.Context, who, kind string, minutes int, why string) (l Limit, err error) {
	err = b.change(ctx, func() error {
		now := b.now()
		length := int64(minutes) * minute
		why = Plain(why, 300)
		switch {
		case who != engine.You && who != engine.Agent:
			return errors.New("only a person or their agent can do this")
		case kind != KindCareful && kind != KindNoBuying && kind != KindPause:
			return fmt.Errorf("the kind must be %s, %s or %s", KindCareful, KindNoBuying, KindPause)
		case length < minHold || length > maxHold:
			return fmt.Errorf("a hold lasts from %d to %d minutes", minHold/minute, maxHold/minute)
		case why == "":
			return errors.New("say why, so that the user understands it later")
		case who == engine.Agent && b.allowance(now) < minute:
			return fmt.Errorf("the agent has held the bot back for %d of the last 24 hours; only a person can do it longer", maxHeld/60)
		}
		if who == engine.Agent {
			length = min(length, b.allowance(now))
		}
		// What it judged to be real news stays.
		b.e.Holds = slices.DeleteFunc(b.e.Holds, func(h engine.Hold) bool { return h.From == who && h.News == "" })
		h := b.hold(who, kind, now+length, why, "")
		b.note(store.Notice, who, "hold", fmt.Sprintf("%s for %d minutes: %s", doing[kind], length/minute, why))
		b.save()
		l = Limit{ID: h.ID, From: h.From, Kind: h.Kind, Text: h.Text, Since: h.Since, Until: h.Until}
		return nil
	})
	return l, err
}

// allowance is for how long the agent may still hold the bot back, in ms.
func (b *Bot) allowance(now int64) int64 {
	return int64(max(0, maxHeld-b.mem.AgentTime.used(now))) * minute
}

var doing = map[string]string{KindCareful: "Trades carefully", KindNoBuying: "Buys no HXMR", KindPause: "Takes its orders down"}

// Release ends a hold. The agent can only end its own.
func (b *Bot) Release(ctx context.Context, who string, id int64) error {
	return b.change(ctx, func() error {
		i := slices.IndexFunc(b.e.Holds, func(h engine.Hold) bool { return h.ID == id })
		switch {
		case i < 0:
			return errors.New("there is no such hold any more")
		case who != engine.You && b.e.Holds[i].From != who:
			return errors.New("the agent can only end its own hold")
		}
		h := b.e.Holds[i]
		b.e.Holds = slices.Delete(b.e.Holds, i, i+1)
		b.note(store.Info, who, "hold", "Ended early: "+h.Text)
		b.save()
		return nil
	})
}

// hold adds a hold. It runs in the loop.
func (b *Bot) hold(from, kind string, until int64, text, news string) engine.Hold {
	b.mem.HoldID++
	h := engine.Hold{ID: b.mem.HoldID, From: from, Kind: kind, Text: text, News: news, Limits: kinds[kind], Since: b.now(), Until: until}
	b.e.Holds = append(b.e.Holds, h)
	// The minute in which it begins counts, however soon it ends.
	switch from {
	case engine.Agent:
		b.mem.AgentTime.mark(h.Since)
	case engine.News:
		b.mem.NewsTime.mark(h.Since)
	}
	return h
}

// lift ends all holds of somebody and reports whether there were any.
func (b *Bot) lift(from string) bool {
	n := len(b.e.Holds)
	b.e.Holds = slices.DeleteFunc(b.e.Holds, func(h engine.Hold) bool { return h.From == from })
	return len(b.e.Holds) != n
}

// Report puts a text of the agent into the journal, where the user reads it. An
// urgent one is also shown on the desktop.
func (b *Bot) Report(ctx context.Context, who, text string, urgent bool) error {
	var lines []string
	for _, l := range strings.SplitN(text, "\n", 20) {
		if l = Plain(l, 1500); l != "" {
			lines = append(lines, l)
		}
	}
	text = strings.Join(lines, "\n")
	if t := []rune(text); len(t) > 1500 {
		text = string(t[:1499]) + "…"
	}
	if text == "" {
		return errors.New("the report is empty")
	}
	l := store.Info
	if urgent {
		l = store.Urgent
	}
	return b.change(ctx, func() error {
		b.note(l, who, "note", text)
		return nil
	})
}

// Seen notes that an agent used the bot.
func (b *Bot) Seen(ctx context.Context, name string) {
	_ = b.do(ctx, func() error {
		now := b.now()
		c := &b.caller
		if name = Plain(name, 40); name != "" {
			c.name = name
		}
		c.turn(now / hour)
		c.calls[c.hour%24]++
		c.seen = now
		return nil
	})
}

// turn empties the counters of the hours that passed.
func (c *caller) turn(h int64) {
	if h-c.hour > 24 {
		c.hour = h - 24
	}
	for c.hour < h {
		c.hour++
		c.calls[c.hour%24] = 0
	}
}

func (b *Bot) agentUse(now int64) AgentUse {
	b.caller.turn(now / hour)
	u := AgentUse{Name: b.caller.name, Seen: b.caller.seen, Held: b.mem.AgentTime.used(now), HeldMax: maxHeld, Wakes: b.mem.Harness, Can: b.harnesses}
	for _, n := range b.caller.calls {
		u.Calls += n
	}
	return u
}

// spells counts the minutes that the agent and the news hold the bot back, and ends
// that when it was too much. A minute counts when a hold was there in any part of it:
// hold marks the one in which it begins, and this each one that it goes on into.
func (b *Bot) spells(now int64) {
	for _, x := range []struct {
		who string
		s   *spell
	}{{engine.Agent, &b.mem.AgentTime}, {engine.News, &b.mem.NewsTime}} {
		if !slices.ContainsFunc(b.e.Holds, func(h engine.Hold) bool { return h.From == x.who }) {
			continue
		}
		x.s.mark(now)
		if x.s.used(now) >= maxHeld {
			b.lift(x.who)
			who := map[string]string{engine.Agent: "The agent has", engine.News: "News has"}[x.who]
			b.note(store.Urgent, "bot", "hold", fmt.Sprintf("%s held the bot back for %d of the last 24 hours. The bot trades normally again. Stop it yourself if you think that it should not.", who, maxHeld/60))
		}
	}
}

// spell remembers when something was going on, to add up the last 24 hours.
type spell struct {
	// Spans are runs of minutes, both ends included.
	Spans [][2]int64 `json:"spans"`
}

func (s *spell) mark(now int64) {
	m := now / minute
	if n := len(s.Spans); n > 0 && s.Spans[n-1][1] >= m-1 {
		s.Spans[n-1][1] = m
		return
	}
	s.Spans = append(s.Spans, [2]int64{m, m})
}

func (s *spell) used(now int64) int {
	from := now/minute - 24*60 + 1
	n := int64(0)
	for _, x := range s.Spans {
		n += max(0, x[1]-max(x[0], from)+1)
	}
	s.Spans = slices.DeleteFunc(s.Spans, func(x [2]int64) bool { return x[1] < from })
	return int(n)
}

const (
	wakeEvery = 30 * minute
	wakeMost  = 12 // in 24 hours
)

// SetHarness chooses the AI agent that the bot starts by itself when something needs
// judgement, and once a day for a report. "" means none.
func (b *Bot) SetHarness(ctx context.Context, id string) error {
	found := b.seek() // one that was installed a moment ago counts
	return b.change(ctx, func() error {
		b.harnesses = found
		i := slices.IndexFunc(b.harnesses, func(h Harness) bool { return h.ID == id })
		switch {
		case id == b.mem.Harness:
			return nil
		case id == "":
			b.note(store.Info, engine.You, "setting", "The bot starts no AI agent by itself any more.")
		case i < 0 || b.opt.Wake == nil:
			return fmt.Errorf("the bot cannot find %s on this computer", id)
		default:
			b.note(store.Info, engine.You, "setting", "The bot starts "+b.harnesses[i].Name+" when something needs judgement, and once a day for a report.")
		}
		b.mem.Harness, b.mem.WokenAt = id, nil
		b.save()
		return nil
	})
}

// wake starts the user's agent, if the user wants that and it did not just run. The
// reason never contains text from outside.
func (b *Bot) wake(reason string) bool {
	now := b.now()
	b.mem.WokenAt = slices.DeleteFunc(b.mem.WokenAt, func(t int64) bool { return t < now-day })
	n := len(b.mem.WokenAt)
	if b.e.Asleep || b.opt.Wake == nil || b.mem.Harness == "" || n >= wakeMost || n > 0 && now-b.mem.WokenAt[n-1] < wakeEvery {
		return false
	}
	b.mem.WokenAt = append(b.mem.WokenAt, now)
	id := b.mem.Harness
	go func() {
		if err := b.opt.Wake(b.ctx, id, reason); err != nil && b.ctx.Err() == nil {
			_ = b.do(b.ctx, func() error {
				b.note(store.Notice, "bot", "trouble", "The bot could not start your AI agent: "+Plain(err.Error(), 300))
				return nil
			})
		}
	}()
	return true
}

// Plain makes text from outside harmless to show: one line, no control characters,
// no invisible ones, not longer than n letters.
func Plain(s string, n int) string {
	var out strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case r == utf8.RuneError, unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Co, unicode.Cs, unicode.Variation_Selector):
			continue
		}
		if space && out.Len() > 0 {
			out.WriteByte(' ')
		}
		space = false
		out.WriteRune(r)
	}
	if t := []rune(out.String()); len(t) > n {
		return strings.TrimSpace(string(t[:n-1])) + "…"
	}
	return out.String()
}

// round2 is for dollars in messages to people.
func round2(x float64) float64 { return math.Round(x*100) / 100 }
