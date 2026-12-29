package bot

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bytes"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
)

// terms says what Wagyu's bridge takes.
func (r *rig) terms() {
	r.b.Put(feed.Raw{Src: "w.terms", Data: json.RawMessage(`{"fees":{},"minimums":{"xmr":0.005},"assets":[{"key":"xmr","deposit":true,"withdraw":true}]}`)})
}

// premium waits until the bot has its orders and lets HXMR trade 0.6% above Monero,
// usually and now.
func (r *rig) premium() {
	r.t.Helper()
	r.until("orders", trading)
	r.terms()
	r.must(r.b.do(ctx, func() error {
		r.b.e.Market.Seed(60)
		return nil
	}))
}

// stored changes what the bot saved, while it does not run.
func stored(t *testing.T, dir string, change func(map[string]any)) {
	t.Helper()
	db, err := store.Open(filepath.Join(dir, "wagyubot.db"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if _, err := db.Get("bot", &m); err != nil {
		t.Fatal(err)
	}
	change(m)
	if err := db.Put("bot", m); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStateWithoutCalls(t *testing.T) {
	x, dir := exchange(t), t.TempDir()
	r := run(t, x, dir)
	r.until("orders", trading)
	r.must(r.b.do(ctx, func() error {
		r.b.alone.Ledger.Fills = 77
		return nil
	}))
	r.stop()
	// As 0.10.0 left it: no record, no account for it, and no setting.
	stored(t, dir, func(m map[string]any) {
		delete(m, "callTwin")
		delete(m, "call")
		delete(m, "callTold")
		delete(m["twins"].(map[string]any), "calls")
		delete(m["controls"].(map[string]any), "calls")
	})
	started := time.Now().UnixMilli()
	r = run(t, x, dir)
	s := r.until("the market", func(s *State) bool { return s.Market.Ready && s.Money.Known })
	if s.Controls.Calls || s.Calls.Since < started-5000 || s.Calls.Followed != 0 || s.Calls.Now != nil || math.Abs(s.Calls.Earned) > 0.01 {
		t.Fatalf("%+v %+v", s.Controls, s.Calls)
	}
	// It has what alone has, so what differs later comes from the calls.
	r.must(r.b.do(ctx, func() error {
		if r.b.called.Ledger.Fills < 77 {
			t.Errorf("the books start empty: %+v", r.b.called.Ledger)
		}
		if a, c := r.b.alone.Equity(r.b.e.Market), r.b.called.Equity(r.b.e.Market); math.Abs(a-c) > 0.01 {
			t.Errorf("alone has %v, the twin %v", a, c)
		}
		return nil
	}))
	for _, why := range []string{"Calls are off", "0 of the 5", "on paper"} {
		if !strings.Contains(strings.Join(s.Calls.Missing, " "), why) {
			t.Errorf("%q is not said: %q", why, s.Calls.Missing)
		}
	}
}

// The bot was away, so nobody could have followed the call of the paper account.
func TestPaperCallFromBeforeARestart(t *testing.T) {
	x, dir := exchange(t), t.TempDir()
	r := run(t, x, dir)
	r.until("orders", trading)
	r.stop()
	stored(t, dir, func(m map[string]any) {
		m["callTwin"].(map[string]any)["call"] = map[string]any{"at": time.Now().UnixMilli() - 4*hour, "xmr": 1, "made": 1}
	})
	r = run(t, x, dir)
	r.must(r.b.do(ctx, func() error {
		if c := r.b.mem.CallTwin.Call; c.XMR != 0 || c.Made != 1 {
			t.Errorf("%+v", c)
		}
		return nil
	}))
}

func TestCalls(t *testing.T) {
	t.Parallel()
	x, dir := exchange(t), t.TempDir()
	x.AddUser(wallet, "0xnobody", 2000)
	x.SetPremium(0.006)
	x.SetStill(true)
	var mu sync.Mutex
	var alerts []string
	w := fakewagyu.New()
	t.Cleanup(w.Close)
	heard := func(o *Options) {
		o.Wagyu = w.Client()
		o.Alert = func(text string) {
			mu.Lock()
			defer mu.Unlock()
			alerts = append(alerts, text)
		}
	}
	r := run(t, x, dir, heard)
	quick := func() {
		t.Helper()
		r.must(r.b.do(ctx, func() error {
			r.b.e.Rule = engine.CallRule{Premium: 30, Cool: hour, Delay: second}
			return nil
		}))
	}
	quick()
	r.premium()

	// The twin follows its call, and what arrives is put in, not earned.
	s := r.until("Monero for the twin", func(s *State) bool { return s.Calls.Followed == 1 })
	if s.Calls.Made != 1 || s.Calls.XMR < 0.5 || s.Calls.Arrival <= 0 || math.Abs(s.Calls.Earned-s.Calls.Arrival) > 0.5 || s.Calls.Now != nil {
		t.Fatalf("%+v", s.Calls)
	}
	r.must(r.b.do(ctx, func() error {
		m, c := r.b.e.Market, r.b.called
		if put := c.Score.USD - r.b.alone.Score.USD; math.Abs(put-s.Calls.XMR*m.Worth()) > 1 {
			t.Errorf("%v counts as put in, for %v XMR", put, s.Calls.XMR)
		}
		if d := c.Score.Profit(c.Equity(m)) - r.b.alone.Score.Profit(r.b.alone.Equity(m)); math.Abs(d) > 0.5 {
			t.Errorf("profit jumped by %v", d)
		}
		return nil
	}))

	// It all survives a restart.
	r.stop()
	before := r.b.mem.CallTwin
	r = run(t, x, dir, heard)
	s = r.until("the market", func(s *State) bool { return s.Market.Ready && s.Money.Known })
	if s.Calls.Followed != 1 || s.Calls.XMR != before.XMR || s.Calls.Since != before.Since || s.Calls.Made != 1 {
		t.Fatalf("%+v %+v", s.Calls, before)
	}
	quick()
	r.premium()

	// With real money the account is called only when the user wants it and the twin
	// has proven the calls.
	r.live(2000)
	r.until("live", func(s *State) bool { return s.Mode == Live })
	on := r.b.State().Controls
	on.Calls = true
	r.refused(r.b.Set(ctx, on, false), "sell your Monero")
	r.must(r.b.Set(ctx, on, true))
	time.Sleep(2 * time.Second)
	if s = r.b.State(); s.Calls.Now != nil || len(s.Calls.Missing) != 1 || !strings.Contains(s.Calls.Missing[0], "1 of the 5") {
		t.Fatalf("%+v", s.Calls)
	}
	mu.Lock()
	alerts = nil
	mu.Unlock()
	r.must(r.b.do(ctx, func() error {
		r.b.mem.CallTwin.Followed, r.b.mem.CallTwin.Premium = engine.Proof, 100
		return nil
	}))
	s = r.until("a call", func(s *State) bool { return s.Calls.Now != nil })
	now := s.Calls.Now
	if len(s.Calls.Missing) != 0 || now.XMR < 0.5 || now.XMR*s.Market.XMR > 0.4*500+1 || now.Until != now.Since+hour || now.Premium < 30 || now.Usual < 30 ||
		!strings.HasPrefix(now.Text, "HXMR trades 0.60% above Monero") {
		t.Fatalf("%+v %+v", s.Calls.Missing, now)
	}
	lines := func() (n int) {
		t.Helper()
		l, err := r.b.Store().Journal(ctx, 0, store.Notice, 100)
		r.must(err)
		for _, e := range l {
			if e.Kind == "call" {
				n++
			}
		}
		return n
	}
	time.Sleep(2 * time.Second)
	mu.Lock()
	said := strings.Join(alerts, "\n")
	mu.Unlock()
	if lines() != 1 || strings.Count(said, "sell some Monero") != 1 {
		t.Fatalf("%d lines in the journal, on the desktop: %q", lines(), said)
	}

	// After a restart it is the same call, and nothing is said again.
	r.stop()
	r = run(t, x, dir, heard)
	quick()
	r.until("the market", func(s *State) bool { return s.Market.Ready && s.Mode == Live && s.Money.Known })
	r.terms()
	r.must(r.b.do(ctx, func() error {
		r.b.e.Market.Seed(60)
		return nil
	}))
	s = r.until("the call", func(s *State) bool { return s.Calls.Now != nil })
	time.Sleep(2 * time.Second)
	if s.Calls.Now.Since != now.Since || lines() != 1 {
		t.Fatalf("%+v, %d lines", s.Calls.Now, lines())
	}

	// A stop withdraws it without a word, and so does turning calls off.
	r.must(r.b.Stop(ctx, false))
	r.until("no call", func(s *State) bool { return s.Calls.Now == nil })
	r.must(r.b.Start(ctx))
	r.must(r.b.do(ctx, func() error {
		r.b.mem.Call.At = 0 // or the pause between calls would hide it
		return nil
	}))
	r.until("a call", func(s *State) bool { return s.Calls.Now != nil })
	on.Calls = false
	r.must(r.b.Set(ctx, on, false))
	if s = r.b.State(); s.Calls.Now != nil {
		t.Fatalf("%+v", s.Calls.Now)
	}
	if lines() != 2 {
		t.Fatal(lines())
	}

	// Once Monero is on its way for a call, the bot asks for no more, also after a
	// restart.
	on.Calls = true
	r.must(r.b.Set(ctx, on, true))
	r.must(r.b.do(ctx, func() error { r.b.mem.Call.At = 0; return nil }))
	r.until("a call", func(s *State) bool { return s.Calls.Now != nil })
	_, err := r.b.Drain().In(ctx, drain.InRequest{Amount: "0.5", Address: moneroAt})
	r.must(err)
	r.until("the call withdrawn", func(s *State) bool { return s.Calls.Now == nil && s.Drain != nil && s.Drain.Kind == "deposit" })
	r.stop()
	r = run(t, x, dir, heard)
	quick()
	r.until("the market", func(s *State) bool { return s.Market.Ready && s.Mode == Live && s.Money.Known })
	r.terms()
	r.must(r.b.do(ctx, func() error {
		r.b.e.Market.Seed(60)
		r.b.mem.Call.At = 0
		return nil
	}))
	time.Sleep(3 * time.Second)
	r.must(r.b.do(ctx, func() error {
		if !r.b.mem.Call.Coming || r.b.mem.Call.Stands() {
			t.Errorf("after a restart: %+v", r.b.mem.Call)
		}
		return nil
	}))
	r.until("why no HXMR is bought", func(s *State) bool { return strings.Contains(s.Headline, "your Monero is on its way") })
	// On paper the bot would not look after the HXMR that comes.
	r.refused(r.b.GoPaper(ctx, true), "Monero deposit is still open")
}

// Two pages: one goes back to paper money, and while the orders come down the other asks for
// a Monero address. No address may come of that on an account that the bot then leaves.
func TestADepositAskedForWhileGoingToPaper(t *testing.T) {
	t.Parallel()
	x := exchange(t)
	x.AddUser(wallet, "0xnobody", 2000)
	x.SetStill(true)
	x.SetPremium(0.006)
	w := fakewagyu.New()
	t.Cleanup(w.Close)
	var hold atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})
	to, _ := url.Parse(x.URL)
	proxy := httputil.NewSingleHostReverseProxy(to)
	line := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		q.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte("scheduleCancel")) && hold.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
		proxy.ServeHTTP(rw, q)
	}))
	t.Cleanup(line.Close)
	r := run(t, x, t.TempDir(), func(o *Options) { o.Wagyu, o.API = w.Client(), line.URL })
	r.premium()
	r.live(2000)
	on := r.b.State().Controls
	on.Calls = true
	r.must(r.b.Set(ctx, on, true))
	r.must(r.b.do(ctx, func() error {
		r.b.mem.CallTwin.Followed, r.b.mem.CallTwin.Premium = engine.Proof, 100
		return nil
	}))
	r.until("a call", func(s *State) bool { return s.Calls.Now != nil })

	hold.Store(true)
	switched, asked := make(chan error, 1), make(chan error, 1)
	go func() { switched <- r.b.GoPaper(ctx, false) }()
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		t.Fatal("the orders never came down")
	}
	go func() {
		_, err := r.b.Drain().In(ctx, drain.InRequest{Amount: "0.1", Address: moneroAt})
		asked <- err
	}()
	for end := time.Now().Add(10 * time.Second); !r.b.Drain().Coming(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the deposit was not written down first")
		}
	}
	close(release)
	paper, in := <-switched, <-asked
	mode := r.b.State().Mode
	if mode == Paper && (in == nil || w.Count(fakewagyu.Create) != 0) {
		t.Fatalf("on paper money, and Wagyu was asked for an address (%v)", in)
	}
	r.refused(paper, "Monero deposit is still open")
	if mode != Live {
		t.Fatal(mode)
	}
}

// The drain asks which account is live before the bot has read it. An order for that
// account must not be taken for one of an account that the bot has left.
func TestTheLiveAccountIsNamedFromTheStart(t *testing.T) {
	t.Parallel()
	x, dir := exchange(t), t.TempDir()
	x.AddUser(wallet, "0xnobody", 2000)
	r := run(t, x, dir)
	r.until("orders", trading)
	r.live(2000)
	r.until("live", func(s *State) bool { return s.Mode == Live })
	r.stop()
	b, err := New(Options{Version: "test", Dir: dir, API: x.URL, WS: x.WS()})
	r.must(err)
	defer b.store.Close()
	if got := b.liveAccount(); got != wallet {
		t.Fatalf("the live account is %q", got)
	}
}
