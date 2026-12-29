package drain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// asksFor is what the page asks the person to send, or "".
func asksFor(s Shown) string {
	if s.Deposit == nil {
		return ""
	}
	return s.Deposit.Amount
}

// Once Wagyu has said that money arrived, a later read that says less asks for nothing.
func TestAReadThatSaysLessThanArrived(t *testing.T) {
	const part = "3000000000000000000000000" // 3 million PEPE of 8 million
	nothing := func(o *wagyu.Order) {
		o.State, o.Arrived, o.DepositSeen = wagyu.State{Kind: awaitingDeposit}, "", false
	}
	for name, later := range map[string]func(r *rig) func(*wagyu.Order){
		"nothing arrived": func(*rig) func(*wagyu.Order) { return nothing },
		"less arrived": func(r *rig) func(*wagyu.Order) {
			return r.shortOf("below_expected", "", "1000000000000000000000000")
		},
		"less, and under a minimum": func(r *rig) func(*wagyu.Order) {
			return r.shortOf("below_minimum", "7500000000000000000000000", "1000000000000000000000000")
		},
		"less, parked": func(r *rig) func(*wagyu.Order) {
			return r.shortOf("", "7500000000000000000000000", "1000000000000000000000000")
		},
	} {
		r := newRig(t)
		r.order()
		if o := r.see(r.shortOf("below_expected", "", part)); asksFor(o) != "5000000" {
			t.Fatal(name, asksFor(o))
		}
		o := r.see(later(r))
		if o.Deposit != nil || !strings.Contains(text(o), "Wait. Do not send again.") {
			t.Errorf("%s: asks for %q: %s", name, asksFor(o), text(o))
		}
		// Also after the program was stopped and started.
		r.restart()
		if o = r.newest(); o.Deposit != nil {
			t.Errorf("%s, after a restart: asks for %q", name, asksFor(o))
		}
		// A read that says all that was seen again asks for the rest again.
		if o = r.see(r.shortOf("below_expected", "", part)); asksFor(o) != "5000000" {
			t.Errorf("%s, and back: asks for %q", name, asksFor(o))
		}
	}

	// Money that Wagyu saw without saying how much.
	r := newRig(t)
	r.order()
	r.see(kind(processing))
	o := r.see(nothing)
	if o.Deposit != nil || !strings.Contains(text(o), "Wait. Do not send again.") || r.s.Summary().State != seen {
		t.Errorf("after processing: asks for %q, %s: %s", asksFor(o), r.s.Summary().State, text(o))
	}

	// The same for Monero.
	r = newRig(t)
	r.fund(0, 1000)
	r.call = 1
	_, err := r.s.In(ctx, back)
	r.must(err)
	r.see(r.shortOf("below_minimum", "400000000000", "300000000000"))
	o = r.see(nothing)
	if o.Deposit != nil || !strings.Contains(text(o), "Wait. Do not send again.") {
		t.Errorf("monero: asks for %q: %s", asksFor(o), text(o))
	}
}

// What a person sends in all is never more than they chose. When Wagyu's minimum has risen
// above it, the page asks for nothing more and says why.
func TestAMinimumThatRoseAboveWhatWasChosen(t *testing.T) {
	const all, over = "8000000000000000000000000", "9000000000000000000000000" // PEPE: chosen, and now the least
	why := []string{"more than the 8,000,000 PEPE that you chose", "send nothing more", "Write to Wagyu support with the order number."}
	for _, kind := range []string{"below_minimum", ""} {
		r := newRig(t)
		r.order()
		o := r.see(r.shortOf(kind, over, all))
		if o.Deposit != nil || !o.Support {
			t.Errorf("%q: asks for %q, support %v: %s", kind, asksFor(o), o.Support, text(o))
			continue
		}
		r.expect(o, o.State, why...)
		// Also when only a part arrived: the rest would not be enough.
		o = r.see(r.shortOf(kind, over, all[:len(all)-1]))
		if o.Deposit != nil {
			t.Errorf("%q, a part: asks for %q", kind, asksFor(o))
		}
	}
	r := newRig(t)
	r.fund(0, 1000)
	r.call = 1
	_, err := r.s.In(ctx, back)
	r.must(err)
	for _, kind := range []string{"below_minimum", ""} {
		o := r.see(r.shortOf(kind, "700000000000", "500000000000"))
		if o.Deposit != nil || !o.Support {
			t.Errorf("monero %q: asks for %q, support %v: %s", kind, asksFor(o), o.Support, text(o))
			continue
		}
		r.expect(o, o.State, "needs at least 0.7 XMR", "more than the 0.5 XMR that you chose", "send nothing more")
	}
}

// An address that no wallet can own is never one to pay, and never one for a refund.
func TestAnAddressThatNoWalletCanOwn(t *testing.T) {
	const (
		bonk    = "DezXAZ8z7PnrnRJjz3wXBoRgixCa6xjnB7YaB1pPB263"
		tokens  = "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
		tokens2 = "TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb"
		thirty3 = "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz" // 33 bytes
	)
	evm := []string{native, "0x" + strings.Repeat("0", 39) + "1", "0x" + strings.Repeat("0", 36) + "ffff",
		"0x000000000000000000000000000000000000dEaD", "0xEeeeeEeeeEeEeeEeEeEeeEEEeeeeEeeeeeeeEEeE", pepe, strings.ToLower(pepe)}
	sol := []string{nativeSOL, tokens, tokens2, "ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL", bonk, thirty3}
	for chain, c := range map[int64]struct {
		coin string
		bad  []string
	}{wagyu.Ethereum: {pepe, evm}, wagyu.Solana: {bonk, sol}} {
		for _, bad := range c.bad {
			r := newRig(t)
			r.w.Change(func(o *wagyu.Order) { o.DepositAddress = bad })
			r.w.Answer(func(o map[string]any) { o["depositAddress"] = bad })
			q := Request{Chain: chain, Address: c.coin, Amount: "80000000"}
			v, err := r.s.Order(ctx, r.asSeen(q))
			r.must(err)
			if o := v.Orders[0]; o.Deposit != nil {
				t.Errorf("shown to pay: %s", bad)
			}
			if mistyped(chain, bad, c.coin) == "" {
				t.Errorf("taken for a refund: %s", bad)
			}
		}
	}
	// The first address above the reserved ones is one like any other.
	if what := mistyped(wagyu.Base, "0x"+strings.Repeat("0", 35)+"10000", pepe); what != "" {
		t.Error(what)
	}
}

// A refund on a chain that the program does not know: it cannot tell what an address there
// looks like, so it asks for none.
func TestARefundOnAChainThatIsNotKnown(t *testing.T) {
	r := newRig(t)
	r.order()
	o := r.see(func(o *wagyu.Order) {
		r.must(json.Unmarshal([]byte(`{"refundRecovery":{"chainId":137}}`), o))
		o.State = wagyu.State{Kind: actionRequired, Action: "refund_address"}
	})
	r.expect(o, actionRequired, "a chain that this program does not know", "Write to Wagyu support with the order number.")
	if o.Refund != "" || !o.Support {
		t.Errorf("asks for an address on %q, support %v", o.Refund, o.Support)
	}
	if _, err := r.s.Refund(ctx, o.ID, r.mine); err == nil || len(r.w.Returns()) != 0 {
		t.Error("an address was taken:", err, r.w.Returns())
	}
}

// The address for Monero goes away 15 minutes before the deadline, and what was sent just
// before that is still on its way: the deposit is open until Wagyu says how it ended.
func TestMoneroCanStillArriveAfterTheAddressIsGone(t *testing.T) {
	deposit := func() *rig {
		r := newRig(t)
		r.fund(0, 1000)
		r.call = 1
		_, err := r.s.In(ctx, back)
		r.must(err)
		r.after(45 * time.Minute)
		return r
	}
	open := func(r *rig) bool { m := r.s.Summary(); return r.s.Coming() && m.Open }
	r := deposit()
	o := r.newest()
	r.expect(o, awaitingDeposit, "Too late to send to this address", "once this order has ended")
	if o.Deposit != nil || r.s.View().Busy {
		t.Fatal("the person may still send:", text(o))
	}
	if !open(r) || r.s.Summary().State != tooLate {
		t.Fatalf("at minute 45: coming %v, %+v", r.s.Coming(), r.s.Summary())
	}
	r.see(kind(expired))
	if open(r) {
		t.Fatal("open after Wagyu said that it ran out of time")
	}

	// A Wagyu that does not answer holds nobody for ever.
	r = deposit()
	r.w.Fail(fakewagyu.Read, fakewagyu.Fault{Status: 503})
	r.after(29 * time.Minute) // a minute before 15 past the deadline
	if !open(r) {
		t.Fatal("not open a minute before the end of the wait")
	}
	r.after(time.Minute)
	if open(r) {
		t.Fatal("still open 15 minutes after the deadline")
	}

	// Nor does a state that the program does not know, as long as no money was seen.
	r = deposit()
	r.see(kind("on_hold"))
	r.after(28 * time.Minute)
	if !open(r) {
		t.Fatal("not open before the end of the wait, in an unknown state")
	}
	r.after(2 * time.Minute)
	if r.newest().State != unknown || open(r) || r.s.View().Busy {
		t.Fatal("still open 15 minutes after the deadline, in an unknown state:", text(r.newest()))
	}
	r.see(func(o *wagyu.Order) { kind("on_hold")(o); o.DepositSeen = true })
	if !open(r) {
		t.Fatal("not open although Wagyu has seen money")
	}

	// One that only Wagyu's support can see may hold what was sent.
	r = deposit()
	r.w.Fail(fakewagyu.Read, fakewagyu.Fault{Status: 409, Code: "conflict", Message: "support only"})
	r.after(followEvery)
	if r.newest().State != locked || !open(r) {
		t.Fatal(r.newest().State, r.s.Coming())
	}
}

// The order is on the disk before the bot is asked whether it still wants the Monero, and
// when it does not, Wagyu hears nothing.
func TestNoAddressIsAskedForWhenTheBotNoLongerWantsIt(t *testing.T) {
	r := newRig(t)
	r.fund(0, 1000)
	r.call = 1
	r.changed = errors.New("the call has changed, so the bot asked for no Monero")
	if _, err := r.s.In(ctx, back); !errors.Is(err, r.changed) {
		t.Fatal(err)
	}
	o := r.newest()
	r.expect(o, cancelled, "Ended before Wagyu was asked", "The call has changed", "no Monero can have moved")
	if r.w.Count(fakewagyu.Create) != 0 || r.s.Coming() || r.s.View().Busy || o.Deposit != nil {
		t.Fatal(r.w.Count(fakewagyu.Create), r.s.Coming(), text(o))
	}
}

// The page shows no address for Monero for an account that the bot no longer trades on.
func TestNoAddressForAnAccountThatTheBotLeft(t *testing.T) {
	r := newRig(t)
	r.fund(0, 1000)
	r.call = 1
	_, err := r.s.In(ctx, back)
	r.must(err)
	r.mu.Lock()
	r.live = ""
	r.mu.Unlock()
	o := r.newest()
	r.expect(o, awaitingDeposit, "Send no Monero", "no longer trades on the account", "do not send it again")
	if o.Deposit != nil {
		t.Fatalf("the address is shown: %+v", o.Deposit)
	}
}

// A deposit is worth $20 or more, and no less than the bridge takes now, so that what
// arrives can be sold again. The page is told the least before anybody types.
func TestTheLeastDeposit(t *testing.T) {
	r := newRig(t)
	r.fund(0, 1000) // HXMR is worth $300 here, so $20 is 0.0667
	r.call = 1
	refuse := func(amount, least string) {
		t.Helper()
		if _, err := r.s.In(ctx, InRequest{amount, sub}); err == nil || !strings.Contains(err.Error(), "at least "+least+" XMR") {
			t.Errorf("%s: %v", amount, err)
		}
	}
	refuse("0.005", "0.0667")
	refuse("0.0666", "0.0667")
	if v := r.s.View(); v.Least != 0.0667 {
		t.Error(v.Least)
	}
	r.takes = 0.2
	refuse("0.19", "0.2")
	if v := r.s.View(); v.Least != 0.2 {
		t.Error(v.Least)
	}
	if r.w.Count(fakewagyu.Create) != 0 {
		t.Fatal("an order was made")
	}
	_, err := r.s.In(ctx, InRequest{"0.2", sub})
	r.must(err)
}
