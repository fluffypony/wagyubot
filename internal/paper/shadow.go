package paper

import (
	"math"

	"github.com/fluffypony/wagyubot/internal/core"
)

// A Shadow compares a real account with the simulation. Every HXMR order that the real
// account places or changes goes to a paper copy of it at the same time. So each
// version of an order is one paired trial: what did it fill for real, and what would
// the simulation have filled?
//
// The comparison only tells. It does not change what the paper accounts assume: in
// replays of a month, even knowing the true queue did not make the ladder pick
// distances that earned more in both halves.

const (
	// half is how long, in ms, until a fill counts half as much.
	half = 7 * 24 * 3_600_000
	// enough is how many orders with a fill, for real or in the simulation, there must
	// be before anybody is told.
	enough = 20
)

// Tally is what the comparison has counted, older days less. It is saved.
type Tally struct {
	Real   float64 `json:"real"`   // USD that the real orders filled
	Sim    float64 `json:"sim"`    // and their copies
	Orders float64 `json:"orders"` // orders that either of the two filled
	At     int64   `json:"at"`     // when it was last faded
}

func (t *Tally) fade(now int64) {
	if t.At != 0 && now > t.At {
		f := math.Exp2(-float64(now-t.At) / half)
		t.Real *= f
		t.Sim *= f
		t.Orders *= f
	}
	t.At = max(t.At, now)
}

// Share is the part of the fills that the simulation expected which the real orders
// got. It is not ok before there is enough to go on.
func (t Tally) Share(now int64) (share float64, orders int, ok bool) {
	t.fade(now)
	orders = int(math.Round(t.Orders))
	if orders < enough || t.Sim <= 0 {
		return 0, orders, false
	}
	return t.Real / t.Sim, orders, true
}

// trial is one version of a real order, and its copy.
type trial struct {
	px float64
	// resting is set once the exchange has said that the real order is there. Until
	// then, what the copy fills waits in held: a refused order is no trial.
	resting bool
	held    float64
	counted bool  // it is in Tally.Orders
	end     int64 // exchange time at which the real order was gone, 0 while it is there
	oid     int64 // of the real order, once the exchange has answered
	// A change takes time to arrive, and what fills until then is of the order before
	// it: before is that trial, and from is when the copy has the change.
	before *trial
	from   int64
}

// Shadow holds the paper copies of one real account's orders.
type Shadow struct {
	Tally  Tally
	sim    *Account
	trials map[string]*trial // by order ID
}

// NewShadow goes on from an earlier tally.
func NewShadow(t Tally) *Shadow {
	a := New(1e12, core.Fees{}, 0)
	// The copy is never refused for lack of balance or of actions, because what counts is
	// whether the real order was.
	a.Bal.HXMR, a.used = 1e12, -(1 << 60)
	return &Shadow{Tally: t, sim: a, trials: map[string]*trial{}}
}

// Delays sets how long an order travels and how late we learn of a trade, as for
// every paper account.
func (s *Shadow) Delays(latency, seen int64) { s.sim.Latency, s.sim.Seen = latency, seen }

// Submit sees what the real account was told to do, at the same time.
func (s *Shadow) Submit(now int64, acts []core.Action) {
	for _, act := range acts {
		o := act.Place
		if act.Modify != nil {
			o = act.Modify
		}
		switch {
		case act.Cancel != "":
		case o.Coin != core.HXMR || o.Tif != core.PostOnly:
			continue
		default:
			t := &trial{px: o.Px}
			if b := s.trials[o.Cloid]; b != nil && act.Modify != nil {
				b.before = nil // one change at a time
				t.before, t.from = b, now+s.sim.Latency
			}
			s.trials[o.Cloid] = t
			c := *o
			// The copy may have filled already. Then the changed order is new to it.
			if act = (core.Action{Place: &c}); s.sim.find(c.Cloid) != nil {
				act = core.Action{Modify: &c}
			}
		}
		s.sim.Submit(now, []core.Action{act})
	}
}

// Forget drops the copies, when nobody knows what became of the real orders.
func (s *Shadow) Forget() {
	clear(s.trials)
	s.sim.orders = nil
}

// Handle shows one event to the copies, after the real account has seen it. out is
// what happened to the real account with it, and open is what it has open now.
func (s *Shadow) Handle(now int64, ev core.Event, out []core.Event, open []core.Order) {
	if a, ok := ev.(core.AnswerEvent); ok {
		for _, r := range a.Orders {
			if t := s.trials[r.Cloid]; t != nil && r.Oid != 0 {
				t.oid = r.Oid
			}
		}
	}
	for _, r := range s.sim.Handle(now, ev) {
		f, ok := r.(core.FillEvent)
		if !ok {
			continue
		}
		t := s.trials[f.Fill.Cloid]
		if t != nil && t.before != nil && f.Fill.Time-s.sim.Seen < t.from {
			t = t.before
		}
		switch {
		case t == nil:
		case t.resting:
			s.count(now, t)
			s.Tally.Sim += f.Fill.Px * f.Fill.Sz
		default:
			t.held += f.Fill.Px * f.Fill.Sz
		}
	}
	filled := map[string]int64{} // when the real account filled an order, by its ID
	for _, r := range out {
		f, ok := r.(core.FillEvent)
		if !ok {
			continue
		}
		if t := s.trials[f.Fill.Cloid]; t != nil {
			// The exchange gives a changed order a new number, so the old one tells.
			if b := t.before; b != nil && b.oid != 0 && f.Fill.Oid == b.oid {
				t = b
			}
			s.rests(now, t)
			s.count(now, t)
			s.Tally.Real += f.Fill.Px * f.Fill.Sz
			filled[f.Fill.Cloid] = f.Fill.Time
		}
	}
	there := map[string]bool{}
	for _, o := range open {
		if t := s.trials[o.Cloid]; t != nil && !o.Refused {
			there[o.Cloid] = true
			if !o.Busy && core.SamePx(o.Px, t.px) {
				s.rests(now, t)
			}
		}
	}
	for id, t := range s.trials {
		// A change that never rested leaves the order before it, which was there until now.
		if !there[id] && !t.resting && t.before != nil {
			t = t.before
			s.trials[id] = t
		}
		switch {
		case there[id]:
		case !t.resting: // refused, or taken down before it rested
			s.drop(id)
		case t.end == 0:
			// The trade that took the real order may still be on its way to the copy. No
			// later one may fill it, nor what the order was about to become.
			if t.end = filled[id]; t.end == 0 {
				t.end = now - s.sim.Seen
			}
			for o := s.sim.find(id); o != nil; o = o.next {
				o.last = t.end
			}
		case now-t.end > s.sim.Seen+late:
			s.drop(id)
		}
	}
}

// drop ends the copy of one order.
func (s *Shadow) drop(id string) {
	delete(s.trials, id)
	if o := s.sim.find(id); o != nil {
		s.sim.drop(o)
	}
}

// rests books what the copy filled before the real order was known to be there.
func (s *Shadow) rests(now int64, t *trial) {
	if t.resting {
		return
	}
	t.resting = true
	if t.held > 0 {
		s.count(now, t)
		s.Tally.Sim += t.held
	}
}

func (s *Shadow) count(now int64, t *trial) {
	s.Tally.fade(now)
	if !t.counted {
		t.counted = true
		s.Tally.Orders++
	}
}
