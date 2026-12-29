package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/api"
	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/client"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/service"
	"github.com/fluffypony/wagyubot/internal/store"
)

// answerIn is how long the bot gets to answer a command.
const answerIn = 30 * time.Second

// connect returns a client for the person at this computer, and what the bot does.
func (c *cli) connect(ctx context.Context) (*client.Client, *bot.State, error) {
	cl, err := client.Person(c.dir, c.port)
	if err != nil {
		return nil, nil, err
	}
	ctx, stop := context.WithTimeout(ctx, answerIn)
	defer stop()
	s, err := cl.State(ctx)
	if errors.Is(err, client.ErrNotRunning) {
		if pid, ok := service.Running(c.dir); ok {
			return nil, nil, fmt.Errorf("WagyuBot runs (process %d) but does not answer on port %d. See %s", pid, c.port, filepath.Join(c.dir, logName))
		}
	}
	return cl, s, err
}

// printState puts the bot's situation on one screen.
func (c *cli) printState(s *bot.State) {
	money := "paper money"
	if s.Mode == bot.Live {
		money = c.bold("REAL MONEY") + " on " + short(s.Money.Account)
	}
	phase := string(s.Phase)
	phase = strings.ToUpper(phase[:1]) + phase[1:]
	switch s.Phase {
	case bot.Trading:
		phase = c.good(phase)
	case bot.Blind:
		phase = c.bad("Cannot trade")
	case bot.Leaving:
		phase = c.warn("Selling")
	default:
		phase = c.warn(phase)
	}
	c.line(c.bold(phase) + ", " + money)
	c.say("%s", core.Plain(s.Headline, 600))
	if late := time.Since(time.UnixMilli(s.Time)); late > 15*time.Second && s.Phase != bot.Starting {
		c.say("%s", c.warn("This is from "+ago(late)+" ago: the bot is not updating."))
	}

	m := s.Money
	c.line()
	if m.Known {
		c.row("Profit", fmt.Sprintf("%s since %s, after all fees", c.gain(m.Profit), time.UnixMilli(s.Since).Format("2 Jan")))
		c.row("", fmt.Sprintf("%s in 24 hours, %s in 7 days", c.gain(m.Day), c.gain(m.Week)))
		held := fmt.Sprintf("%s USDC, %.3f HXMR (%s)", usd(m.USDC), m.HXMR, usd(m.HXMRUSD))
		switch {
		case m.Perp <= -0.0005:
			held += fmt.Sprintf(", %.3f XMR short as the hedge", -m.Perp)
		case m.Perp >= 0.0005:
			held += fmt.Sprintf(", %.3f XMR long", m.Perp)
		}
		c.row("Holds", held)
		c.row("", usd(math.Abs(m.Bare))+" exposed to the Monero price")
		c.row("Loss limits", fmt.Sprintf("%s of %s within a day, %s of %s below the best point", usd(m.DayLoss), usd(m.DayLossMax), usd(m.TotalLoss), usd(m.TotalLossMax)))
	} else {
		c.row("Profit", "not known until the bot has read the prices and the account")
	}
	budget := usd(s.Controls.Budget)
	if s.Full != 0 {
		budget += fmt.Sprintf(" (%s until %s, the first day)", usd(m.Budget), when(s.Full))
	}
	c.row("Settings", fmt.Sprintf("budget %s, risk %s, news %s, calls %s", budget, s.Controls.Risk, s.Controls.News, onOff(s.Controls.Calls)))
	if s.Calls.Now != nil {
		c.row("Call", s.Calls.Now.Text)
	} else if s.Controls.Calls {
		label := "Calls"
		for _, m := range s.Calls.Missing {
			c.row(label, m)
			label = ""
		}
	}

	c.line()
	label := "Orders"
	switch {
	case s.Unsure:
		c.row(label, c.warn("Hyperliquid has not confirmed yet which ones rest there"))
		label = ""
	case len(s.Orders) == 0:
		c.row(label, "none")
	}
	for _, o := range s.Orders {
		side, where := c.sell("sell"), "above"
		if o.Side == "buy" {
			side, where = c.buy("buy "), "below"
		}
		c.row(label, fmt.Sprintf("%s %.3f HXMR at $%.2f, %.0f bps %s fair, earns %s", side, o.Sz, o.Px, o.Away, where, usd(o.Earns)))
		label = ""
	}

	if s.Real != "" {
		c.line()
		c.row("Real fills", s.Real)
	}

	if len(s.Limits) > 0 {
		c.line()
	}
	for i, l := range s.Limits {
		label := ""
		if i == 0 {
			label = "Held back"
		}
		what := map[string]string{bot.KindCareful: "careful", bot.KindNoBuying: "no buying", bot.KindPause: "no orders", bot.KindSell: "sells"}[l.Kind]
		who := map[string]string{"rule": "a rule", "you": "you", "agent": "the agent", "news": "the news"}[l.From]
		switch {
		case l.Until != 0:
			who += ", until " + when(l.Until)
		case l.Stays:
			who += ", until you clear it"
		}
		c.row(label, fmt.Sprintf("%s, by %s: %s", what, who, core.Plain(l.Text, 400)))
	}
	if len(s.Needs) > 0 {
		c.line()
	}
	how := map[string]string{"clear": "When you have checked it, run: wagyubot clear", "key": "Or run: wagyubot live", "account": "",
		"sleep": "Then press the button on the dashboard. To open it, run: wagyubot"}
	for i, n := range s.Needs {
		label := ""
		if i == 0 {
			label = "Needs you"
		}
		text := core.Plain(n.Text, 600)
		if h := how[n.Kind]; h != "" {
			text += " " + h
		}
		c.row(label, c.warn(text))
	}
}

func (c *cli) statusCmd(f *flag.FlagSet) func(context.Context, []string) error {
	asJSON := f.Bool("json", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		_, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		if *asJSON {
			return c.printJSON(s)
		}
		c.printState(s)
		return nil
	}
}

func (c *cli) tradesCmd(f *flag.FlagSet) func(context.Context, []string) error {
	asJSON, n := f.Bool("json", false, ""), f.Int("n", 20, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		if *n < 1 || *n > 500 {
			return usage("-n must be from 1 to 500")
		}
		cl, _, err := c.connect(ctx)
		if err != nil {
			return err
		}
		ctx, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		fills, err := cl.Fills(ctx, *n)
		if err != nil {
			return err
		}
		if *asJSON {
			return c.printJSON(fills)
		}
		if len(fills) == 0 {
			c.line("No trades yet.")
			return nil
		}
		slices.Reverse(fills) // the newest at the bottom, next to the prompt
		rows := [][]string{}
		for _, x := range fills {
			side := c.sell("sell")
			if x.Side == core.Buy {
				side = c.buy("buy")
			}
			coin := "HXMR"
			if x.Coin == core.XMR {
				coin = "XMR hedge"
			}
			mode := ""
			if x.Mode == bot.Paper {
				mode = "paper"
			}
			rows = append(rows, []string{when(x.Time), side, fmt.Sprintf("%.3f", x.Sz), coin, fmt.Sprintf("$%.2f", x.Px),
				usd(x.Px * x.Sz), usd(x.FeeUSD), c.gain(x.Gain), c.dim(mode)})
		}
		c.table([]string{"Time", "Side", "Amount", "", "Price", "Value", "Fee", "Vs fair", ""}, rows, 2, 4, 5, 6, 7)
		c.line()
		c.say("%s", c.dim("Vs fair: what the trade was worth at that moment, before fees."))
		return nil
	}
}

func (c *cli) newsCmd(f *flag.FlagSet) func(context.Context, []string) error {
	asJSON, hours, all := f.Bool("json", false, ""), f.Int("hours", 48, ""), f.Bool("all", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		if *hours < 1 || *hours > 24*90 {
			return usage("--hours must be from 1 to 2160")
		}
		cl, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		ctx, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		// The items that matter are fetched apart, so that noise cannot push them out.
		least := 1
		if *all || *asJSON {
			least = 0
		}
		items, err := cl.News(ctx, *hours, least, 300)
		if err != nil {
			return err
		}
		if *asJSON {
			return c.printJSON(items)
		}
		// The bot also finds old items when it looks at a source for the first time.
		// One without a time counts from when the bot saw it.
		at := func(n store.News) int64 { return cmp.Or(n.Time, n.Seen) }
		dated := func(n store.News) string {
			if n.Time == 0 {
				return "first seen " + when(n.Seen)
			}
			return when(n.Time)
		}
		items = slices.DeleteFunc(items, func(n store.News) bool { return at(n) < s.Time-int64(*hours)*time.Hour.Milliseconds() })
		slices.SortStableFunc(items, func(a, b store.News) int { return cmp.Compare(at(a), at(b)) })
		// The reports of one event are told together.
		for _, g := range bot.ByEvent(items) {
			lead, grave := g[0], bot.Gravity(g)
			weight := []string{"noise", "worth knowing", "serious", "critical"}[min(max(grave, 0), 3)]
			switch grave {
			case bot.Critical:
				weight = c.bad(weight)
			case bot.Serious:
				weight = c.warn(weight)
			default:
				weight = c.dim(weight)
			}
			tiers := map[int]string{bot.Official: "official", bot.Press: "press", bot.Rumour: "rumour"}
			from := core.Plain(lead.Source, 40) + ", " + tiers[lead.Tier]
			if len(g) > 1 {
				from = core.Plain(bot.Publishers(g), 200)
			}
			c.line(fmt.Sprintf("%s  %s  %s", dated(lead), weight, c.dim(from)))
			c.wrapped("  ", core.Plain(lead.Title, 200))
			shown, more := bot.Shown(g)
			for _, n := range shown[1:] {
				c.wrapped("  ", fmt.Sprintf("%s (%s, %s, %s)", core.Plain(n.Title, 200), core.Plain(n.Source, 40), tiers[n.Tier], dated(n)))
			}
			if more != "" {
				c.wrapped("  ", more)
			}
			if since := bot.Since(lead, s.Time); since != "" {
				c.wrapped("  ", "Monero after it: "+since)
			}
			if did := cmp.Or(lead.Status, lead.Did); did != "" {
				c.wrapped("  ", "Bot: "+core.Plain(did, 200))
			}
			for _, n := range g {
				if n.Verdict != "" {
					c.wrapped("  ", "Agent: "+core.Plain(n.Verdict+". "+n.Note, 400))
				}
			}
		}
		for _, x := range s.Forecasts.Now {
			c.wrapped("", core.Plain(x.String(), 500))
		}
		if quiet := s.Unheard(); quiet != "" {
			c.wrapped("", "No answer from "+quiet+", so what is reported there is missing here.")
		}
		switch {
		case len(items) > 0:
		case s.Controls.News == "off":
			c.say("The bot reads no news. To change that, run: wagyubot set news guard")
		case *all:
			c.say("No news in the last %d hours.", *hours)
		default:
			c.say("Nothing that matters in the last %d hours. Add --all to see what the rules take for noise.", *hours)
		}
		return nil
	}
}

func (c *cli) entry(e store.Entry) {
	stamp := fmt.Sprintf("%-12s %-5s ", when(e.Time), e.Who)
	for i, text := range strings.Split(e.Text, "\n") { // a report can have several lines
		text = core.Plain(text, 1600)
		switch {
		case e.Level == store.Urgent && i == 0:
			text = c.bad("Urgent: ") + text
		case e.Level == store.Notice:
			text = c.bold(text)
		}
		for _, l := range wrap(text, c.width-len(stamp)) {
			c.line(c.dim(stamp) + l)
			stamp = strings.Repeat(" ", len(stamp))
		}
	}
}

func (c *cli) logCmd(f *flag.FlagSet) func(context.Context, []string) error {
	asJSON, n, follow := f.Bool("json", false, ""), f.Int("n", 50, ""), f.Bool("follow", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		if *n < 1 || *n > 500 {
			return usage("-n must be from 1 to 500")
		}
		cl, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		entries, err := cl.Journal(ctx, 0, store.Info, *n)
		if err != nil {
			return err
		}
		slices.Reverse(entries)
		// With --follow, JSON is one entry a line, so that a reader can act on each.
		show := func(e store.Entry) error {
			if *asJSON {
				return c.jsonLine(e)
			}
			c.entry(e)
			return nil
		}
		if *asJSON && !*follow {
			return c.printJSON(entries)
		}
		after := s.Latest
		for _, e := range entries {
			if err := show(e); err != nil {
				return err
			}
			after = max(after, e.ID)
		}
		for *follow {
			w, err := c.await(ctx, cl, after, store.Info, time.Minute)
			if errors.Is(err, context.Canceled) {
				return nil // Ctrl+C is how following ends
			}
			if err != nil {
				return err
			}
			for _, e := range w.Entries {
				if err := show(e); err != nil {
					return err
				}
			}
			after = w.Latest
		}
		return nil
	}
}

// gone is how long a bot may be away, for a restart or an upgrade, before a command
// that waits for it gives up.
var gone = 90 * time.Second

// await asks the bot to answer when something happened, and rides out a restart.
func (c *cli) await(ctx context.Context, cl *client.Client, after int64, least store.Level, long time.Duration) (w *api.Wait, err error) {
	var since time.Time
	for {
		w, err = cl.Wait(ctx, after, least, long)
		if err == nil || ctx.Err() != nil {
			return w, ctx.Err()
		}
		if since.IsZero() {
			since = time.Now()
		}
		if time.Since(since) > gone {
			return nil, fmt.Errorf("the bot stopped answering: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
		// A new start may have made new tokens.
		if again, err := client.Person(c.dir, c.port); err == nil {
			cl = again
		}
	}
}

const positionName = "wait-position"

func (c *cli) waitCmd(f *flag.FlagSet) func(context.Context, []string) error {
	asJSON, long, level := f.Bool("json", false, ""), f.Duration("for", time.Hour, ""), f.String("level", "notice", "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		least := slices.Index([]string{"info", "notice", "urgent"}, *level)
		switch {
		case least < 0:
			return usage("--level must be info, notice or urgent")
		case *long <= 0 || *long > 7*24*time.Hour:
			return usage("--for must be a time up to 168h, such as 30m or 8h")
		}
		cl, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		path := filepath.Join(c.dir, positionName)
		after, err := position(path)
		if err != nil {
			return err
		}
		// The first call begins now. So does one whose place is past the end of the
		// journal: the data was deleted since.
		if after < 0 || s.Latest > 0 && after > s.Latest {
			after = s.Latest
		}
		for end := time.Now().Add(*long); ; {
			left := max(time.Until(end), time.Second)
			w, err := c.await(ctx, cl, after, store.Level(least), min(left, time.Minute))
			if err != nil {
				return err
			}
			after = w.Latest
			over := !time.Now().Before(end)
			if len(w.Entries) == 0 && !over {
				if err := remember(path, after); err != nil {
					return err
				}
				continue
			}
			if *asJSON {
				err = c.printJSON(w)
			} else if len(w.Entries) > 0 {
				for _, e := range w.Entries {
					c.entry(e)
				}
				c.line()
				c.printState(w.State)
			} else {
				c.say("Nothing happened that needs a look in %s.", strings.TrimSuffix(strings.TrimSuffix(long.String(), "0s"), "0m"))
				c.say("%s", core.Plain(w.State.Headline, 600))
			}
			if err != nil {
				return err
			}
			// Only now: what was not printed is shown again next time.
			return remember(path, after)
		}
	}
}

// position is the number of the last journal entry that wait has passed, or -1.
func position(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return -1, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return -1, nil
	}
	return n, nil
}

func remember(path string, n int64) error {
	return os.WriteFile(path, []byte(strconv.FormatInt(n, 10)+"\n"), 0o600)
}
