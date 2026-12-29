package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/client"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
)

// secret reads a key that must not show on the screen. Tests replace it.
var secret = func(c *cli, ctx context.Context, question string) (string, error) {
	fd := int(os.Stdin.Fd())
	before, err := term.GetState(fd)
	if err != nil {
		return "", errors.New("the key can only be typed at a terminal")
	}
	fmt.Fprint(c.out, question+" ")
	// Ctrl+C must not leave the terminal without its echo.
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupted)
	type answer struct {
		b   []byte
		err error
	}
	got := make(chan answer, 1)
	go func() {
		b, err := term.ReadPassword(fd)
		got <- answer{b, err}
	}()
	defer c.line()
	select {
	case a := <-got:
		return strings.TrimSpace(string(a.b)), a.err
	case <-interrupted:
	case <-ctx.Done():
	}
	_ = term.Restore(fd, before)
	return "", context.Canceled
}

const apiPage = "https://app.hyperliquid.xyz/API"

// liveCmd is the three steps of the dashboard for a person at a terminal.
func (c *cli) liveCmd(*flag.FlagSet) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		if !c.term {
			return ask("going live needs a person at a terminal. Run wagyubot live there, or use the dashboard")
		}
		cl, s, err := c.connect(ctx)
		if err != nil {
			return err
		}
		if s.Mode == bot.Live {
			c.say("The bot trades with real money already, on %s.", short(s.Money.Account))
			if err := c.yes(ctx, "Give it a new key?"); err != nil {
				return err
			}
			if err := c.key(ctx, cl, s.Money.Account); err != nil {
				return err
			}
			c.line("The bot has the new key.")
			return nil
		}

		c.line(c.bold("Step 1 of 3: the account"))
		c.say("Use an account at Hyperliquid that is only for the bot. It needs USDC and no open orders.")
		var k *bot.Check
		for tries := 0; k == nil; tries++ {
			addr, err := c.input(ctx, "Its address (0x…):")
			if err != nil {
				return err
			}
			within, stop := context.WithTimeout(ctx, answerIn)
			k, err = cl.CheckAccount(within, addr)
			stop()
			var refused *client.Refused
			if errors.As(err, &refused) && tries < 2 {
				c.say("%s", sentence(refused.Text))
				continue
			}
			if err != nil {
				return err
			}
		}
		c.row("USDC", usd(k.USDC))
		c.row("HXMR", fmt.Sprintf("%.3f (%s)", k.HXMR, usd(k.HXMRUSD)))
		for _, b := range k.Blocks {
			c.say("%s", c.bad(core.Plain(b, 400)))
		}
		if len(k.Blocks) > 0 {
			return errors.New("the bot cannot trade on this account yet. Solve that, then run wagyubot live again")
		}
		for _, n := range k.Notes {
			c.say("%s", core.Plain(n, 400))
		}

		c.line()
		c.line(c.bold("Step 2 of 3: the key"))
		if k.Key != "" {
			c.say("The bot has a key for this account already, named %s.", core.Plain(k.Key, 60))
		} else if err := c.key(ctx, cl, k.Address); err != nil {
			return err
		}

		c.line()
		c.line(c.bold("Step 3 of 3: the budget"))
		return c.budget(ctx, cl, s.Controls, k)
	}
}

// key gives the bot an API wallet key.
func (c *cli) key(ctx context.Context, cl *client.Client, account string) error {
	c.say("Make an API wallet at %s: give it a name, choose Generate, approve it, and copy its private key.", apiPage)
	c.say("With that key the bot can trade. It cannot withdraw. Never type the key of the account itself.")
	for tries := 0; ; tries++ {
		k, err := secret(c, ctx, "Private key of the API wallet (it does not show):")
		if err != nil {
			return err
		}
		within, stop := context.WithTimeout(ctx, answerIn)
		err = cl.UseKey(within, account, k)
		stop()
		var refused *client.Refused
		if errors.As(err, &refused) && tries < 2 {
			c.say("%s", sentence(refused.Text))
			continue
		}
		return err
	}
}

func (c *cli) budget(ctx context.Context, cl *client.Client, now engine.Controls, k *bot.Check) error {
	have := k.USDC + k.HXMRUSD
	most := math.Min(math.Floor(have), engine.MaxBudget)
	suggested := math.Min(now.Budget, most)
	x := now
	a, err := c.input(ctx, fmt.Sprintf("Budget in dollars, %s to %s [%.0f]:", usd(engine.MinBudget), usd(most), suggested))
	if err != nil {
		return err
	}
	if x.Budget = suggested; a != "" {
		x.Budget, err = dollars(a)
	}
	if err != nil || !(x.Budget >= engine.MinBudget && x.Budget <= most) {
		return fmt.Errorf("the budget must be from %s to %s", usd(engine.MinBudget), usd(most))
	}
	a, err = c.input(ctx, fmt.Sprintf("Risk: calm, steady or bold [%s]:", now.Risk))
	if err != nil {
		return err
	}
	if a != "" {
		x.Risk = strings.ToLower(a)
	}
	if !slices.Contains(engine.RiskLevels, x.Risk) {
		return errors.New("the risk must be calm, steady or bold")
	}

	c.line()
	c.means(x, k.HXMRUSD)
	c.line()
	c.line("Before you start:")
	inHXMR := fmt.Sprintf("Up to %s of it sits in HXMR, a claim on Wagyu.", usd(x.Params().Cap*x.Budget))
	if k.HXMRUSD >= x.Params().Cap*x.Budget+1 {
		inHXMR = fmt.Sprintf("%s of it sits in HXMR now, a claim on Wagyu. That is more than the bot buys up to.", usd(k.HXMRUSD))
	}
	facts := []string{
		fmt.Sprintf("On the first day the bot uses %s: a quarter of the budget, but at least %s.", usd(math.Max(x.Budget/4, math.Min(x.Budget, engine.MinBudget))), usd(engine.MinBudget)),
		fmt.Sprintf("The most you can lose is the whole balance of this account, %s.", usd(have)),
		inHXMR,
		"The bot runs on this computer. Keep it on, awake and online: while it sleeps or is offline, nobody looks after what the bot holds.",
		"Hyperliquid's fees are paid from the profit.",
		"Live trading is new, so start small.",
	}
	if x.Calls {
		facts = append(facts, "Calls for Monero are on: the bot may ask you to sell some of your Monero.")
	}
	for _, fact := range facts {
		c.wrapped("  ", fact)
	}
	c.line()
	a, err = c.input(ctx, "Type the budget again to start with real money:")
	if err != nil {
		return err
	}
	if n, err := dollars(a); err != nil || n != x.Budget {
		return errors.New("that is not the same number, so nothing was started")
	}
	within, stop := context.WithTimeout(ctx, answerIn)
	defer stop()
	// The settings may have changed while the questions were answered.
	s, err := cl.State(within)
	if err != nil {
		return err
	}
	if x.Risk != s.Controls.Risk {
		// Still paper money here, so no second yes is needed.
		set := s.Controls
		set.Risk = x.Risk
		if _, err := cl.Set(within, set, false); err != nil {
			return err
		}
	}
	if err := cl.GoLive(within, x.Budget); err != nil {
		return err
	}
	c.line()
	c.say("%s", c.bold("The bot now trades with real money."))
	c.say("wagyubot status shows how it goes. wagyubot stop takes the orders down at any time.")
	return nil
}

func dollars(s string) (float64, error) {
	return strconv.ParseFloat(strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(s), "$"), ",", ""), 64)
}

func (c *cli) paperCmd(f *flag.FlagSet) func(context.Context, []string) error {
	sure := f.Bool("yes", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		cl, _, err := c.connect(ctx)
		if err != nil {
			return err
		}
		paper := func(confirm bool) error {
			within, stop := context.WithTimeout(ctx, time.Minute) // the bot takes its orders down first
			defer stop()
			return cl.GoPaper(within, confirm)
		}
		err = paper(false)
		var refused *client.Refused
		if errors.As(err, &refused) && refused.Confirm != "" {
			c.say("%s", sentence(refused.Text))
			if err := c.agree(ctx, *sure, "Go back to play money and leave the account as it is?", "this leaves the account as it is"); err != nil {
				return err
			}
			err = paper(true)
		}
		if err != nil {
			return err
		}
		c.say("Back to play money. The bot has deleted its key. You can remove the API wallet at %s.", apiPage)
		return nil
	}
}
