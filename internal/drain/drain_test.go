package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/internal/wagyu"
	"rsc.io/qr"
)

const (
	pepe   = "0x6982508145454Ce325dDbE47a25d4ec3d2311933"
	usdcIn = "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"
)

// flush is an order of 8 million PEPE, worth $30 in the false Wagyu.
var flush = Request{Chain: wagyu.Ethereum, Address: pepe, Amount: "8000000"}

type rig struct {
	t     *testing.T
	w     *fakewagyu.Server
	path  string
	db    *store.Store
	s     *Service
	ms    atomic.Int64
	mu    sync.Mutex
	live  string
	notes []string
	mine  string // the proven account
	k     *hl.Key
	bridged
}

func newRig(t *testing.T, coins ...fakewagyu.Coin) *rig {
	t.Helper()
	r := &rig{t: t, w: fakewagyu.New(coins...), path: filepath.Join(t.TempDir(), "wagyubot.db")}
	r.ms.Store(time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC).UnixMilli())
	r.bridge()
	r.w.Clock(func() time.Time { return time.UnixMilli(r.ms.Load()) })
	r.start()
	t.Cleanup(func() { r.stop(); r.db.Close(); r.w.Close() })
	r.prove()
	return r
}

func (r *rig) start() {
	r.t.Helper()
	db, err := store.Open(r.path)
	r.must(err)
	s, err := New(Options{Wagyu: r.w.Client(), Store: db, Plain: plain, Now: r.ms.Load,
		Live: func() string { r.mu.Lock(); defer r.mu.Unlock(); return r.live },
		Note: func(_ context.Context, l store.Level, text string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if l == store.Urgent {
				text = "URGENT " + text
			}
			r.notes = append(r.notes, text)
		},
		Changed:  func(context.Context) {},
		Exchange: r.exchange(), Holds: r.holds, Call: r.asked, Stand: r.stand, Resume: r.resume, MustSell: r.why, Moved: r.money})
	r.must(err)
	r.db, r.s = db, s
}

// restart stops the program and starts it again. The proof of the account is gone.
func (r *rig) restart() {
	r.t.Helper()
	r.stop()
	r.db.Close()
	r.start()
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) prove() {
	r.t.Helper()
	r.k = key(r.t)
	k := r.k
	text, err := r.s.Challenge(k.Address())
	r.must(err)
	r.must(r.s.Prove(k.SignPersonal(text)))
	r.mine = k.Address()
}

// after lets time pass and then follows the orders.
func (r *rig) after(d time.Duration) {
	r.ms.Add(d.Milliseconds())
	r.s.follow(ctx)
}

// newest is what the page shows of the newest order.
func (r *rig) newest() Shown {
	r.t.Helper()
	v := r.s.View()
	if len(v.Orders) == 0 {
		r.t.Fatal("no order")
	}
	return v.Orders[0]
}

func (r *rig) order() Shown {
	r.t.Helper()
	v, err := r.s.Order(ctx, flush)
	r.must(err)
	return v.Orders[0]
}

// noted takes the lines that the journal got since the last call.
func (r *rig) noted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.notes
	r.notes = nil
	return n
}

// see changes the order at Wagyu and lets the bot read it.
func (r *rig) see(change func(*wagyu.Order)) Shown {
	r.t.Helper()
	r.w.See(change)
	r.after(followEvery)
	return r.newest()
}

func kind(kind string) func(*wagyu.Order) {
	return func(o *wagyu.Order) { o.State = wagyu.State{Kind: kind} }
}

func text(s Shown) string { return s.Title + " | " + strings.Join(s.Text, " | ") }

func (r *rig) expect(s Shown, state string, parts ...string) {
	r.t.Helper()
	all := text(s)
	if s.State != state {
		r.t.Fatalf("state %s, want %s: %s", s.State, state, all)
	}
	for _, p := range parts {
		if !strings.Contains(all, p) {
			r.t.Fatalf("%q lacks %q", all, p)
		}
	}
}

// The whole way of one order: a quote, the order, the address, the stages and the USDC.
func TestFromACoinToUSDC(t *testing.T) {
	r := newRig(t)
	e, err := r.s.Quote(ctx, flush)
	r.must(err)
	if e.USD != "30.00" || e.USDC != "27.64" || e.Cost != "2.36" || e.Percent != "7.9" || !e.Dear || e.Refuse != "" || e.Account != r.mine ||
		e.Amount != "8,000,000" || e.Time != "Swaps like this usually take about 2 minutes." {
		t.Fatalf("%+v", e)
	}

	// The record of what is asked for is on the disk before Wagyu hears of it.
	other, err := sql.Open("sqlite", r.path)
	r.must(err)
	defer other.Close()
	var before string
	r.w.Before(func(what string) {
		if what == fakewagyu.Create {
			_ = other.QueryRow(`SELECT data FROM orders`).Scan(&before)
		}
	})
	o := r.order()
	var was record
	r.must(json.Unmarshal([]byte(before), &was))
	if was.State != asking || was.Swap.To != r.mine || was.Swap.Amount != "8000000000000000000000000" || was.Swap.FromToken != pepe {
		t.Fatalf("on the disk before the request: %s", before)
	}
	made := r.w.Newest()
	if made.ToAddress != r.mine || r.w.Count(fakewagyu.Create) != 1 || r.w.Count(fakewagyu.Read) != 1 {
		t.Fatal("not read back", made.ToAddress, r.w.Count(fakewagyu.Read))
	}
	r.expect(o, awaitingDeposit, "Send the coins")
	d := o.Deposit
	if d == nil || d.Address != made.DepositAddress || d.Amount != "8000000" || d.Contract != pepe || d.Chain != "Ethereum" || d.Left != 45*60 ||
		d.Ends != r.ms.Load()+time.Hour.Milliseconds() || d.Size < 21 || d.QR == "" || len(d.Rules) != 3 || d.Rules[0] != "Send only PEPE on Ethereum. Anything else can be lost." {
		t.Fatalf("%+v", d)
	}
	if !r.s.View().Busy || !o.Open || o.Expected != "27.64" || o.OrderID != made.OrderID {
		t.Fatalf("%+v", o)
	}
	if _, err := r.s.Order(ctx, flush); err == nil || !strings.Contains(err.Error(), "unfinished") || r.w.Count(fakewagyu.Create) != 1 {
		t.Fatal("a second order", err)
	}
	if m := r.s.Summary(); m.State != awaitingDeposit || !m.Open || m.Needs {
		t.Fatalf("%+v", m)
	}
	// Nothing is read more often than every 30 seconds.
	r.after(followEvery - time.Second)
	if r.w.Count(fakewagyu.Read) != 1 {
		t.Fatal("read too soon")
	}

	o = r.see(func(o *wagyu.Order) {
		o.State, o.DepositSeen, o.Confirmations, o.Required = wagyu.State{Kind: processing, Stage: "confirming"}, true, "3", "12"
	})
	r.expect(o, processing, "Wagyu has your deposit", "Wagyu waits for Ethereum to confirm the deposit: 3 of 12.")
	if o.Deposit != nil {
		t.Fatal("the address stays while the money moves")
	}
	for stage, want := range map[string]string{"processing": "working on the swap", "routing": "route", "trading": "for USDC", "sending": "to your account", "refunding": "deposit back"} {
		r.expect(r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: processing, Stage: stage} }), processing, want)
	}
	r.expect(r.see(func(o *wagyu.Order) {
		var s wagyu.State
		r.must(json.Unmarshal([]byte(`{"kind":"processing","stage":"processing","notice":{"kind":"checking"}}`), &s))
		o.State = s
	}), processing, "Wagyu is checking the deposit.")
	if n := r.noted(); n != nil {
		t.Fatal("the journal hears of the stages:", n)
	}

	o = r.see(func(o *wagyu.Order) { o.State, o.Output = wagyu.State{Kind: completed}, "2751000000" })
	r.expect(o, completed, "Done: 27.51 USDC arrived", "About 27.64 USDC was expected.", "It is on your Hyperliquid account "+short(r.mine))
	if o.Arrived != "27.51" || o.Open || r.s.View().Busy {
		t.Fatalf("%+v", o)
	}
	if n := r.noted(); len(n) != 1 || n[0] != "The money of a swap of PEPE arrived: 27.51 USDC on your account, about 27.64 expected." {
		t.Fatal(n)
	}
	reads := r.w.Count(fakewagyu.Read)
	r.after(24 * time.Hour)
	r.restart()
	r.after(time.Hour)
	if r.w.Count(fakewagyu.Read) != reads || r.noted() != nil {
		t.Fatal("a finished order is followed on")
	}
}

// The live account takes the place of a proof, and the budget stays.
func TestTheLiveAccount(t *testing.T) {
	r := newRig(t)
	proven := r.mine
	r.mu.Lock()
	r.live = "0x00000000000000000000000000000000000000A1"
	r.mu.Unlock()
	if v := r.s.View(); v.Account != "0x00000000000000000000000000000000000000a1" || !v.Live {
		t.Fatal(v.Account, v.Live)
	}
	r.order()
	if to := r.w.Newest().ToAddress; to == proven || to != "0x00000000000000000000000000000000000000a1" {
		t.Fatal(to)
	}
	o := r.see(func(o *wagyu.Order) { o.State, o.Output = wagyu.State{Kind: completed}, "2751000000" })
	r.expect(o, completed, "The bot counts it as money that you put in, not as profit.", "The budget does not change by itself.")
	if n := r.noted(); len(n) != 1 || !strings.HasSuffix(n[0], "The budget did not change.") {
		t.Fatal(n)
	}
}

func TestNoAccount(t *testing.T) {
	r := newRig(t)
	r.restart() // the proof does not outlast the program
	if v := r.s.View(); v.Account != "" || v.Live {
		t.Fatal(v.Account)
	}
	for _, err := range []error{
		func() error { _, err := r.s.Quote(ctx, flush); return err }(),
		func() error { _, err := r.s.Order(ctx, flush); return err }(),
	} {
		if err == nil || !strings.Contains(err.Error(), "which account is yours") {
			t.Fatal(err)
		}
	}
	if r.w.Count(fakewagyu.Quote) != 0 || r.w.Count(fakewagyu.Create) != 0 {
		t.Fatal("asked without an account")
	}
	r.prove()
	r.s.Choose("0x00000000000000000000000000000000000000a1")
	if r.s.View().Account != "" {
		t.Fatal("the proof of another account stays")
	}
}

func TestTooLittleArrives(t *testing.T) {
	r := newRig(t)
	r.order()
	short := func(kind, minimum, arrived string) func(*wagyu.Order) {
		return func(o *wagyu.Order) {
			var s wagyu.State
			r.must(json.Unmarshal([]byte(`{"kind":"awaiting_deposit","notice":{"kind":"`+kind+`","minimumDepositAmount":"`+minimum+`"}}`), &s))
			o.State, o.Arrived, o.DepositSeen = s, arrived, true
		}
	}
	o := r.see(short("below_expected", "", "3000000000000000000000000"))
	r.expect(o, awaitingDeposit, "Part of the deposit arrived", "Wagyu has seen 3,000,000 PEPE of 8,000,000 PEPE.", "Send the rest, 5,000,000 PEPE,")
	if o.Deposit == nil || o.Deposit.Amount != "5000000" {
		t.Fatalf("%+v", o.Deposit)
	}
	if m := r.s.Summary(); !m.Needs {
		t.Fatal("nobody is told to send the rest")
	}
	r.after(followEvery)
	if n := r.noted(); len(n) != 1 || n[0] != "Wagyu has only part of the deposit of a swap of PEPE. The dashboard says what to send." {
		t.Fatal(n)
	}
	o = r.see(short("below_minimum", "7500000000000000000000000", "3000000000000000000000000"))
	r.expect(o, awaitingDeposit, "under Wagyu's minimum", "needs at least 7,500,000 PEPE", "Send the rest, 4,500,000 PEPE,")

	// Late: the address is gone, and the order still counts, because money is in it.
	r.noted()
	r.after(46 * time.Minute)
	o = r.newest()
	r.expect(o, awaitingDeposit, "too late to send the rest")
	if o.Deposit != nil || !o.Support || !r.s.View().Busy {
		t.Fatalf("%+v", o)
	}
}

// Fifteen minutes before the deadline the address goes away. The old order is followed on,
// and a new one may be made.
func TestNearTheDeadline(t *testing.T) {
	r := newRig(t)
	first := r.order()
	r.after(45*time.Minute - time.Second)
	if o := r.newest(); o.Deposit == nil || o.Deposit.Left != 1 {
		t.Fatalf("%+v", o.Deposit)
	}
	if !r.s.View().Busy {
		t.Fatal("not busy")
	}
	r.ms.Add(1000)
	o := r.newest()
	r.expect(o, awaitingDeposit, "Start again for a new address", "A deposit that arrives after the deadline needs Wagyu support.")
	if o.Deposit != nil || r.s.View().Busy {
		t.Fatalf("%+v", o)
	}
	b, _ := json.Marshal(r.s.View())
	if strings.Contains(string(b), r.w.Newest().DepositAddress) {
		t.Fatal("the address is still in the view")
	}
	r.order()
	reads := r.w.Count(fakewagyu.Read)
	r.after(followEvery)
	if r.w.Count(fakewagyu.Read) != reads+2 || r.s.View().Orders[1].ID != first.ID {
		t.Fatal("the old order is not followed", r.w.Count(fakewagyu.Read)-reads)
	}
}

// A deposit that Wagyu has seen but not told more about: do not send again.
func TestSeenAndNotYetMoving(t *testing.T) {
	r := newRig(t)
	r.order()
	o := r.see(func(o *wagyu.Order) { o.DepositSeen = true })
	r.expect(o, awaitingDeposit, "Wagyu sees your deposit", "Do not send again.")
	if o.Deposit != nil {
		t.Fatal("the address stays")
	}
}

func TestARefundAddress(t *testing.T) {
	r := newRig(t)
	o := r.order()
	if _, err := r.s.Refund(ctx, o.ID, r.mine); err == nil {
		t.Fatal("given before it was asked for")
	}
	o = r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: actionRequired, Action: "refund_address"} })
	r.expect(o, actionRequired, "Wagyu needs an address for the refund", "Give an address of your own on Ethereum", "only once")
	if o.Refund != "Ethereum" || o.Deposit != nil || !r.s.Summary().Needs {
		t.Fatalf("%+v", o)
	}
	if n := r.noted(); len(n) != 1 || n[0] != "URGENT A swap of PEPE needs you. Open it on the dashboard." {
		t.Fatal(n)
	}
	// The chain of a refund can be another one than the chain of the coin.
	o = r.see(func(o *wagyu.Order) {
		r.must(json.Unmarshal([]byte(`{"refundRecovery":{"chainId":1151111081099710}}`), o))
	})
	if o.Refund != "Solana" {
		t.Fatal(o.Refund)
	}
	for _, bad := range []string{"", r.mine, "not an address", "0x12"} {
		if _, err := r.s.Refund(ctx, o.ID, bad); err == nil || !strings.Contains(err.Error(), "not an address on Solana") {
			t.Fatal(bad, err)
		}
	}
	if len(r.w.Returns()) != 0 {
		t.Fatal(r.w.Returns())
	}
	const back = "EKpQGSJtjMFqKZ9KQanSqYXRcF8fBopzLHYxdM65zcjm"
	v, err := r.s.Refund(ctx, o.ID, " "+back+" ")
	r.must(err)
	if !slices.Equal(r.w.Returns(), []string{back}) {
		t.Fatal(r.w.Returns())
	}
	r.expect(v.Orders[0], paused, "Wagyu is preparing a refund", "You do not have to do anything.")
	o = r.see(func(o *wagyu.Order) {
		r.must(json.Unmarshal([]byte(`{"refund":{"toAddress":"`+back+`"}}`), o))
		o.State = wagyu.State{Kind: refunded}
	})
	r.expect(o, refunded, "Wagyu sent the deposit back", "Nothing arrived on your account.", "It went to "+back+".")
	if n := r.noted(); len(n) != 1 || n[0] != "Wagyu sent the deposit of a swap of PEPE back. Nothing arrived on your account." {
		t.Fatal(n)
	}
}

func TestWhatOnlySupportCanDo(t *testing.T) {
	r := newRig(t)
	r.order()
	o := r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: actionRequired, Action: "payout_address"} })
	r.expect(o, actionRequired, "Wagyu cannot pay your account", short(r.mine), "order number")
	if o.Refund != "" || !o.Support || o.OrderID == "" {
		t.Fatalf("%+v", o)
	}
	o = r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: actionRequired, Action: "coinflip"} })
	r.expect(o, actionRequired, "This program does not offer what Wagyu asks for.")
	o = r.see(func(o *wagyu.Order) {
		o.State = wagyu.State{Kind: paused, Reason: "below_minimum", Minimum: "9000000000000000000000000"}
		o.Arrived = "8000000000000000000000000"
	})
	r.expect(o, paused, "under Wagyu's minimum", "Send 1,000,000 PEPE more")
	if o.Deposit == nil || o.Deposit.Amount != "1000000" {
		t.Fatalf("%+v", o.Deposit)
	}
	o = r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: paused, Reason: "below_minimum"} })
	r.expect(o, paused, "Wagyu holds it and waits.", "order number")
	o = r.see(kind("something_new"))
	r.expect(o, unknown, "a state that this program does not know")
	if !r.s.View().Busy {
		t.Fatal("an unknown state is taken for the end")
	}

	r.w.Fail(fakewagyu.Read, fakewagyu.Fault{Status: 409, Code: "conflict", Message: "For your security, this order can now only be viewed or changed by our support team."})
	r.noted()
	r.after(followEvery)
	o = r.newest()
	r.expect(o, locked, "Only Wagyu support can help", "Wagyu says: For your security", "order number")
	if o.OrderID == "" || !o.Support || r.s.View().Busy {
		t.Fatalf("%+v", o)
	}
	if n := r.noted(); len(n) != 1 || !strings.HasPrefix(n[0], "URGENT Wagyu locked a swap of PEPE.") {
		t.Fatal(n)
	}
}

// After expired or failed an order is read every 10 minutes for 7 days: Wagyu can still
// finish or refund it.
func TestExpiredAndFailed(t *testing.T) {
	for _, state := range []string{expired, failed} {
		r := newRig(t)
		r.order()
		o := r.see(kind(state))
		r.expect(o, state, "order number")
		if r.s.View().Busy || !o.Support {
			t.Fatal(state)
		}
		reads := r.w.Count(fakewagyu.Read)
		r.after(followLate - time.Second)
		if r.w.Count(fakewagyu.Read) != reads {
			t.Fatal("too often")
		}
		r.after(time.Second)
		if r.w.Count(fakewagyu.Read) != reads+1 {
			t.Fatal("not every 10 minutes")
		}
		r.restart()
		r.after(followFor - time.Hour)
		if r.w.Count(fakewagyu.Read) != reads+2 {
			t.Fatal("forgotten too soon")
		}
		r.noted()
		r.w.See(func(o *wagyu.Order) { o.State, o.Output = wagyu.State{Kind: completed}, "100000000" })
		r.after(followLate)
		r.expect(r.newest(), completed, "Done: 1 USDC arrived")
		if len(r.noted()) != 1 {
			t.Fatal("the journal")
		}
		r.w.See(kind(state))

		r2 := newRig(t)
		r2.order()
		r2.see(kind(state))
		reads = r2.w.Count(fakewagyu.Read)
		r2.after(followFor)
		if r2.w.Count(fakewagyu.Read) != reads {
			t.Fatal("still read after 7 days")
		}
	}
}

func TestWagyuDoesNotAnswer(t *testing.T) {
	r := newRig(t)
	r.order()
	r.w.Fail(fakewagyu.Read, fakewagyu.Fault{Status: 500, Code: "unavailable", Message: "Down."})
	r.after(followEvery)
	v := r.s.View()
	if !v.Down || v.Orders[0].State != awaitingDeposit || !slices.Contains(v.Orders[0].Text, noAnswer) || v.Orders[0].Deposit == nil {
		t.Fatalf("%+v", v.Orders[0])
	}
	r.w.Mend(fakewagyu.Read)
	r.after(followEvery)
	if v := r.s.View(); v.Down || slices.Contains(v.Orders[0].Text, noAnswer) {
		t.Fatalf("%+v", v.Orders[0])
	}

	// Wagyu asks the bot to wait.
	r.w.Fail(fakewagyu.Read, fakewagyu.Fault{Status: 429, Code: "rate_limited", Message: "Too many.", Retry: 120})
	r.after(followEvery)
	reads := r.w.Count(fakewagyu.Read)
	r.w.Mend(fakewagyu.Read)
	r.after(119 * time.Second)
	if r.w.Count(fakewagyu.Read) != reads {
		t.Fatal("asked before Wagyu said")
	}
	r.after(time.Second)
	if r.w.Count(fakewagyu.Read) != reads+1 {
		t.Fatal("never asked again")
	}
}

// A new order is asked for once. When nothing comes back that the bot can use, no address
// was shown, so no money can have moved, and the person can start again.
func TestWhenTheOrderIsNotMade(t *testing.T) {
	for _, c := range []struct {
		fault fakewagyu.Fault
		state string
		says  string
	}{
		{fakewagyu.Fault{Drop: true}, lost, "No address was shown"},
		{fakewagyu.Fault{Status: 500, Code: "internal_error"}, lost, "You can start again."},
		{fakewagyu.Fault{Status: 504, Code: "unavailable"}, lost, "No address was shown"},
		{fakewagyu.Fault{Status: 400, Code: "invalid_request", Message: "Invalid request."}, refused, "Wagyu says: Invalid request."},
		{fakewagyu.Fault{Status: 409, Code: "paused", Message: "Swaps are paused."}, refused, "Nothing was sent."},
		{fakewagyu.Fault{Status: 429, Code: "rate_limited", Retry: 60}, refused, "too many requests"},
	} {
		r := newRig(t)
		r.w.Fail(fakewagyu.Create, c.fault)
		o := r.order()
		r.expect(o, c.state, c.says)
		if o.Deposit != nil || r.w.Count(fakewagyu.Create) != 1 || r.s.View().Busy {
			t.Fatalf("%+v: asked %d times", c.fault, r.w.Count(fakewagyu.Create))
		}
		r.restart()
		r.after(time.Hour)
		if r.w.Count(fakewagyu.Create) != 1 || r.w.Count(fakewagyu.Read) != 0 {
			t.Fatal("asked again by itself")
		}
		r.w.Mend(fakewagyu.Create)
		r.prove()
		r.expect(r.order(), awaitingDeposit, "Send the coins")
	}
}

// Every field that decides where money goes is read back and compared. One that differs
// means that nobody is shown an address.
func TestAnOrderThatIsNotAsAsked(t *testing.T) {
	const somebody = "0x00000000000000000000000000000000000000bb"
	for name, c := range map[string]struct {
		change func(*wagyu.Order)
		what   string
	}{
		"destination":    {func(o *wagyu.Order) { o.ToAddress = somebody }, "the account that the USDC goes to"},
		"chain":          {func(o *wagyu.Order) { o.FromChain = wagyu.Base }, "the chain of the coin"},
		"deposit chain":  {func(o *wagyu.Order) { o.DepositChain = wagyu.Base }, "the chain of the coin"},
		"to chain":       {func(o *wagyu.Order) { o.ToChain = wagyu.Ethereum }, "the chain that the USDC goes to"},
		"token":          {func(o *wagyu.Order) { o.FromToken = usdcIn }, "the coin"},
		"deposit token":  {func(o *wagyu.Order) { o.DepositToken = usdcIn }, "the coin"},
		"to token":       {func(o *wagyu.Order) { o.ToToken = usdcIn }, "what arrives"},
		"decimals":       {func(o *wagyu.Order) { o.Decimals = 9 }, "the decimals of the coin"},
		"amount":         {func(o *wagyu.Order) { o.FromAmount = "1" }, "the amount"},
		"deposit amount": {func(o *wagyu.Order) { o.DepositAmount = "9000000000000000000000000" }, "the amount"},
		"address":        {func(o *wagyu.Order) { o.DepositAddress = somebody }, "the address to send to"},
		"no address":     {func(o *wagyu.Order) { o.DepositAddress = "" }, "the address to send to"},
		"payee": {func(o *wagyu.Order) {
			_ = json.Unmarshal([]byte(`{"payees":[{"address":"`+somebody+`"}]}`), o)
		}, "who is paid"},
		"past deadline": {func(o *wagyu.Order) { o.ExpiresAt = "2026-12-29T09:59:59Z" }, "the deadline"},
		"no deadline":   {func(o *wagyu.Order) { o.ExpiresAt = "" }, "the deadline"},
	} {
		r := newRig(t)
		r.w.Change(c.change)
		o := r.order()
		r.expect(o, wrong, "Do not send anything", c.what, "Send nothing to it.")
		b, _ := json.Marshal(r.s.View())
		if o.Deposit != nil || strings.Contains(string(b), r.w.Newest().DepositAddress) && r.w.Newest().DepositAddress != "" && name != "address" {
			t.Fatalf("%s: the address is shown: %s", name, b)
		}
		if n := r.noted(); len(n) != 1 || !strings.HasPrefix(n[0], "URGENT Send nothing") {
			t.Fatal(name, n)
		}
		reads := r.w.Count(fakewagyu.Read)
		r.after(time.Hour)
		if r.w.Count(fakewagyu.Read) != reads || r.s.View().Busy {
			t.Fatal(name, "followed on, or in the way")
		}
		if len(r.s.View().Orders) != 1 {
			t.Fatal(name, "the record is gone")
		}
	}
}

// The same when it changes after the address was shown.
func TestAnOrderThatChangesLater(t *testing.T) {
	r := newRig(t)
	r.order()
	o := r.see(func(o *wagyu.Order) { o.ToAddress = "0x00000000000000000000000000000000000000bb" })
	r.expect(o, wrong, "Do not send anything", "If you already sent coins, write to Wagyu support")
	if o.Deposit != nil {
		t.Fatal("the address stays")
	}
}

func TestRestarts(t *testing.T) {
	r := newRig(t)
	// The program dies between the order and the read back.
	r.w.Fail(fakewagyu.Read, fakewagyu.Fault{Status: 503, Code: "unavailable"})
	o := r.order()
	r.expect(o, checking, "Checking the order", noAnswer)
	if o.Deposit != nil || !r.s.View().Busy {
		t.Fatalf("%+v", o)
	}
	b, _ := json.Marshal(r.s.View())
	if strings.Contains(string(b), r.w.Newest().DepositAddress) {
		t.Fatal("an address that was not read back is shown")
	}
	r.restart()
	r.w.Mend(fakewagyu.Read)
	r.after(time.Second)
	o = r.newest()
	r.expect(o, awaitingDeposit, "Send the coins")
	if o.Deposit == nil || o.Account != r.mine {
		t.Fatalf("%+v", o)
	}
	// And in the middle of the swap.
	r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: processing, Stage: "trading"} })
	r.restart()
	r.expect(r.newest(), processing, "trading the coins")
	r.see(func(o *wagyu.Order) { o.State, o.Output = wagyu.State{Kind: completed}, "2700000000" })
	r.restart()
	r.after(time.Hour)
	if n := r.noted(); len(n) != 1 {
		t.Fatal("told", n)
	}
}

// A record that says "asking" after a start means that the program ended in the middle of
// the request. No address was shown.
func TestEndedWhileAsking(t *testing.T) {
	r := newRig(t)
	dir := t.TempDir()
	r.w.Before(func(what string) {
		if what != fakewagyu.Create {
			return
		}
		other, err := sql.Open("sqlite", r.path)
		if err != nil {
			panic(err)
		}
		defer other.Close()
		if _, err := other.Exec(`VACUUM INTO ?`, filepath.Join(dir, "then.db")); err != nil {
			panic(err)
		}
	})
	r.order()
	r.db.Close()
	r.path = filepath.Join(dir, "then.db") // the disk as it was at the moment of the request
	r.start()
	r.expect(r.newest(), lost, "No address was shown")
	if r.s.View().Busy {
		t.Fatal("busy for ever")
	}
}

// Two clicks make one order.
func TestASecondClick(t *testing.T) {
	r := newRig(t)
	var once sync.Once
	held, release := make(chan struct{}), make(chan struct{})
	r.w.Before(func(what string) {
		if what == fakewagyu.Create {
			once.Do(func() { close(held) })
			<-release
		}
	})
	done := make(chan error)
	go func() { _, err := r.s.Order(ctx, flush); done <- err }()
	<-held
	if v := r.s.View(); !v.Busy || v.Orders[0].State != asking {
		t.Fatalf("%+v", v.Orders)
	}
	second := make(chan error, 1)
	go func() { _, err := r.s.Order(ctx, flush); second <- err }()
	select {
	case err := <-second:
		if err == nil || !strings.Contains(err.Error(), "being made") {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the second click waits, to make an order of its own")
	}
	close(release)
	r.must(<-done)
	if _, err := r.s.Order(ctx, flush); err == nil || r.w.Count(fakewagyu.Create) != 1 {
		t.Fatal(err, r.w.Count(fakewagyu.Create))
	}
}

// A page that is closed does not stop the request halfway.
func TestAClosedPage(t *testing.T) {
	r := newRig(t)
	c, cancel := context.WithCancel(ctx)
	r.w.Before(func(what string) {
		if what == fakewagyu.Create {
			cancel()
			time.Sleep(50 * time.Millisecond)
		}
	})
	_, err := r.s.Order(c, flush)
	r.must(err)
	r.expect(r.newest(), awaitingDeposit)
}

func TestAFullDisk(t *testing.T) {
	r := newRig(t)
	other, err := sql.Open("sqlite", r.path)
	r.must(err)
	defer other.Close()
	other.SetMaxOpenConns(1)
	lock := func() {
		if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
			panic(err)
		}
	}
	unlock := func() {
		_, err := other.Exec("ROLLBACK")
		r.must(err)
	}
	lock()
	if _, err := r.s.Order(ctx, flush); err == nil || !strings.Contains(err.Error(), "cannot write to its disk") || r.w.Count(fakewagyu.Create) != 0 {
		t.Fatal(err, r.w.Count(fakewagyu.Create))
	}
	unlock()

	// The disk fills while Wagyu makes the order.
	r.w.Before(func(what string) {
		if what == fakewagyu.Create {
			lock()
		}
	})
	o := r.order()
	unlock()
	r.expect(o, lost, "could not write the order to its disk", "No address was shown")
	b, _ := json.Marshal(r.s.View())
	if o.Deposit != nil || strings.Contains(string(b), r.w.Newest().DepositAddress) {
		t.Fatal("an address that the disk does not have:", string(b))
	}

	// And between the order and the read back.
	r.w.Before(func(what string) {
		if what == fakewagyu.Read {
			lock()
		}
	})
	o = r.order()
	r.expect(o, checking)
	if o.Deposit != nil {
		t.Fatal("an address that the disk does not have")
	}
	unlock()
	r.w.Before(nil)
	r.after(followEvery)
	r.expect(r.newest(), awaitingDeposit)
}

func TestWhatNoOrderIsMadeFor(t *testing.T) {
	const free, tiny = "0x5555555555555555555555555555555555555555", "0x6666666666666666666666666666666666666666"
	r := newRig(t,
		fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Ethereum, Address: free, Symbol: "MOG", Name: "Mog", Decimals: 18}},
		fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Ethereum, Address: tiny, Symbol: "DUST", Name: "Dust", Decimals: 0}, Price: 0.5},
	)
	for _, c := range []struct {
		q    Request
		says string
	}{
		{Request{wagyu.Ethereum, pepe, "5000000"}, "worth about $18.75. Wagyu takes a deposit only when it is worth $20 or more."},
		{Request{wagyu.Ethereum, free, "100"}, "Wagyu gives no price for this coin"},
	} {
		e, err := r.s.Quote(ctx, c.q)
		r.must(err)
		if !strings.Contains(e.Refuse, c.says) {
			t.Fatal(e.Refuse)
		}
		if _, err := r.s.Order(ctx, c.q); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Fatal(err)
		}
	}
	for q, says := range map[Request]string{
		{wagyu.Ethereum, tiny, "100.5"}:                  "at most 0 decimals",
		{wagyu.Ethereum, usdcIn, "25.1234567"}:           "at most 6 decimals",
		{wagyu.Ethereum, usdcIn, "25,5"}:                 "digits only",
		{wagyu.Ethereum, usdcIn, "0.000000"}:             "above zero",
		{wagyu.Ethereum, usdcIn, "-25"}:                  "digits only",
		{wagyu.Ethereum, usdcIn, "2e9"}:                  "digits only",
		{wagyu.Ethereum, pepe, strings.Repeat("9", 100)}: "too large",
	} {
		if _, err := r.s.Order(ctx, q); err == nil || !strings.Contains(err.Error(), says) {
			t.Error(q.Amount, err)
		}
	}
	if r.w.Count(fakewagyu.Create) != 0 || len(r.s.View().Orders) != 0 {
		t.Fatal("an order was made")
	}
	// A whole number of a coin without decimals, and one that costs little.
	e, err := r.s.Quote(ctx, Request{wagyu.Ethereum, tiny, "1000"})
	r.must(err)
	if e.Amount != "1,000" || e.swap.Amount != "1000" || e.Time != "Wagyu has no figure for how long this takes." {
		t.Fatalf("%+v", e)
	}
	e, err = r.s.Quote(ctx, Request{wagyu.Ethereum, usdcIn, "100"})
	r.must(err)
	if e.Dear || e.swap.Amount != "100000000" || e.Percent != "0.4" {
		t.Fatalf("%+v", e)
	}
	r.w.Fail(fakewagyu.Quote, fakewagyu.Fault{Status: 400, Code: "no_route", Message: "No route is currently available."})
	if _, err := r.s.Quote(ctx, flush); err == nil || err.Error() != "Wagyu has no route for this coin right now" {
		t.Fatal(err)
	}
}

// The session that owns an order is in the database and in requests to Wagyu, and nowhere
// that somebody reads. The address to send to is only where something can be sent.
func TestTheSessionStaysInTheFile(t *testing.T) {
	r := newRig(t)
	r.order()
	var seen []string
	look := func() {
		b, _ := json.Marshal([]any{r.s.View(), r.s.Summary()})
		r.mu.Lock()
		defer r.mu.Unlock()
		seen = append(seen, string(b), strings.Join(r.notes, " "))
	}
	look()
	r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: actionRequired, Action: "refund_address"} })
	look()
	r.w.Fail(fakewagyu.Read, fakewagyu.Fault{Status: 409, Code: "conflict", Message: "Locked: " + r.w.Sessions()[0]})
	r.after(followEvery)
	look()
	for _, s := range seen {
		if strings.Contains(s, r.w.Sessions()[0]) {
			t.Fatal(s)
		}
	}
	for _, n := range r.notes {
		if strings.Contains(n, "ord_") || strings.Contains(n, "0x") {
			t.Fatal(n)
		}
	}
	l, err := r.db.Orders(ctx)
	r.must(err)
	if !strings.Contains(string(l[0].Data), r.w.Sessions()[0]) {
		t.Fatal("the session is not kept")
	}
}

// The picture holds the modules of a QR code of the address, and nothing else.
func TestTheCodeOfAnAddress(t *testing.T) {
	const address = "0x52908400098527886E0F7030069857D2E4169EE7"
	path, size := code(address)
	want, err := qr.Encode(address, qr.M)
	if err != nil || size != want.Size {
		t.Fatal(err, size)
	}
	drawn := map[[2]int]bool{}
	for _, square := range strings.Split(strings.TrimPrefix(path, "M"), "M") {
		var x, y int
		if _, err := fmt.Sscanf(square, "%d %dh1v1h-1z", &x, &y); err != nil {
			t.Fatal(square, err)
		}
		drawn[[2]int{x, y}] = true
	}
	for y := range size {
		for x := range size {
			if drawn[[2]int{x, y}] != want.Black(x, y) {
				t.Fatal("the module", x, y)
			}
		}
	}
}

// Decimals from 0 to 24: an amount of a meme coin does not fit in 64 bits, and a float
// would change its last digits.
func TestAmounts(t *testing.T) {
	for _, c := range []struct {
		text     string
		decimals int
		atomic   string
		back     string
	}{
		{"1", 0, "1", "1"},
		{"18446744073709551617", 0, "18446744073709551617", "18446744073709551617"},
		{"25.000001", 6, "25000001", "25.000001"},
		{"0.000000001", 9, "1", "0.000000001"},
		{"1330200193.839658405199872001", 18, "1330200193839658405199872001", "1330200193.839658405199872001"},
		{".5", 18, "500000000000000000", "0.5"},
		{"007.50", 24, "7500000000000000000000000", "7.5"},
		{" 12. ", 6, "12000000", "12"},
		{"1.500000000000000000000000", 24, "1500000000000000000000000", "1.5"},
		{"1.10", 1, "11", "1.1"},
	} {
		n, err := parseAmount(c.text, c.decimals)
		if err != nil || n.String() != c.atomic || wholes(c.atomic, c.decimals) != c.back {
			t.Errorf("%+v: %v %v %v", c, n, err, wholes(c.atomic, c.decimals))
		}
	}
	for _, bad := range []string{"", ".", "1.2.3", "1,5", "+1", "0x10", "١", "1 000", "0", "Inf", "NaN"} {
		if n, err := parseAmount(bad, 18); err == nil {
			t.Error(bad, n)
		}
	}
	if grouped("1234567.891234") != "1,234,567.891234" || grouped("123") != "123" || grouped("1234") != "1,234" {
		t.Error(grouped("1234567.891234"))
	}
	if usdc("2764999999") != "27.64" || usdc("0") != "0" || usdc("100000000000") != "1,000" || usdc("x") != "" {
		t.Error(usdc("2764999999"), usdc("100000000000"))
	}
	if remaining("10", "3") != "7" || remaining("10", "10") != "" || remaining("10", "12") != "" || remaining("", "1") != "" {
		t.Error("remaining")
	}
}
