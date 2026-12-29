// The drain of the demo is the bot's own, in front of a Wagyu that moves no money, so
// that the pages show the texts and the states that the bot really gives them. No wallet
// is needed: the demo signs for its own account.
package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

type swaps struct {
	*drain.Service
	wagyu *fakewagyu.Server
	db    *store.Store
	key   *hl.Key // the account of a wallet that the demo has in place of yours
	x     *fakehl.Exchange
	typed any          // what the wallet was last given to sign
	text  string       // what waits to be signed
	shift atomic.Int64 // how far the clock is from the real one, to make orders of earlier days
}

// What a coin of the list costs in the demo; the others cost a cent. All of it is made up.
var costs = map[string]float64{"ETH": 1557.59, "SOL": 71.2, "BNB": 512.4, "USDC": 0.9996, "USDT": 0.9991}

// A coin that is not on the list, with a name that nobody should believe.
var stranger = fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Ethereum, Address: "0x1111111111111111111111111111111111111111",
	Symbol: "PEPE", Name: "Pepe <b>the real one</b> \u202egnp.exe " + strings.Repeat("very ", 40), Decimals: 9}, Price: 0.00001}

// openSwaps gives a world its drain, with a database of its own at path.
func openSwaps(w *world, path string) (*swaps, error) {
	d := &swaps{wagyu: fakewagyu.New(stranger)}
	now := func() time.Time { return time.Now().Add(time.Duration(d.shift.Load())) }
	d.wagyu.Clock(now)
	var err error
	if d.key, err = hl.ParseKey(demoKey); err != nil {
		return nil, err
	}
	if d.db, err = store.Open(filepath.Clean(path)); err != nil {
		return nil, err
	}
	o := drain.Options{Wagyu: d.wagyu.Client(), Store: d.db, Plain: bot.Plain,
		Now: func() int64 { return now().UnixMilli() },
		Live: func() string {
			if w.mode == bot.Live {
				return account
			}
			return ""
		},
		Note: func(_ context.Context, level store.Level, text string) error {
			w.note(now().UnixMilli(), level, "bot", "swap", text)
			return nil
		},
		Changed: func(context.Context) {}, Least: engine.MinBudget}
	d.bridge(w, &o)
	if d.Service, err = drain.New(o); err != nil {
		return nil, err
	}
	for _, c := range d.View().Coins {
		price, ok := costs[c.Symbol]
		if !ok {
			price = 0.01
		}
		d.wagyu.Add(fakewagyu.Coin{Token: wagyu.Token{ChainID: c.Chain, Address: c.Address, Symbol: c.Symbol, Name: c.Name, Decimals: c.Decimals}, Price: price})
	}
	return d, nil
}

func (d *swaps) close() {
	d.wagyu.Close()
	d.x.Close()
	_ = d.db.Close()
}

// challenge is the text to sign, always for the demo's own account.
func (d *swaps) challenge() (map[string]string, error) {
	text, err := d.Challenge(d.key.Address())
	d.text = text
	return map[string]string{"text": text}, err
}

// prove takes any signature of the right form, since the demo cannot know your wallet.
func (d *swaps) prove(signature string) (drain.View, error) {
	if len(strings.TrimPrefix(signature, "0x")) != 130 {
		return drain.View{}, errors.New("the bot cannot check this wallet's signature; use an ordinary account of a wallet, not a smart wallet")
	}
	if err := d.Prove(d.key.SignPersonal(d.text)); err != nil {
		return drain.View{}, err
	}
	return d.View(), nil
}

// seed makes the orders that a scene begins with, by asking for them as a person does.
func (d *swaps) seed(scene string) error {
	var made []func(o *wagyu.Order) // how each order stands, the oldest first
	stand := func(kind string) func(o *wagyu.Order) {
		return func(o *wagyu.Order) { o.State = wagyu.State{Kind: kind} }
	}
	done := func(o *wagyu.Order) { o.State, o.Output = wagyu.State{Kind: "completed"}, "2731000000" }
	switch scene {
	case "swap":
		made = []func(*wagyu.Order){done, stand("refunded"), stand("awaiting_deposit")}
	case "swapping":
		made = []func(*wagyu.Order){func(o *wagyu.Order) {
			o.State = wagyu.State{Kind: "processing", Stage: "confirming"}
			o.DepositSeen, o.Confirmations, o.Required = true, "3", "12"
		}}
	case "swapneeds":
		made = []func(*wagyu.Order){func(o *wagyu.Order) { o.State = wagyu.State{Kind: "action_required", Action: "refund_address"} }}
	case "swapdone":
		made = []func(*wagyu.Order){done}
	case "drain":
	default:
		return d.seedBridge(scene)
	}
	if _, err := d.challenge(); err != nil {
		return err
	}
	if _, err := d.prove(strings.Repeat("0", 130)); err != nil {
		return err
	}
	coins := []drain.Request{
		{Chain: wagyu.Ethereum, Address: "0x95aD61b0a150d79219dCF64E1E6Cc01f0B64C4cE", Amount: "12000000"},
		{Chain: wagyu.Solana, Address: "DezXAZ8z7PnrnRJjz3wXBoRgixCa6xjnB7YaB1pPB263", Amount: "21000000"},
		{Chain: wagyu.Ethereum, Address: "0x6982508145454Ce325dDbE47a25d4ec3d2311933", Amount: "8000000"},
	}
	for i, how := range made {
		d.shift.Store(-int64(len(made)-1-i) * int64(26*time.Hour))
		d.wagyu.Change(how)
		q := coins[len(coins)-len(made)+i]
		e, err := d.Quote(context.Background(), q)
		if err != nil {
			return err
		}
		q.SeenAccount, q.SeenOut = e.Account, e.Out
		if _, err := d.Order(context.Background(), q); err != nil {
			return err
		}
	}
	d.shift.Store(0)
	d.wagyu.Change(nil)
	return nil
}
