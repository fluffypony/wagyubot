package bot

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/hl"
)

const moneroAt = "888tNkZrPN6JsEgekjMnABU4TBzc2Dt29EPAvkRxbANsAnjyPbb3iQ1YBRk1UXcdRsiKc9dhwMVgN5S9cQUiyoogDavup3H"

// holder is a live bot that holds HXMR and has hedged it.
func holder(t *testing.T, premium float64) *rig {
	t.Helper()
	x := exchange(t)
	x.SetStill(true)
	x.SetPremium(premium)
	x.AddUser(wallet, "0xnobody", 1000)
	x.See(wallet, func(a *fakehl.Account) { a.HXMR = 1 })
	w := fakewagyu.New()
	t.Cleanup(w.Close)
	r := run(t, x, t.TempDir(), func(o *Options) { o.Wagyu = w.Client() })
	r.live(1000)
	r.until("a hedge", func(s *State) bool { return math.Abs(s.Money.HXMR+s.Money.Perp) < 0.1 })
	return r
}

func (r *rig) newest() drain.Shown {
	r.t.Helper()
	v := r.b.Drain().View()
	if len(v.Orders) == 0 {
		r.t.Fatal("no order")
	}
	return v.Orders[0]
}

// out takes 0.5 XMR out, up to the signature.
func (r *rig) out() drain.Shown {
	r.t.Helper()
	_, err := takeOut(r.b, "0.5")
	r.must(err)
	r.until("something to sign", func(*State) bool { return r.newest().State == "signing" })
	return r.newest()
}

// sign signs as the wallet of the account does.
func (r *rig) sign(id int64) {
	r.t.Helper()
	typed, err := r.b.Drain().Message(id, 42161)
	r.must(err)
	m := typed.(map[string]any)["message"].(map[string]any)
	sig, err := hl.NewSpotSend(42161, m["destination"].(string), m["token"].(string), m["amount"].(string), m["time"].(uint64)).Sign(r.wallet())
	r.must(err)
	_, err = r.b.Drain().Sign(id, sig.R+sig.S[2:]+fmt.Sprintf("%02x", sig.V))
	r.must(err)
}

// noOrders checks for a while that no order of the bot rests.
func (r *rig) noOrders(long time.Duration) {
	r.t.Helper()
	for end := time.Now().Add(long); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if n := r.resting(); n != 0 {
			r.t.Fatalf("%d orders rest during the standstill", n)
		}
	}
}

// The orders come down, the HXMR leaves with the wallet's signature, the orders come back
// with a hedge that fits what is still held, and the books see money that left, not a
// loss, whether HXMR trades above or below Monero.
func TestMoneroOut(t *testing.T) {
	for _, premium := range []float64{0.005, -0.005} {
		t.Run(fmt.Sprint(premium), func(t *testing.T) {
			t.Parallel()
			r := holder(t, premium)
			before := r.b.State().Money
			r.out()
			r.noOrders(500 * time.Millisecond)
			s := r.b.State()
			if s.Phase != Paused || !strings.Contains(s.Headline, "take out Monero") || len(s.Orders) != 0 {
				t.Fatal(s.Phase, s.Headline, s.Orders)
			}
			if s.Drain == nil || !s.Drain.Needs || s.Drain.Kind != "withdraw" || len(s.Needs) != 1 || !strings.Contains(s.Needs[0].Text, "Monero") {
				t.Fatalf("%+v %+v", s.Drain, s.Needs)
			}
			// Paper money cannot be asked for while HXMR is on its way.
			r.refused(r.b.GoPaper(ctx, true), "on its way out")
			r.sign(r.newest().ID)
			r.until("orders and a fitting hedge", func(s *State) bool {
				return trading(s) && r.resting() > 0 && math.Abs(s.Money.HXMR-0.5) < 0.01 && math.Abs(s.Money.HXMR+s.Money.Perp) < 0.1
			})
			time.Sleep(time.Second)
			after := r.b.State()
			if d := after.Money.Profit - before.Profit; math.Abs(d) > 0.5 {
				t.Errorf("the profit jumped by %.2f", d)
			}
			// Half an HXMR and the 1 USDC that Hyperliquid took are money that left.
			price := after.Market.XMR * (1 + premium)
			if left := before.Start - after.Money.Start; math.Abs(left-(0.5*price+1)) > 2 {
				t.Errorf("%.2f left the books, and %.2f left the account", left, 0.5*price+1)
			}
			for _, n := range after.Needs {
				t.Error("something needs the person:", n)
			}
		})
	}
}

// A person trades by hand while the bot stands still: it hedges that when it goes on.
func TestAFillDuringTheStandstill(t *testing.T) {
	t.Parallel()
	r := holder(t, 0.003)
	r.out()
	r.x.Hand(wallet, core.HXMR, core.Buy, r.x.Mid(core.HXMR)*1.01, 0.3)
	r.noOrders(300 * time.Millisecond)
	_, err := r.b.Drain().Cancel(r.newest().ID)
	r.must(err)
	r.until("orders and a fitting hedge", func(s *State) bool {
		return trading(s) && r.resting() > 0 && math.Abs(s.Money.HXMR-1.3) < 0.01 && math.Abs(s.Money.HXMR+s.Money.Perp) < 0.1
	})
}

// The computer sleeps while a transfer waits: the orders stay down until both are over.
func TestSleepDuringAWithdrawal(t *testing.T) {
	t.Parallel()
	r := holder(t, 0.003)
	id := r.out().ID
	r.sleep(5 * time.Second)
	_, err := r.b.Drain().Cancel(id)
	r.must(err)
	r.until("the end of the withdrawal", func(*State) bool { return r.newest().State == "cancelled" })
	r.noOrders(300 * time.Millisecond) // it still sleeps
	r.b.Woke()
	r.until("orders again", func(s *State) bool { return trading(s) && r.resting() > 0 })
}

// A stop is a third reason: what the person stopped stays stopped.
func TestStopDuringAWithdrawal(t *testing.T) {
	t.Parallel()
	r := holder(t, 0.003)
	id := r.out().ID
	r.must(r.b.Stop(ctx, false))
	r.sign(id)
	r.until("the HXMR gone", func(*State) bool { return r.newest().State == "awaiting_deposit" })
	r.noOrders(500 * time.Millisecond)
	r.must(r.b.Start(ctx))
	r.until("orders again", func(s *State) bool { return trading(s) && r.resting() > 0 })
}

// A sale does not wait for a signature.
func TestASaleEndsTheStandstill(t *testing.T) {
	t.Parallel()
	r := holder(t, 0.003)
	r.out()
	r.must(r.b.Stop(ctx, true))
	r.until("the withdrawal ended", func(*State) bool { return r.newest().State == "cancelled" })
	if !strings.Contains(strings.Join(r.newest().Text, " "), "has to sell") {
		t.Fatal(r.newest().Text)
	}
	r.until("the offer of the sale", func(s *State) bool { return s.Phase == Leaving && r.resting() > 0 })
}

// What was lost before HXMR left must not pass the smaller limits of a smaller budget.
func TestLossLimitsAfterMoneyLeft(t *testing.T) {
	t.Parallel()
	x := exchange(t)
	x.SetStill(true)
	x.AddUser(wallet, "0xnobody", 500)
	x.See(wallet, func(a *fakehl.Account) { a.HXMR = 2 })
	w := fakewagyu.New()
	t.Cleanup(w.Close)
	r := run(t, x, t.TempDir(), func(o *Options) { o.Wagyu = w.Client() })
	r.live(1000)
	r.must(r.b.do(ctx, func() error {
		r.b.mem.LiveAt = 0 // past the first day, which uses a quarter
		return nil
	}))
	r.until("all of the budget", func(s *State) bool { return s.Money.Budget > 900 && math.Abs(s.Money.HXMR+s.Money.Perp) < 0.1 })
	// 15 dollars lost: under the day's limit of 1000 dollars, over that of about 500.
	r.must(r.b.do(ctx, func() error {
		r.b.e.Main.Score.USD += 15
		return nil
	}))
	time.Sleep(1500 * time.Millisecond)
	if n := r.b.State().Needs; len(n) != 0 {
		t.Fatal(n)
	}
	_, err := takeOut(r.b, "1.8")
	r.must(err)
	r.until("something to sign", func(*State) bool { return r.newest().State == "signing" })
	r.sign(r.newest().ID)
	r.until("a smaller budget", func(s *State) bool { return s.Money.Budget < 700 && s.Money.HXMR < 0.3 })
	time.Sleep(3 * time.Second)
	if s := r.b.State(); len(s.Needs) != 0 || s.Phase != Trading || s.Controls.Budget != 1000 {
		t.Fatal(s.Phase, s.Headline, s.Needs, s.Controls)
	}
}

// A day's limit that holds already must not stop the total limit from being counted anew:
// the smaller budget would pass it, and the account would be sold.
func TestTheTotalLimitAfterMoneyLeft(t *testing.T) {
	t.Parallel()
	x := exchange(t)
	x.SetStill(true)
	x.AddUser(wallet, "0xnobody", 500)
	x.See(wallet, func(a *fakehl.Account) { a.HXMR = 2 })
	w := fakewagyu.New()
	t.Cleanup(w.Close)
	r := run(t, x, t.TempDir(), func(o *Options) { o.Wagyu = w.Client() })
	r.live(1000)
	r.must(r.b.do(ctx, func() error {
		r.b.mem.LiveAt = 0 // past the first day, which uses a quarter
		return nil
	}))
	r.until("all of the budget", func(s *State) bool { return s.Money.Budget > 900 && math.Abs(s.Money.HXMR+s.Money.Perp) < 0.1 })
	// 40 dollars lost: over the day's limit of 1000 dollars and under the total one, which
	// is under 40 for about 500.
	r.must(r.b.do(ctx, func() error {
		r.b.e.Main.Score.USD += 40
		return nil
	}))
	r.until("the day's limit", func(*State) bool { day, _ := r.lossAlarms(); return day })
	_, err := takeOut(r.b, "1.8")
	r.must(err)
	r.until("something to sign", func(*State) bool { return r.newest().State == "signing" })
	r.sign(r.newest().ID)
	r.until("a smaller budget", func(s *State) bool { return s.Money.Budget < 700 && s.Money.HXMR < 0.3 })
	r.until("the end of the watch", func(*State) bool { return !r.watched() })
	from := r.b.State().Time
	r.until("two seconds more", func(s *State) bool { return s.Time >= from+2000 })
	if day, total := r.lossAlarms(); !day || total {
		t.Fatal("day", day, "total", total)
	}
}

// lossAlarms says which loss limits hold.
func (r *rig) lossAlarms() (day, total bool) {
	r.t.Helper()
	r.must(r.b.do(ctx, func() error {
		day, total = r.b.lossAlarms()
		return nil
	}))
	return day, total
}

// A refusal is final, also one for too many requests. A budget that the person makes
// smaller after it is not money that left, and what is then lost counts.
func TestLossLimitsAfterARefusedTransfer(t *testing.T) {
	t.Parallel()
	x := exchange(t)
	x.SetStill(true)
	x.SetPremium(0.003)
	x.AddUser(wallet, "0xnobody", 1000)
	x.See(wallet, func(a *fakehl.Account) { a.HXMR = 1 })
	w := fakewagyu.New()
	t.Cleanup(w.Close)
	to, _ := url.Parse(x.URL)
	p := httputil.NewSingleHostReverseProxy(to)
	line := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		q.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(`"spotSend"`)) {
			http.Error(w, "no", http.StatusTooManyRequests)
			return
		}
		p.ServeHTTP(w, q)
	}))
	t.Cleanup(line.Close)
	r := run(t, x, t.TempDir(), func(o *Options) { o.Wagyu, o.API = w.Client(), line.URL })
	r.live(1000)
	r.must(r.b.do(ctx, func() error {
		r.b.mem.LiveAt = 0
		return nil
	}))
	r.until("all of the budget", func(s *State) bool { return s.Money.Budget > 900 && math.Abs(s.Money.HXMR+s.Money.Perp) < 0.1 })
	r.sign(r.out().ID)
	r.until("the end of the watch", func(*State) bool { return r.newest().State == "unsent" && !r.watched() })
	c := r.b.State().Controls
	c.Budget = 200
	r.must(r.b.Set(ctx, c, true))
	r.must(r.b.do(ctx, func() error {
		r.b.e.Main.Score.USD += 13 // over both limits of 200 dollars
		return nil
	}))
	r.until("both limits", func(*State) bool { day, total := r.lossAlarms(); return day && total })
}

// While a transfer is still looked for, the person makes the budget smaller and money is
// lost: no money has left, so the loss counts.
func TestASmallerBudgetIsNoMoneyThatLeft(t *testing.T) {
	t.Parallel()
	r := holder(t, 0.003)
	r.must(r.b.do(ctx, func() error {
		r.b.mem.LiveAt = 0
		return nil
	}))
	r.until("all of the budget", func(s *State) bool { return s.Money.Budget > 900 })
	r.out() // the watch lasts while this waits for a signature
	c := r.b.State().Controls
	c.Budget = 200
	r.must(r.b.Set(ctx, c, true))
	r.until("the smaller budget", func(s *State) bool { return s.Money.Budget <= 200 })
	r.must(r.b.do(ctx, func() error {
		r.b.e.Main.Score.USD += 13
		return nil
	}))
	r.until("both limits", func(*State) bool { day, total := r.lossAlarms(); return day && total })
	from := r.b.State().Time
	r.until("two seconds more", func(s *State) bool { return s.Time >= from+2000 })
	if day, total := r.lossAlarms(); !day || !total || !r.watched() {
		t.Fatal("day", day, "total", total)
	}
}

// takeOut takes Monero out as the page does: on the estimate that it has just shown.
func takeOut(b *Bot, amount string) (drain.View, error) {
	q := drain.OutRequest{Amount: amount, Address: moneroAt}
	e, err := b.Drain().QuoteOut(ctx, q)
	if err != nil {
		return drain.View{}, err
	}
	q.SeenAccount, q.SeenOut = e.Account, e.Out
	return b.Drain().Out(ctx, q)
}

// The program ends after Hyperliquid took the transfer, and the ledger answers only later
// than the account does. The budget shrinks before anybody knows that the HXMR left, and
// what was lost before must not pass the smaller limits.
func TestLossLimitsWhenTheLedgerComesLate(t *testing.T) {
	t.Parallel()
	x := exchange(t)
	x.SetStill(true)
	x.AddUser(wallet, "0xnobody", 500)
	x.See(wallet, func(a *fakehl.Account) { a.HXMR = 2 })
	w := fakewagyu.New()
	t.Cleanup(w.Close)
	var lost, blind atomic.Bool
	line := lossy(t, x, &lost, &blind)
	dir := t.TempDir()
	opt := func(o *Options) { o.Wagyu, o.API = w.Client(), line }
	r := run(t, x, dir, opt)
	r.live(1000)
	r.must(r.b.do(ctx, func() error {
		r.b.mem.LiveAt = 0 // past the first day, which uses a quarter
		return nil
	}))
	r.until("all of the budget", func(s *State) bool { return s.Money.Budget > 900 && math.Abs(s.Money.HXMR+s.Money.Perp) < 0.1 })
	r.must(r.b.do(ctx, func() error {
		r.b.e.Main.Score.USD += 15
		return nil
	}))
	time.Sleep(1500 * time.Millisecond)
	_, err := takeOut(r.b, "1.8")
	r.must(err)
	r.until("something to sign", func(*State) bool { return r.newest().State == "signing" })
	lost.Store(true)
	blind.Store(true)
	r.sign(r.newest().ID)
	r.until("sending", func(*State) bool { return r.newest().State == "sending" })
	r.stop()
	r = run(t, x, dir, opt)
	r.until("a smaller budget", func(s *State) bool {
		return s.Mode == Live && s.Money.Known && s.Money.HXMR < 0.3 && s.Money.Budget < 700
	})
	// The bot trades on and no loss limit acts, before the ledger can be read and after.
	r.unalarmed()
	blind.Store(false)
	r.until("seen", func(*State) bool { return r.newest().State == "awaiting_deposit" })
	r.unalarmed()
	r.until("the end of the watch", func(*State) bool { return !r.watched() })
}

// unalarmed lets two seconds of the bot pass, in which it judges its losses many times,
// and then expects it to trade, with no loss limit passed and nothing for the person.
func (r *rig) unalarmed() {
	r.t.Helper()
	from := r.b.State().Time
	s := r.until("trading", func(s *State) bool { return s.Time >= from+2000 && trading(s) })
	r.must(r.b.do(ctx, func() error {
		if a := r.b.e.Purse.Alarms(); len(s.Needs) != 0 || len(a) != 0 {
			r.t.Error(s.Needs, a)
		}
		return nil
	}))
}

// watched says whether the loss limits are still watched for money that leaves.
func (r *rig) watched() (yes bool) {
	r.t.Helper()
	r.must(r.b.do(ctx, func() error {
		yes = r.b.mem.Outflow != nil
		return nil
	}))
	return yes
}

// Hyperliquid takes the transfer, its answer is lost and the ledger cannot be read. The
// standstill then ends for a sale, and the sale must be of what the account holds now.
func TestALostAnswerAndASale(t *testing.T) {
	t.Parallel()
	x := exchange(t)
	x.SetStill(true)
	x.AddUser(wallet, "0xnobody", 500)
	x.See(wallet, func(a *fakehl.Account) { a.HXMR = 2 })
	w := fakewagyu.New()
	t.Cleanup(w.Close)
	var cut atomic.Bool
	line := lossy(t, x, &cut, &cut)
	r := run(t, x, t.TempDir(), func(o *Options) { o.Wagyu, o.API = w.Client(), line })
	r.live(1000)
	r.until("a hedge", func(s *State) bool { return s.Money.HXMR > 1.9 && math.Abs(s.Money.HXMR+s.Money.Perp) < 0.1 })
	_, err := takeOut(r.b, "2")
	r.must(err)
	r.until("something to sign", func(*State) bool { return r.newest().State == "signing" })
	cut.Store(true)
	r.sign(r.newest().ID)
	r.until("sending", func(*State) bool { return r.newest().State == "sending" })
	r.must(r.b.Stop(ctx, true))
	r.until("a closed hedge", func(s *State) bool { return math.Abs(s.Money.HXMR) < 0.01 && math.Abs(s.Money.Perp) < 0.01 })
}

// lossy is a line to the exchange that can lose the answer to a transfer, which
// Hyperliquid carries out all the same, and fail to read the ledger.
func lossy(t *testing.T, x *fakehl.Exchange, lost, blind *atomic.Bool) string {
	t.Helper()
	to, _ := url.Parse(x.URL)
	p := httputil.NewSingleHostReverseProxy(to)
	line := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		q.Body = io.NopCloser(bytes.NewReader(body))
		switch {
		case blind.Load() && bytes.Contains(body, []byte("userNonFundingLedgerUpdates")):
			http.Error(w, "no", http.StatusBadGateway)
		case lost.Load() && bytes.Contains(body, []byte(`"spotSend"`)):
			p.ServeHTTP(httptest.NewRecorder(), q) // Hyperliquid does it
			http.Error(w, "no", http.StatusGatewayTimeout)
		default:
			p.ServeHTTP(w, q)
		}
	}))
	t.Cleanup(line.Close)
	return line.URL
}
