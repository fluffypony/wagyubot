package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/client"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
)

// input reads one line that a person typed.
func (c *cli) input(ctx context.Context, question string) (string, error) {
	fmt.Fprint(c.out, question+" ")
	type answer struct {
		s   string
		err error
	}
	got := make(chan answer, 1)
	go func() {
		// One byte at a time, so that nothing of the next answer is taken along.
		s, err := bufio.NewReader(oneByte{c.in}).ReadString('\n')
		got <- answer{strings.TrimSpace(s), err}
	}()
	select {
	case a := <-got:
		if a.err != nil && a.s == "" {
			c.line()
			return "", errors.New("no answer, so nothing was changed")
		}
		return a.s, nil
	case <-ctx.Done():
		c.line()
		return "", ctx.Err()
	}
}

// yes asks a person to agree. Only "y" or "yes" does.
func (c *cli) yes(ctx context.Context, question string) error {
	a, err := c.input(ctx, question+" [y/N]")
	if err != nil {
		return err
	}
	if a = strings.ToLower(a); a != "y" && a != "yes" {
		return errors.New("nothing was changed")
	}
	return nil
}

// agree gets a person's yes for something that real money hangs on: from the flag,
// or by asking. Without a terminal and without the flag the answer is no.
func (c *cli) agree(ctx context.Context, flagged bool, question, what string) error {
	switch {
	case flagged:
		return nil
	case c.term:
		return c.yes(ctx, question)
	}
	return ask(what + ". That needs a person's yes: run it in a terminal, or add --yes if the user asked for it")
}

// means says what settings allow, in dollars. held is the HXMR in the account now,
// which can be more than they let the bot buy: then that is what is at stake.
func (c *cli) means(x engine.Controls, held float64) {
	loss := x.Losses()
	c.say("With budget %s and risk %s:", usd(x.Budget), x.Risk)
	holds := fmt.Sprintf("It holds at most %s of HXMR.", usd(x.Params().Cap*x.Budget))
	if held >= x.Params().Cap*x.Budget+1 {
		holds = fmt.Sprintf("It buys HXMR up to %s, but the account holds %s now.", usd(x.Params().Cap*x.Budget), usd(held))
	}
	c.wrapped("  ", holds+" That is what you lose if HXMR becomes worthless.")
	c.wrapped("  ", fmt.Sprintf("After a loss of %s within a day it buys no more HXMR until the loss is less than half of that.", usd(loss.Day*x.Budget)))
	c.wrapped("  ", fmt.Sprintf("The same goes for a loss of %s from its best point. If the loss stays above that for half an hour, it sells and stops.", usd(loss.Total*x.Budget)))
}

var newsMeans = map[string]string{
	"off":      "It reads no news.",
	"guard":    "Critical news takes its orders down, once two publishers report it.",
	"balanced": "Serious news stops buying too, once two publishers report it.",
	"fast":     "News worth knowing makes it trade carefully too, once two publishers report it.",
}

var callsMean = map[string]string{
	"off": "It asks you for no Monero.",
	"on": "When the bot has little or no HXMR and HXMR trades above Monero, it may ask you for Monero that you would sell anyway. " +
		"What you send is sold for USDC, at a price that can be lower than the one then shown. While your Monero is on its way, it buys no HXMR. It asks only with real money, and only once a paper account has followed 5 calls of its own and they have earned something.",
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (c *cli) setCmd(f *flag.FlagSet) func(context.Context, []string) error {
	sure := f.Bool("yes", false, "")
	return func(ctx context.Context, args []string) error {
		if len(args) == 0 || len(args)%2 != 0 {
			return usage("say what to set, for example: wagyubot set budget 2000 risk calm")
		}
		var want engine.Controls
		calls := "" // on, off or not typed
		for i := 0; i < len(args); i += 2 {
			name, v := args[i], strings.ToLower(args[i+1])
			switch name {
			case "budget":
				n, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimPrefix(v, "$"), ",", ""), 64)
				if err != nil || !(n >= engine.MinBudget && n <= engine.MaxBudget) {
					return usage(fmt.Sprintf("the budget must be from %s to %s", usd(engine.MinBudget), usd(engine.MaxBudget)))
				}
				want.Budget = n
			case "risk":
				if !slices.Contains(engine.RiskLevels, v) {
					return usage("the risk must be calm, steady or bold")
				}
				want.Risk = v
			case "news":
				if !slices.Contains(engine.NewsLevels, v) {
					return usage("the reaction to news must be off, guard, balanced or fast")
				}
				want.News = v
			case "calls":
				if v != "on" && v != "off" {
					return usage("calls must be on or off")
				}
				calls = v
			default:
				return usage(fmt.Sprintf("there is no setting %q: there are budget, risk, news and calls", name))
			}
		}
		cl, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		// Only what was typed changes; the rest stays as the bot has it.
		over := func(x engine.Controls) engine.Controls {
			if want.Budget != 0 {
				x.Budget = want.Budget
			}
			if want.Risk != "" {
				x.Risk = want.Risk
			}
			if want.News != "" {
				x.News = want.News
			}
			if calls != "" {
				x.Calls = calls == "on"
			}
			return x
		}
		old, x := s.Controls, over(s.Controls)
		if x == old {
			c.line("It is set like that already.")
			return nil
		}
		if x.Budget != old.Budget {
			c.row("Budget", usd(old.Budget)+" -> "+c.bold(usd(x.Budget)))
		}
		if x.Risk != old.Risk {
			c.row("Risk", old.Risk+" -> "+c.bold(x.Risk))
		}
		if x.News != old.News {
			c.row("News", old.News+" -> "+c.bold(x.News))
			c.row("", newsMeans[x.News])
		}
		if x.Calls != old.Calls {
			c.row("Calls", onOff(old.Calls)+" -> "+c.bold(onOff(x.Calls)))
			c.row("", callsMean[onOff(x.Calls)])
		}
		if x.Budget != old.Budget || x.Risk != old.Risk {
			c.means(x, s.Money.HXMRUSD)
		}
		risky := x.Riskier(old)
		if risky != "" && s.Mode == bot.Live {
			if err := c.agree(ctx, *sure, "This allows "+risky+" with real money. Go ahead?", "this allows "+risky+" with real money"); err != nil {
				return err
			}
		}
		ctx, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		// Somebody may have changed another setting while the question stood.
		now, err := cl.State(ctx)
		if err != nil {
			return err
		}
		_, err = cl.Set(ctx, over(now.Controls), risky != "" && s.Mode == bot.Live)
		var refused *client.Refused
		if errors.As(err, &refused) && refused.Confirm != "" {
			return ask(refused.Text) // it went live a moment ago
		}
		if err != nil {
			return err
		}
		c.line("Done.")
		return nil
	}
}

// after prints what the bot does once a command went through.
func (c *cli) after(ctx context.Context, cl *client.Client) error {
	ctx, stop := context.WithTimeout(ctx, answerIn)
	defer stop()
	s, err := cl.State(ctx)
	if err != nil {
		return err
	}
	c.say("%s", core.Plain(s.Headline, 600))
	for _, n := range s.Needs {
		if n.Kind == "clear" {
			c.say("%s", c.warn("An alarm still waits for you: "+core.Plain(n.Text, 600)+" When you have checked it, run: wagyubot clear"))
		}
	}
	return nil
}

func (c *cli) stopCmd(f *flag.FlagSet) func(context.Context, []string) error {
	sell, sure := f.Bool("sell", false, ""), f.Bool("yes", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		cl, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		if *sell && s.Mode == bot.Live {
			q := fmt.Sprintf("Sell %.3f HXMR (%s) and close the hedge, with real money?", s.Money.HXMR, usd(s.Money.HXMRUSD))
			if !s.Money.Known {
				q = "The bot has not read the account yet. Sell all its HXMR and close the hedge, with real money?"
			}
			if err := c.agree(ctx, *sure, q, "this sells the HXMR of the real account"); err != nil {
				return err
			}
		}
		within, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		if err := cl.Stop(within, *sell); err != nil {
			return err
		}
		s, err = c.stopped(ctx, cl, *sell)
		if err != nil {
			return err
		}
		switch {
		case *sell && s.Phase == bot.Paused:
			c.say("Stopped. %s To follow it, run: wagyubot status", core.Plain(s.Headline, 600))
		case *sell:
			c.say("Stopped. The bot now sells its HXMR and closes the hedge. To follow it, run: wagyubot status")
		case s.Phase == bot.Leaving:
			c.say("Stopped. But an alarm still makes the bot sell its HXMR and close the hedge. To follow it, run: wagyubot status")
		default:
			c.say("Stopped. The orders are down. The bot keeps the HXMR and its hedge, unless an alarm makes it sell them. To trade again, run: wagyubot start")
		}
		return nil
	}
}

// downIn is how long a stop waits for the exchange to confirm it.
var downIn = 20 * time.Second

// stopped waits until the orders are down or, with sell, until the bot can sell. The
// orders with which an alarm sells may stay. When that takes too long or cannot be, it
// says what the user has to know.
func (c *cli) stopped(ctx context.Context, cl *client.Client, sell bool) (*bot.State, error) {
	begin, said := time.Now(), false
	for {
		s, err := cl.State(ctx)
		if err != nil {
			return nil, fmt.Errorf("the bot has the order to stop, but it is unknown whether its orders are down: %w", err)
		}
		down := !slices.ContainsFunc(s.Orders, func(o bot.Quote) bool { return !o.Exit })
		dead := slices.ContainsFunc(s.Needs, func(n bot.Need) bool { return n.Kind == "account" })
		switch late := time.Since(begin); {
		case dead:
			return nil, errors.New("The bot has stopped. " + core.Plain(s.Headline, 600))
		case !s.Unsure && (sell && s.Phase != bot.Blind || !sell && down):
			return s, nil
		case late > downIn && sell:
			return nil, errors.New("The bot has the order to sell, but it cannot trade right now. It sells as soon as it can. " + core.Plain(s.Headline, 600) + " To follow it, run: wagyubot status")
		case late > downIn:
			return nil, errors.New("The bot has stopped and places no new orders, but Hyperliquid has not confirmed that the old ones are down. It keeps trying. Look again with wagyubot status, or cancel them yourself at Hyperliquid")
		case late > 3*time.Second && !said:
			c.line("Waiting for Hyperliquid to confirm it.")
			said = true
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (c *cli) startCmd(f *flag.FlagSet) func(context.Context, []string) error {
	sure := f.Bool("yes", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		cl, s, err := c.upForUser(ctx)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(s.Limits, func(l bot.Limit) bool { return l.From == engine.You }) {
			c.say("The bot is not stopped.")
			return c.after(ctx, cl)
		}
		if s.Mode == bot.Live {
			if err := c.agree(ctx, *sure, "Trade with real money again?", "this trades with real money again"); err != nil {
				return err
			}
		}
		within, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		if err := cl.Start(within); err != nil {
			return err
		}
		c.line("Started.")
		return c.after(ctx, cl)
	}
}

func (c *cli) clearCmd(f *flag.FlagSet) func(context.Context, []string) error {
	sure := f.Bool("yes", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		cl, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		waiting := 0
		for _, n := range s.Needs {
			if n.Kind == "clear" {
				c.say("%s", core.Plain(n.Text, 600))
				waiting++
			}
		}
		if waiting == 0 {
			c.line("No alarm waits for you.")
			return nil
		}
		if s.Mode == bot.Live {
			if err := c.agree(ctx, *sure, "Have you checked this, and may the bot use real money again?", "this ends the alarms of the real account"); err != nil {
				return err
			}
		}
		within, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		if err := cl.Clear(within); err != nil {
			return err
		}
		c.line("Cleared. The loss limits count from here.")
		return c.after(ctx, cl)
	}
}

var agents = []string{"claude", "codex", "opencode", "off"}

// runAgent starts one run of the agent now, for a schedule of the user's own such as
// cron. It may do what it may when the bot starts it: use the bot's tools and search
// the web.
func (c *cli) runAgent(ctx context.Context, what string) error {
	_, s, err := c.up(ctx, false)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(s.Agent.Can, func(h bot.Harness) bool { return h.ID == s.Agent.Wakes })
	if i < 0 && len(s.Agent.Can) == 1 {
		i = 0
	}
	if i < 0 {
		return errors.New("choose the agent first. Run: wagyubot agent claude, or codex or opencode")
	}
	exe, err := program()
	if err != nil {
		return err
	}
	if what = core.Plain(what, 1000); what == "" {
		what = "Look at what happened in the last hour."
	}
	c.say("%s looks at the bot now. That can take some minutes.", s.Agent.Can[i].Name)
	if err := c.wake(ctx, s.Agent.Can[i].ID, exe, what); err != nil {
		return err
	}
	c.say("Done. What it wrote is in the journal. Run: wagyubot log")
	return nil
}

func (c *cli) agentCmd(f *flag.FlagSet) func(context.Context, []string) error {
	asJSON := f.Bool("json", false, "")
	return func(ctx context.Context, args []string) error {
		if len(args) > 0 && args[0] == "run" {
			return c.runAgent(ctx, strings.Join(args[1:], " "))
		}
		if len(args) > 1 || len(args) == 1 && !slices.Contains(agents, args[0]) {
			return usage("choose one of: " + strings.Join(agents, ", "))
		}
		cl, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		if len(args) == 0 {
			if *asJSON {
				return c.printJSON(s.Agent)
			}
			now, can := "The bot starts no AI agent by itself.", []string{}
			for _, h := range s.Agent.Can {
				can = append(can, h.ID)
				if h.ID == s.Agent.Wakes {
					now = "The bot starts " + h.Name + " when something needs judgement, and once a day for a report."
				}
			}
			c.say("%s", now)
			if len(can) > 0 {
				c.say("To change it: wagyubot agent %s", strings.Join(append(can, "off"), "|"))
			} else {
				c.say("It found none that it can start: claude, codex or opencode.")
			}
			return nil
		}
		id := args[0]
		if id == "off" {
			id = ""
		}
		ctx, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		if err := cl.SetHarness(ctx, id); err != nil {
			return err
		}
		if id == "" {
			c.say("The bot starts no AI agent by itself.")
			return nil
		}
		name := id
		for _, h := range s.Agent.Can {
			if h.ID == id {
				name = h.Name
			}
		}
		c.say("The bot now starts %s when something needs judgement, and once a day for a report. Each run uses your account there.", name)
		return nil
	}
}

// oneByte reads single bytes, so that a buffer never holds what a later read, such
// as that of a password, should get.
type oneByte struct{ r io.Reader }

func (o oneByte) Read(p []byte) (int, error) { return o.r.Read(p[:min(len(p), 1)]) }
