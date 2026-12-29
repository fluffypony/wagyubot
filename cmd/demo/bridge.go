// Monero out and in, in the demo: a false exchange holds the HXMR, and the demo signs for
// its own account in place of your wallet.
package main

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/strategy"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// A Monero address for the demo: the donation address of the Monero project.
const demoMonero = "888tNkZrPN6JsEgekjMnABU4TBzc2Dt29EPAvkRxbANsAnjyPbb3iQ1YBRk1UXcdRsiKc9dhwMVgN5S9cQUiyoogDavup3H"

// called is the call that stands in the scenes about calls.
const calledXMR = 1.4

// bridge gives the drain of a world what it needs to take Monero out and in.
func (d *swaps) bridge(w *world, o *drain.Options) {
	d.x = fakehl.New(1)
	if w.mode == bot.Live {
		d.x.AddUser(account, "0x0000000000000000000000000000000000000001", 500)
		d.x.See(account, func(a *fakehl.Account) { a.HXMR = w.hxmr })
	}
	o.Exchange = hl.NewClient(d.x.URL)
	o.Holds = func() drain.Holdings {
		h := drain.Holdings{Worth: w.price(time.Now().UnixMilli()) * 1.004, Hedge: strategy.HedgeCost(core.BaseFees)}
		if w.mode == bot.Live {
			d.x.See(account, func(a *fakehl.Account) { h.HXMR = a.HXMR })
		}
		return h
	}
	o.Call = func() float64 {
		if strings.HasPrefix(w.scene, "call") && w.mode == bot.Live && !d.Coming() {
			return calledXMR
		}
		return 0
	}
	o.BridgeTakes = func() float64 { return 0.005 }
	o.Stands = func(context.Context, string, float64) error { return nil }
	o.Stand = func(ctx context.Context) error {
		w.out.Store(true)
		select {
		case <-ctx.Done():
		case <-time.After(1500 * time.Millisecond): // as long as it takes to take orders down
		}
		return ctx.Err()
	}
	o.Resume = func(context.Context) { w.out.Store(false) }
	o.MustSell = func(context.Context) string { return "" }
	o.Moved = func(context.Context, bool) {}
}

// message is what the wallet is to sign, and remembers it.
func (d *swaps) message(id int64, chainID uint64) (any, error) {
	typed, err := d.Message(id, chainID)
	if err != nil {
		return nil, err
	}
	d.typed = typed
	return typed, nil
}

// sign takes any signature of the right form and signs for the demo's account.
func (d *swaps) sign(id int64, signature string) (drain.View, error) {
	m, ok := d.typed.(map[string]any)
	if !ok || len(strings.TrimPrefix(signature, "0x")) != 130 {
		return drain.View{}, errors.New("this wallet signs in a way that Hyperliquid cannot check; use an ordinary wallet")
	}
	x := m["message"].(map[string]any)
	chain := m["domain"].(map[string]any)["chainId"].(uint64)
	a := hl.NewSpotSend(chain, x["destination"].(string), x["token"].(string), x["amount"].(string), x["time"].(uint64))
	sig, err := a.Sign(d.key)
	if err != nil {
		return drain.View{}, err
	}
	raw := sig.R[2:] + sig.S[2:] + map[int]string{27: "1b", 28: "1c"}[sig.V]
	return d.Sign(id, "0x"+raw)
}

// seedBridge makes the order that a scene about Monero begins with.
func (d *swaps) seedBridge(scene string) error {
	ctx := context.Background()
	stand := func(kind string) func(*wagyu.Order) {
		return func(o *wagyu.Order) { o.State = wagyu.State{Kind: kind} }
	}
	switch scene {
	case "outsign", "outdone":
		q := drain.OutRequest{Amount: "0.25", Address: demoMonero}
		e, err := d.QuoteOut(ctx, q)
		if err != nil {
			return err
		}
		q.SeenAccount, q.SeenOut = e.Account, e.Out
		if _, err := d.Out(ctx, q); err != nil {
			return err
		}
		if err := d.await("signing"); err != nil || scene == "outsign" {
			return err
		}
		id := d.View().Orders[0].ID
		if _, err := d.message(id, 42161); err != nil {
			return err
		}
		if _, err := d.sign(id, strings.Repeat("0", 130)); err != nil {
			return err
		}
		if err := d.await("awaiting_deposit"); err != nil {
			return err
		}
		d.wagyu.See(func(o *wagyu.Order) {
			o.State, o.TxOut = wagyu.State{Kind: "completed"}, "5f0c2e9b7a4d1c8e3f6a9b2d4c7e1f8a0b3d5c6e9f2a4b7c1d8e0f3a6b9c2d5e"
		})
		return d.read("completed")
	case "callwait", "calldone":
		if _, err := d.In(ctx, drain.InRequest{Amount: "1.2", Address: demoMonero}); err != nil {
			return err
		}
		if scene == "calldone" {
			d.wagyu.See(func(o *wagyu.Order) { o.State, o.Output = wagyu.State{Kind: "completed"}, "1200000000000" })
			return d.read("completed")
		}
		d.wagyu.See(stand("awaiting_deposit"))
	}
	return nil
}

// await waits for the newest order to come to a state.
func (d *swaps) await(state string) error {
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if v := d.View(); len(v.Orders) > 0 && v.Orders[0].State == state {
			return nil
		}
	}
	return errors.New("the order never came to " + state)
}

// read lets the drain read what Wagyu says now.
func (d *swaps) read(state string) error {
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	go d.Run(ctx)
	// The follower reads an order every 30 seconds, by its own clock.
	d.shift.Add(int64(time.Minute))
	err := d.await(state)
	d.shift.Add(-int64(time.Minute))
	return err
}

// takingOut says that the newest order is a withdrawal whose HXMR has not left, so the
// bot places nothing.
func (w *world) takingOut() bool {
	if w.swaps == nil {
		return false
	}
	d := w.swaps.Summary()
	return d != nil && d.Kind == wagyu.Withdraw && slices.Contains([]string{"stilling", "asking", "checking", "signing", "sending"}, d.State)
}

// theCalls is what the state says about calls in the demo.
func (w *world) theCalls(ms int64, xmr, premium, usual float64) bot.Calls {
	c := bot.Calls{Since: w.since, Missing: []string{}}
	if strings.HasPrefix(w.scene, "call") {
		c.Made, c.Followed, c.XMR, c.Earned, c.Arrival = 14, 11, 9.4, 22.17, 9.8
		if w.controls.Calls && w.scene == "call" && (w.swaps == nil || !w.swaps.Coming()) {
			c.Now = &bot.CallNow{Text: "HXMR trades far above Monero and the bot has little or none to sell.", XMR: calledXMR, USD: calledXMR * xmr,
				Premium: math.Round(premium*10) / 10, Usual: math.Round(usual*10) / 10, Since: ms - 4*minute, Until: ms + 26*minute}
		}
		return c
	}
	if !w.controls.Calls {
		c.Missing = append(c.Missing, "Calls are off. Only you can turn them on.")
	}
	c.Missing = append(c.Missing, "The paper account has followed 0 of the 5 calls that it must follow first.")
	if w.mode != bot.Live {
		c.Missing = append(c.Missing, "The bot trades on paper. It calls only for an account with real money.")
	}
	return c
}
