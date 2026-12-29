package drain

import (
	"strings"
	"testing"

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
