package bot

import (
	"bytes"
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/store"
)

// line stands between the bot and the HTTP side of the exchange. The market data goes
// on beside it.
type line struct {
	late  atomic.Int64 // each request waits this long, ns
	dead  atomic.Bool  // no request gets an answer
	full  atomic.Bool  // the exchange says that it hears too much from us
	asked atomic.Int64 // requests
	hang  atomic.Value // a request that contains this string waits until it is ""
}

func wire(t *testing.T, x *fakehl.Exchange) (*line, func(*Options)) {
	l := &line{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l.dead.Load() {
			// The body first, or the server does not notice that the caller gives up.
			_, _ = r.Body.Read(make([]byte, 1<<16))
			select {
			case <-r.Context().Done():
			case <-t.Context().Done():
			}
			return
		}
		time.Sleep(time.Duration(l.late.Load()))
		l.asked.Add(1)
		if body, err := io.ReadAll(r.Body); err == nil {
			r.Body = io.NopCloser(bytes.NewReader(body))
			for s := l.held(); s != "" && bytes.Contains(body, []byte(s)) && s == l.held(); time.Sleep(10 * time.Millisecond) {
				if t.Context().Err() != nil {
					return
				}
			}
		}
		if l.full.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		x.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	return l, func(o *Options) { o.API = s.URL }
}

func (l *line) held() string {
	s, _ := l.hang.Load().(string)
	return s
}

// sleeper is a bot that trades with real money on a still exchange.
func sleeper(t *testing.T, change ...func(*Options)) (*rig, *line) {
	x := exchange(t)
	x.SetStill(true)
	x.AddUser(wallet, "0xnobody", 1000)
	l, through := wire(t, x)
	r := run(t, x, t.TempDir(), append(change, through)...)
	r.live(1000)
	return r, l
}

// sleep runs the hook as the system does and says how long it took.
func (r *rig) sleep(long time.Duration) time.Duration {
	r.t.Helper()
	c, stop := context.WithTimeout(ctx, long)
	defer stop()
	start := time.Now()
	r.b.Sleep(c)
	took := time.Since(start)
	if took > long+200*time.Millisecond {
		r.t.Fatalf("the hook took %v of %v", took, long)
	}
	return took
}

// sent is how many requests to place or change orders the exchange has taken.
func (r *rig) sent() (n int) {
	r.x.See(wallet, func(*fakehl.Account) { n = r.x.Actions["order"] + r.x.Actions["batchModify"] })
	return n
}

// quoting lists the traders that have a quote.
func (r *rig) quoting() (names []string, all int) {
	r.must(r.b.do(ctx, func() error {
		all = len(r.b.e.Traders)
		for _, t := range r.b.e.Traders {
			for _, o := range t.Venue.Open() {
				if o.Tif == core.PostOnly && !o.Refused {
					names = append(names, t.Name)
					break
				}
			}
		}
		return nil
	}))
	return names, all
}

// lines are the journal entries about sleeping and waking.
func (r *rig) lines() (out []string) {
	j, err := r.b.Store().Journal(ctx, 0, store.Info, 100)
	r.must(err)
	for _, e := range j {
		if strings.Contains(e.Text, "computer") {
			out = append(out, string(e.Text))
		}
	}
	return out
}

// quiet checks for a while that nothing new reaches the exchange and nothing rests,
// whatever happens in the meantime.
func (r *rig) quiet(long time.Duration) {
	r.t.Helper()
	before := r.sent()
	answer := []byte(`{"Orders":[{"Cloid":"0x00","Status":"done"}]}`)
	for end := time.Now().Add(long); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		r.b.Put(feed.Raw{Src: "own.answer", Data: answer, Wire: 1})
		r.b.Put(feed.Raw{Src: "link", Data: []byte(`{"Feed":"hyperliquid","Up":true}`)})
		if n := r.resting(); n != 0 {
			r.t.Fatalf("%d orders rest while the computer sleeps", n)
		}
	}
	if n := r.sent(); n != before {
		r.t.Fatalf("%d new orders or changes while the computer sleeps", n-before)
	}
}

func TestSleepTakesTheOrdersDown(t *testing.T) {
	t.Parallel()
	r, _ := sleeper(t)
	perp := r.b.State().Money.Perp
	r.sleep(10 * time.Second)
	if n := r.resting(); n != 0 {
		t.Fatalf("the hook returned with %d orders at the exchange", n)
	}
	s := r.b.State()
	if s.Phase != Paused || !strings.Contains(s.Headline, "sleep") || len(s.Orders) != 0 || s.Unsure || r.kinds() != "rule:pause" {
		t.Fatalf("%+v", s)
	}
	if l := r.lines(); len(l) != 1 || !strings.Contains(l[0], "Hyperliquid shows none") {
		t.Fatalf("%q", l)
	}
	// The paper accounts stop too, so that they stay comparable.
	r.until("no paper quotes", func(*State) bool { n, _ := r.quoting(); return len(n) == 0 })
	r.quiet(2 * time.Second)
	if got := r.b.State().Money.Perp; got != perp {
		t.Fatalf("the hedge went from %v to %v", perp, got)
	}

	reads := func() (n int) {
		r.must(r.b.do(ctx, func() error { n = r.b.acc.Resyncs; return nil }))
		return n
	}
	before := reads()
	// The word comes before the bot has looked at the clock again.
	r.must(r.b.do(ctx, func() error { r.b.wall = r.b.wall.Add(-time.Hour); r.b.woke(); return nil }))
	if reads() <= before && !r.b.State().Unsure {
		t.Fatal("the account was not read again")
	}
	r.b.Woke() // Windows says it twice
	s = r.until("quotes again", func(s *State) bool { return trading(s) && r.resting() > 0 })
	if r.kinds() != "" || s.Unsure {
		t.Fatalf("%+v", s)
	}
	r.until("paper quotes again", func(*State) bool { n, all := r.quoting(); return len(n) >= all/2 })
	if l := r.lines(); len(l) != 2 || !strings.Contains(l[0]+l[1], "awake again. The bot reads the account") {
		t.Fatalf("%q", l)
	}

	// A second sleep right after the first, while the account is still being read.
	r.sleep(5 * time.Second)
	r.b.Woke()
	r.sleep(5 * time.Second) // as much as Linux gives
	if n := r.resting(); n != 0 {
		t.Fatalf("%d orders", n)
	}
	if l := r.lines(); strings.Count(strings.Join(l, "\n"), "Hyperliquid shows none") != 3 {
		t.Fatalf("%q", l)
	}
	r.quiet(time.Second)
	r.b.Woke()
	r.until("quotes after the third sleep", func(s *State) bool { return trading(s) && r.resting() > 0 })
}

// The books may say that nothing rests while something does, so the exchange is asked.
func TestSleepAsksTheExchange(t *testing.T) {
	t.Parallel()
	r, _ := sleeper(t)
	var mark string
	r.must(r.b.do(ctx, func() error { mark = engine.LiveMark(r.b.mem.Secret); return nil }))
	r.x.See(wallet, func(a *fakehl.Account) {
		a.Orders = append(a.Orders, &fakehl.Order{Oid: 1, Cloid: mark + "01620000000000000000ff00", Coin: core.HXMR, Side: core.Buy, Px: 100, Sz: 1, Orig: 1})
	})
	r.sleep(10 * time.Second)
	if n := r.resting(); n != 0 {
		t.Fatalf("%d orders", n)
	}
}

func TestSleepWithALateExchange(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	l.late.Store(int64(700 * time.Millisecond))
	if took := r.sleep(15 * time.Second); took < 1400*time.Millisecond {
		t.Fatalf("after %v nobody can have confirmed it", took)
	}
	if n := r.resting(); n != 0 {
		t.Fatalf("%d orders", n)
	}
	if l := r.lines(); len(l) != 1 || !strings.Contains(l[0], "Hyperliquid shows none") {
		t.Fatalf("%q", l)
	}
}

// An exchange that hears too much from us must not hear more: the account has to be read
// when the computer is awake again.
func TestSleepWithARefusingExchange(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	l.full.Store(true)
	before := l.asked.Load()
	r.sleep(6 * time.Second)
	if n := l.asked.Load() - before; n < 3 || n > 15 {
		t.Fatalf("%d requests in 6 seconds", n)
	}
	l.full.Store(false)
	r.b.Woke()
	r.until("quotes again", func(s *State) bool { return trading(s) && !s.Unsure && r.resting() == len(s.Orders) })
}

// Sleep comes while orders are on their way. They rest later than the hook began.
func TestSleepWithOrdersOnTheirWay(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	l.late.Store(int64(500 * time.Millisecond))
	// A stop takes all down and a start places new ones, which are then under way.
	r.must(r.b.Stop(ctx, false))
	r.until("no orders", func(*State) bool { return r.resting() == 0 })
	r.must(r.b.Start(ctx))
	r.until("an order on its way", func(*State) (yes bool) {
		r.must(r.b.do(ctx, func() error { yes = !r.b.wire.Settled(); return nil }))
		return yes && r.resting() == 0
	})
	r.sleep(15 * time.Second)
	if n := r.resting(); n != 0 {
		t.Fatalf("%d orders", n)
	}
	l.late.Store(0)
	r.quiet(time.Second)
}

// Answers get lost: the books cannot be trusted until the account has been read again.
func TestSleepWithLostAnswers(t *testing.T) {
	t.Parallel()
	r, _ := sleeper(t)
	r.x.SetChaos(fakehl.Chaos{Lose: 1})
	r.sleep(20 * time.Second)
	if n := r.resting(); n != 0 {
		t.Fatalf("%d orders", n)
	}
	r.x.SetChaos(fakehl.Chaos{})
	r.quiet(time.Second)
}

// On a Linux desktop the network is gone before the exchange can confirm anything. So
// that is no alarm, and only a fill that nobody saw is.
func TestSleepWithADeadExchange(t *testing.T) {
	t.Parallel()
	alerts := make(chan string, 10)
	r, l := sleeper(t, func(o *Options) { o.Alert = func(s string) { alerts <- s } })
	l.dead.Store(true)
	if took := r.sleep(2 * time.Second); took < 1500*time.Millisecond {
		t.Fatalf("it gave up after %v", took)
	}
	s := r.b.State()
	if s.Phase != Blind || !s.Unsure || !strings.Contains(s.Headline, "not confirmed") || r.resting() == 0 {
		t.Fatalf("%+v", s)
	}
	if j := r.lines(); len(j) != 1 || !strings.Contains(j[0], "may still rest") {
		t.Fatalf("%q", j)
	}
	l.dead.Store(false)
	r.b.Woke()
	r.until("only new orders", func(s *State) bool { return trading(s) && !s.Unsure && r.resting() == len(s.Orders) })
	r.until("word that nothing was filled", func(*State) bool { return strings.HasPrefix(r.lines()[0], "None of the bot's orders was filled") })
	if j := r.lines(); len(j) != 3 {
		t.Fatalf("%q", j)
	}
	if len(alerts) > 0 {
		t.Fatalf("an alarm about nothing: %q", <-alerts)
	}

	// Once more, and now somebody sells to the bot before it has looked.
	l.dead.Store(true)
	r.sleep(2 * time.Second)
	r.b.Woke()
	if !r.x.Hit(wallet, core.Buy) {
		t.Fatal("no buy order rested")
	}
	l.dead.Store(false)
	select {
	case s := <-alerts:
		if !strings.Contains(s, "were filled: it bought ") || strings.Contains(s, "bought 0.00") || !strings.Contains(s, "sold 0.00") {
			t.Fatal(s)
		}
	case <-time.After(40 * time.Second):
		t.Fatalf("no word about the fill: %q", r.lines())
	}
}

// hitOnTheWayDown runs the hook and lets somebody sell to the bot while its orders
// come down.
func (r *rig) hitOnTheWayDown(l *line, long time.Duration) {
	r.t.Helper()
	l.late.Store(int64(700 * time.Millisecond))
	back := make(chan struct{})
	go func() {
		defer close(back)
		c, stop := context.WithTimeout(ctx, long)
		defer stop()
		r.b.Sleep(c)
	}()
	r.until("the pause", func(*State) bool { return r.kinds() == "rule:pause" })
	if !r.x.Hit(wallet, core.Buy) {
		r.t.Fatal("no buy order rested")
	}
	<-back
	l.late.Store(0)
}

func (r *rig) holds() (hxmr, perp float64) {
	r.x.See(wallet, func(a *fakehl.Account) { hxmr, perp = a.HXMR, a.Perp })
	return hxmr, perp
}

// An order can be filled while the orders come down. The hedge goes out before the
// computer sleeps, and the journal says so.
func TestSleepHedgesAFillOnTheWayDown(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	had, perp := r.holds()
	r.hitOnTheWayDown(l, 20*time.Second)
	hxmr, now := r.holds()
	if hxmr <= had || math.Abs((hxmr-had)+(now-perp)) > 0.02 {
		t.Fatalf("HXMR %v to %v, perp %v to %v", had, hxmr, perp, now)
	}
	if n := r.resting(); n != 0 {
		t.Fatalf("%d orders", n)
	}
	if j := r.lines(); len(j) != 1 || !strings.Contains(j[0], "it bought ") || !strings.Contains(j[0], "has hedged that") {
		t.Fatalf("%q", j)
	}
	// The computer may say again that it sleeps: what was filled then came before.
	r.sleep(10 * time.Second)
	if j := r.lines(); len(j) != 2 || strings.Contains(j[0], "it bought ") {
		t.Fatalf("%q", j)
	}
	r.b.Woke()
	r.until("word about the fill", func(*State) bool { return len(r.lines()) == 4 })
	if j := r.lines(); !strings.HasPrefix(j[0], "As the computer went to sleep, orders of the bot were filled") {
		t.Fatalf("%q", j)
	}
}

// When the hedge does not get through in time, the journal says how much is bare.
func TestSleepWithNoTimeToHedge(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	_, perp := r.holds()
	l.hang.Store(`"type":"order"`)
	r.hitOnTheWayDown(l, 8*time.Second)
	if _, now := r.holds(); now != perp {
		t.Fatal(perp, now)
	}
	if j := r.lines(); len(j) != 1 || !strings.Contains(j[0], "shows none") || !strings.Contains(j[0], "could not hedge in time") || !strings.Contains(j[0], "bare until") {
		t.Fatalf("%q", j)
	}
}

// The network goes right after the orders are down, so the books cannot be checked.
func TestSleepThatCannotCheck(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	l.hang.Store("clearinghouseState")
	r.sleep(6 * time.Second)
	if j := r.lines(); len(j) != 1 || !strings.Contains(j[0], "shows none") || !strings.Contains(j[0], "does not know yet whether any of them was filled") {
		t.Fatalf("%q", j)
	}
	l.hang.Store("")
	r.b.Woke()
	r.until("word about the fills", func(*State) bool { return len(r.lines()) == 3 })
	if j := r.lines(); !strings.HasPrefix(j[0], "None of the bot's orders was filled") {
		t.Fatalf("%q", j)
	}
}

// The computer is awake in the dark, so the bot knows that it sleeps: it sends nothing.
func TestSleepSendsNothingInTheDark(t *testing.T) {
	t.Parallel()
	var full atomic.Bool
	full.Store(true)
	r, l := sleeper(t, func(o *Options) { o.Full = full.Load })
	_, perp := r.holds()
	l.hang.Store("cancelByCloid") // so that an order still rests when somebody comes
	full.Store(false)
	r.until("the dark", func(*State) bool { return r.kinds() == "rule:pause" })
	if !r.x.Hit(wallet, core.Buy) {
		t.Fatal("no buy order rested")
	}
	r.until("the fill", func(*State) (seen bool) {
		r.must(r.b.do(ctx, func() error { seen = r.b.missed != nil && r.b.missed.bought > 0; return nil }))
		return seen
	})
	l.hang.Store("")
	r.sleep(15 * time.Second)
	if _, now := r.holds(); now != perp {
		t.Fatalf("a hedge went out in the dark: %v to %v", perp, now)
	}
	if j := r.lines(); len(j) != 1 || !strings.Contains(j[0], "have no hedge until the computer is awake") {
		t.Fatalf("%q", j)
	}
	full.Store(true)
	r.b.Woke()
	r.until("word about the fill", func(*State) bool { return len(r.lines()) == 3 })
	if j := r.lines(); !strings.HasPrefix(j[0], "While the computer slept, orders of the bot were filled: it bought ") {
		t.Fatalf("%q", j)
	}
}

// The computer sleeps again before the bot has read the account. What was filled in the
// first sleep had no hedge all that time, and the journal does not say otherwise.
func TestASecondSleepBeforeTheAccountIsRead(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	l.dead.Store(true)
	r.sleep(2 * time.Second)
	r.b.Woke()
	if !r.x.Hit(wallet, core.Buy) {
		t.Fatal("no buy order rested")
	}
	l.dead.Store(false)
	r.sleep(20 * time.Second)
	if j := r.lines(); len(j) != 3 || !strings.Contains(j[0], "shows none") || strings.Contains(j[0], "it bought ") {
		t.Fatalf("%q", j)
	}
	r.b.Woke()
	r.until("word about the fill", func(*State) bool { return len(r.lines()) == 5 })
	if j := r.lines(); !strings.HasPrefix(j[0], "While the computer slept, orders of the bot were filled: it bought ") {
		t.Fatalf("%q", j)
	}
}

// The orders rested through a sleep, and the bot reads in the dark what they did. A second
// sleep, before which they are down, does not change that nobody hedged it.
func TestASecondSleepAfterAFillInTheDark(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	l.dead.Store(true)
	r.sleep(2 * time.Second)
	r.filledInTheDark(l)
	r.sleep(20 * time.Second)
	r.b.Woke()
	r.sleptThrough()
}

// As before, but no word of the first sleep came: the bot saw that it was dark, and took
// down then what was left.
func TestASecondSleepAfterASilentOne(t *testing.T) {
	t.Parallel()
	var full atomic.Bool
	full.Store(true)
	r, l := sleeper(t, func(o *Options) { o.Full = full.Load })
	l.dead.Store(true)
	full.Store(false)
	r.until("the dark", func(*State) (so bool) {
		r.must(r.b.do(ctx, func() error { so = r.b.e.Asleep; return nil }))
		return so
	})
	r.filledInTheDark(l)
	r.sleep(20 * time.Second)
	full.Store(true)
	r.b.Woke()
	r.sleptThrough()
}

// The computer is awake again before the exchange has confirmed that the orders are down.
func TestAwakeBeforeTheOrdersAreDown(t *testing.T) {
	t.Parallel()
	r, l := sleeper(t)
	l.dead.Store(true)
	back := make(chan struct{})
	go func() { defer close(back); r.sleep(20 * time.Second) }()
	r.until("the pause", func(*State) bool { return r.kinds() == "rule:pause" })
	if !r.x.Hit(wallet, core.Buy) {
		t.Fatal("no buy order rested")
	}
	r.b.Woke()
	<-back
	l.dead.Store(false)
	r.sleptThrough()
}

// filledInTheDark fills an order that still rests, and returns when the bot, which knows
// that the computer sleeps, has read that.
func (r *rig) filledInTheDark(l *line) {
	r.t.Helper()
	if !r.x.Hit(wallet, core.Buy) {
		r.t.Fatal("no buy order rested")
	}
	l.dead.Store(false)
	r.until("the fill", func(*State) (seen bool) {
		r.must(r.b.do(ctx, func() error { seen = r.b.missed != nil && r.b.missed.bought > 0 && r.b.acc.Sure(); return nil }))
		return seen
	})
}

// sleptThrough waits for word about fills, and checks that it puts them into the sleep.
func (r *rig) sleptThrough() {
	r.t.Helper()
	const word = "While the computer slept, orders of the bot were filled: it bought "
	r.until("word about the fill", func(*State) bool {
		return slices.ContainsFunc(r.lines(), func(s string) bool { return strings.Contains(s, "orders of the bot were filled") })
	})
	if j := r.lines(); !slices.ContainsFunc(j, func(s string) bool { return strings.HasPrefix(s, word) }) {
		r.t.Fatalf("%q", j)
	}
}

// The bot is asked to stop while the hook waits for the exchange.
func TestStopDuringSleep(t *testing.T) {
	defer func(d time.Duration) { downIn = d }(downIn)
	downIn = time.Second
	r, l := sleeper(t)
	l.dead.Store(true)
	back := make(chan struct{})
	go func() {
		c, stop := context.WithTimeout(ctx, time.Minute)
		defer stop()
		r.b.Sleep(c)
		close(back)
	}()
	r.until("the pause", func(s *State) bool { return r.kinds() == "rule:pause" })
	stopped := make(chan struct{})
	go func() { r.stop(); close(stopped) }()
	for _, c := range []chan struct{}{stopped, back} {
		select {
		case <-c:
		case <-time.After(45 * time.Second):
			t.Fatal("it hangs")
		}
	}
	r.b.Woke() // a late word from the system does no harm
}

func TestSleepOnPaper(t *testing.T) {
	t.Parallel()
	r := run(t, exchange(t), t.TempDir())
	r.until("orders", trading)
	r.sleep(5 * time.Second)
	r.until("no quotes at all", func(*State) bool { n, _ := r.quoting(); return len(n) == 0 })
	s := r.b.State()
	if s.Phase != Paused || s.Unsure || len(s.Orders) != 0 {
		t.Fatalf("%+v", s)
	}
	time.Sleep(1500 * time.Millisecond)
	if n, _ := r.quoting(); len(n) != 0 {
		t.Fatal("quotes while the computer sleeps:", n)
	}
	r.b.Woke()
	r.until("quotes again", trading)
	if l := r.lines(); len(l) != 2 {
		t.Fatalf("%q", l)
	}
}

// If the word that the computer is awake again gets lost, the bot does not wait for ever.
func TestSleepWithoutWaking(t *testing.T) {
	defer func(d time.Duration) { dozeMost = d }(dozeMost)
	dozeMost = 3 * time.Second
	r := run(t, exchange(t), t.TempDir())
	r.until("orders", trading)
	r.sleep(5 * time.Second)
	r.until("quotes again", trading)
	if l := r.lines(); len(l) != 2 {
		t.Fatalf("%q", l)
	}
}

// On Windows the clocks run on during a sleep. Only the time that the bot has run since
// counts, and after that it is awake, also without the word.
func TestSleepTimeDoesNotCountAsAwake(t *testing.T) {
	d := dozeMost
	t.Cleanup(func() { dozeMost = d }) // after the bot has ended
	dozeMost = 3 * time.Second
	r := run(t, exchange(t), t.TempDir())
	r.until("orders", trading)
	r.sleep(5 * time.Second)
	r.must(r.b.do(ctx, func() error {
		r.b.sleptAt, r.b.wall = r.b.sleptAt.Add(-4*time.Hour), r.b.wall.Add(-4*time.Hour)
		r.b.mind()
		r.b.mind()
		if !r.b.e.Asleep {
			t.Error("the hours asleep counted as hours awake")
		}
		return nil
	}))
	r.until("quotes again", trading)
}

// A Mac wakes in the dark several times a night and says nothing about it. However long
// that lasts, nothing may rest: it goes back to sleep without a word too.
func TestAwakeInTheDark(t *testing.T) {
	defer func(d time.Duration) { dozeMost = d }(dozeMost)
	dozeMost = time.Second
	x := exchange(t)
	x.SetStill(true)
	x.AddUser(wallet, "0xnobody", 1000)
	var full atomic.Bool
	full.Store(true)
	woken := 0
	r := run(t, x, t.TempDir(), func(o *Options) {
		o.Full = full.Load
		o.Wake = func(context.Context, string, string) error { woken++; return nil }
	})
	r.live(1000)
	r.sleep(10 * time.Second)
	full.Store(false)
	r.quiet(3 * time.Second)
	if l := r.lines(); len(l) != 1 {
		t.Fatalf("it thought that it was awake: %q", l)
	}
	r.must(r.b.do(ctx, func() error {
		// Today's report is written, or it would start the agent when the computer is awake.
		r.b.mem.Harness, r.b.mem.Reported = "claude", time.UnixMilli(r.b.now()).Format(time.DateOnly)
		if r.b.wake("in the dark") {
			t.Error("an agent starts while the computer sleeps")
		}
		return nil
	}))
	full.Store(true)
	r.until("quotes in the morning", func(s *State) bool { return trading(s) && r.resting() > 0 })

	// The bot itself was started in the dark, or the word that it will sleep got lost.
	full.Store(false)
	r.until("no orders", func(s *State) bool { return s.Phase == Paused && r.resting() == 0 })
	r.quiet(2 * time.Second)
	full.Store(true)
	r.b.Woke()
	r.until("quotes again", func(s *State) bool { return trading(s) && r.resting() > 0 })
	if woken != 0 {
		t.Error("an agent was started")
	}
}

// The switch that the bot set would fire while the computer sleeps again, and cancel the
// orders that the user has placed by hand.
func TestAwakeInTheDarkTakesTheSwitchBack(t *testing.T) {
	t.Parallel()
	var full atomic.Bool
	full.Store(true)
	r, _ := sleeper(t, func(o *Options) { o.Full = full.Load })
	r.x.Hand(wallet, core.XMR, core.Buy, 350, 1500) // as much trading as the exchange asks
	r.x.Hand(wallet, core.XMR, core.Sell, 350, 1500)
	at := func() (ms int64) {
		r.x.See(wallet, func(a *fakehl.Account) { ms = a.Switch })
		return ms
	}
	r.must(r.b.do(ctx, func() error { r.b.wire.Check(); return nil }))
	r.until("the switch", func(*State) bool { return at() != 0 })
	full.Store(false)
	r.until("no switch", func(*State) bool { return at() == 0 && r.resting() == 0 })
}

// Going back to paper waits for the exchange and holds the bot meanwhile. That is no
// sleep.
func TestASlowWayBackToPaperIsNoSleep(t *testing.T) {
	gap, down := gapMost, downIn
	t.Cleanup(func() { gapMost, downIn = gap, down }) // after the bot has ended
	gapMost, downIn = 1500*time.Millisecond, 3*time.Second
	r, l := sleeper(t)
	r.must(r.b.Stop(ctx, false))
	r.until("no orders", func(*State) bool { return r.resting() == 0 })
	l.hang.Store("openOrders") // the orders cannot be seen to be down, so it stays live
	if err := r.b.GoPaper(ctx, true); err == nil || !strings.Contains(err.Error(), "stays with real money") {
		t.Fatal(err)
	}
	l.hang.Store("")
	time.Sleep(1500 * time.Millisecond)
	if j := r.lines(); len(j) != 0 {
		t.Fatalf("%q", j)
	}
}

// The computer slept, and nobody had said so: the clock on the wall has moved on.
func TestSleepWithoutAWord(t *testing.T) {
	t.Parallel()
	r, _ := sleeper(t)
	var reads int
	r.must(r.b.do(ctx, func() error {
		reads = r.b.acc.Resyncs
		r.b.wall = r.b.wall.Add(-time.Hour)
		return nil
	}))
	r.until("a new read of the account", func(*State) (yes bool) {
		r.must(r.b.do(ctx, func() error { yes = r.b.acc.Resyncs > reads && r.b.acc.Sure(); return nil }))
		return yes
	})
	r.until("quotes", func(s *State) bool { return trading(s) && r.resting() == len(s.Orders) })
	r.until("word about the orders", func(*State) bool { return len(r.lines()) == 2 })
	if l := r.lines(); !strings.Contains(l[1], "jumped by 1h0m0s") || !strings.HasPrefix(l[0], "None of") {
		t.Fatalf("%q", l)
	}
}

// With real money a person must know that the computer may sleep with orders out: the
// journal says it once, and it needs the person for as long as it is so.
func TestSleepThatTheBotCannotPrevent(t *testing.T) {
	t.Parallel()
	r, _ := sleeper(t)
	need := func(s *State) string {
		for _, x := range s.Needs {
			if x.Kind == "sleep" {
				return x.Text
			}
		}
		return ""
	}
	r.b.CannotHearSleep(true)
	r.until("a need", func(s *State) bool { return strings.Contains(need(s), "never to sleep") })
	time.Sleep(2500 * time.Millisecond)
	if j := r.lines(); len(j) != 1 || j[0] != need(r.b.State()) {
		t.Fatalf("%q", j)
	}
	r.b.CannotStayAwake(true)
	r.until("one need for both", func(s *State) bool { return strings.Contains(need(s), "neither keep") })

	// A person has seen to it, and that lasts through a restart.
	r.must(r.b.NeverSleeps(ctx))
	r.until("no need", func(s *State) bool { return need(s) == "" })
	r.stop()
	r = run(t, r.x, r.dir)
	r.b.CannotHearSleep(true)
	r.until("trading", func(s *State) bool { return s.Mode == Live && s.Phase == Trading })
	if s := r.b.State(); need(s) != "" {
		t.Fatal(need(s))
	}
	// But not through a sleep, also when the computer never wakes from it.
	r.b.Sleep(ctx)
	var saved memory
	if ok, err := r.b.Store().Get("bot", &saved); !ok || err != nil || saved.NeverSleeps {
		t.Fatal("the answer is on the disk while the computer sleeps:", ok, err)
	}
	r.b.Woke()
	r.until("the need again", func(s *State) bool { return need(s) != "" })

	// Paper money is not at risk.
	r.until("trading", func(s *State) bool { return s.Phase == Trading })
	r.must(r.b.Stop(ctx, false))
	r.until("no orders", func(*State) bool { return r.resting() == 0 })
	r.must(r.b.GoPaper(ctx, true))
	r.until("no need on paper", func(s *State) bool { return s.Mode == Paper && need(s) == "" })
	r.must(r.b.NeverSleeps(ctx))
	r.must(r.b.do(ctx, func() error {
		if r.b.mem.NeverSleeps {
			t.Error("it answers a warning that does not stand")
		}
		return nil
	}))
}
