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
