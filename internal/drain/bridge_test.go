package drain

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// bridged is what the bot and the exchange are to the bridge.
type bridged struct {
	x        *fakehl.Exchange
	standing bool // the bot places nothing
	stands   int
	noStand  error
	sell     string // why a standstill has to end
	call     float64
	takes    float64     // the least that the bridge takes, in XMR
	changed  error       // why the bot asks for no address after all
	moved    []bool      // money left, or came in
	blind    atomic.Bool // the ledger cannot be read
	looks    atomic.Int64
	// onStand runs while the orders come down.
	onStand func()
}

func (r *rig) bridge() {
	r.x = fakehl.New(1)
	r.t.Cleanup(r.x.Close)
}

// exchange is the client that the bot speaks to Hyperliquid with.
func (r *rig) exchange() *hl.Client {
	c := hl.NewClient(r.x.URL)
	next := c.HTTP.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	c.HTTP = &http.Client{Timeout: c.HTTP.Timeout, Transport: transport(func(q *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(q.Body)
		if strings.Contains(string(body), "userNonFundingLedgerUpdates") {
			r.looks.Add(1)
			if r.blind.Load() {
				return nil, errors.New("blind")
			}
		}
		q.Body = io.NopCloser(bytes.NewReader(body))
		return next.RoundTrip(q)
	})}
	return c
}

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(q *http.Request) (*http.Response, error) { return t(q) }

// fund makes the account of the test key live, with HXMR and USDC.
func (r *rig) fund(hxmr, usdc float64) {
	r.x.AddUser(r.k.Address(), "0x0000000000000000000000000000000000000001", usdc)
	r.x.See(r.k.Address(), func(a *fakehl.Account) { a.HXMR = hxmr })
	r.mu.Lock()
	r.live = r.k.Address()
	r.mu.Unlock()
}

func (r *rig) holds() Holdings {
	h := Holdings{Worth: 300, Hedge: 0.00045}
	if r.live != "" {
		r.x.See(r.live, func(a *fakehl.Account) {
			if a != nil {
				h.HXMR = a.HXMR
			}
		})
	}
	return h
}

func (r *rig) asked() float64 { r.mu.Lock(); defer r.mu.Unlock(); return r.call }

func (r *rig) bridgeTakes() float64 { r.mu.Lock(); defer r.mu.Unlock(); return r.takes }

func (r *rig) stillStands(context.Context, string, float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changed
}

func (r *rig) stand(context.Context) error {
	r.mu.Lock()
	r.stands++
	r.standing = r.noStand == nil
	err, then := r.noStand, r.onStand
	r.mu.Unlock()
	if then != nil {
		then()
	}
	return err
}

func (r *rig) resume(context.Context) { r.mu.Lock(); defer r.mu.Unlock(); r.standing = false }

func (r *rig) why(context.Context) string { r.mu.Lock(); defer r.mu.Unlock(); return r.sell }

func (r *rig) money(_ context.Context, out bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moved = append(r.moved, out)
}

// stop ends what runs, as the end of the program does.
func (r *rig) stop() {
	r.s.mu.Lock()
	r.s.end()
	r.s.mu.Unlock()
	r.s.runs.Wait()
}

func (r *rig) still() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.standing }

// until waits for what the withdrawal does by itself.
func (r *rig) until(what string, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatal("never: "+what, " / ", r.newestText())
		}
	}
}

func (r *rig) newestText() string {
	v := r.s.View()
	if len(v.Orders) == 0 {
		return ""
	}
	return v.Orders[0].State + ": " + text(v.Orders[0])
}

func (r *rig) state(state string) Shown {
	r.t.Helper()
	r.until(state, func() bool { v := r.s.View(); return len(v.Orders) > 0 && v.Orders[0].State == state })
	return r.newest()
}

// over waits until the withdrawal has ended and the bot may place orders again.
func (r *rig) over() {
	r.t.Helper()
	r.until("the end of the standstill", func() bool {
		r.s.mu.Lock()
		defer r.s.mu.Unlock()
		return r.s.op == nil && !r.still()
	})
}

var out = OutRequest{Amount: "0.1", Address: standard}

// out takes Monero out as the page does: on the estimate that it has just shown.
func (r *rig) out(q OutRequest) (View, error) {
	e, err := r.s.QuoteOut(ctx, q)
	if err != nil {
		return View{}, err
	}
	q.SeenAccount, q.SeenOut = e.Account, e.Out
	return r.s.Out(ctx, q)
}

// start takes 0.1 XMR out, up to the signature.
func (r *rig) startOut() Shown {
	r.t.Helper()
	_, err := r.out(out)
	r.must(err)
	return r.state(signing)
}

// wallet signs what the page was given for an order.
func (r *rig) wallet(id int64, k *hl.Key, change func(*hl.SpotSend)) string {
	r.t.Helper()
	_, err := r.s.Message(id, 42161)
	r.must(err)
	r.s.mu.Lock()
	a := r.s.op.asked[42161]
	r.s.mu.Unlock()
	if change != nil {
		change(&a)
	}
	sig, err := a.Sign(k)
	r.must(err)
	return "0x" + sig.R[2:] + sig.S[2:] + map[int]string{27: "1b", 28: "1c"}[sig.V]
}

func (r *rig) sign(id int64) {
	r.t.Helper()
	_, err := r.s.Sign(id, r.wallet(id, r.k, nil))
	r.must(err)
}

func (r *rig) holding() (hxmr, usdc float64) {
	r.x.See(r.k.Address(), func(a *fakehl.Account) { hxmr, usdc = a.HXMR, a.USDC })
	return
}

func TestOut(t *testing.T) {
	r := newRig(t)
	r.fund(0.5, 100)
	e, err := r.s.QuoteOut(ctx, out)
	r.must(err)
	if e.Arrives != "0.098" || e.Fee != "0.002" || e.FeePercent != "2.0" || e.USDC != "1" || e.USDCPercent != "3.3" || e.Value != "30.00" || !e.Dear {
		t.Fatalf("%+v", e)
	}
	if v := r.s.View(); v.HXMR != "0.5" || !v.Live {
		t.Fatalf("%+v", v)
	}

	_, err = r.out(out)
	r.must(err)
	// A second tab presses the button too: one withdrawal at a time.
	if _, err := r.out(out); err == nil {
		t.Fatal("two at once")
	}
	s := r.state(signing)
	if !r.still() {
		t.Fatal("orders may be placed while the wallet is to sign")
	}
	// What the person compares before the wallet opens.
	if s.Sign == nil || s.Sign.Amount != "0.1" || s.Sign.Monero != standard || len(s.Sign.To) != 42 || s.Sign.Left < 100 || s.Sign.Left > 120 {
		t.Fatalf("%+v", s.Sign)
	}
	if want := `{"asset":"xmr","direction":"withdraw","toAddress":"` + standard + `"}`; r.w.Bodies()[0] != want {
		t.Fatal(r.w.Bodies())
	}
	to := s.Sign.To
	msg, err := r.s.Message(s.ID, 421614)
	r.must(err)
	m := msg.(map[string]any)["message"].(map[string]any)
	if m["destination"] != to || m["amount"] != "0.1" || m["token"] != "HXMR:"+core.HXMRToken || m["hyperliquidChain"] != "Mainnet" {
		t.Fatal(m)
	}
	r.sign(s.ID)
	r.over()
	s = r.newest()
	r.expect(s, awaitingDeposit, "The HXMR left your account", "0.1 HXMR went to Wagyu", "pays the Monero to the address below", "nothing more for you to do")
	if s.PaysTo != standard {
		t.Fatal(s.PaysTo)
	}
	if hxmr, usdc := r.holding(); hxmr != 0.4 || usdc != 99 {
		t.Fatal(hxmr, usdc)
	}
	if r.x.Actions["spotSend"] != 1 || !slices.Equal(r.moved, []bool{true}) {
		t.Fatal(r.x.Actions["spotSend"], r.moved)
	}
	if got := r.noted(); !slices.Equal(got, []string{"HXMR left your account for Wagyu, which pays out the Monero."}) {
		t.Fatal(got)
	}
	s = r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: processing} })
	r.expect(s, processing, "Wagyu is paying out the Monero")
	s = r.see(func(o *wagyu.Order) {
		o.State, o.TxOut = wagyu.State{Kind: completed}, "f00d"
	})
	r.expect(s, completed, "Wagyu paid out the Monero", "Look for it in your Monero wallet", "budget does not change")
	if s.PaysTo != standard || s.TxID != "f00d" || s.Expected != "0.098" || s.Support {
		t.Fatalf("%+v", s)
	}
}

func TestOutRefusesBeforeAnything(t *testing.T) {
	r := newRig(t)
	if _, err := r.out(out); err == nil {
		t.Fatal("without a live account")
	}
	r.fund(0.5, 100)
	for _, q := range []OutRequest{
		{Amount: "0.00499999", Address: standard}, // the least, less one unit
		{Amount: "0.100000001", Address: standard}, {Amount: "0.6", Address: standard}, {Amount: "0", Address: standard}, {Amount: "-0.1", Address: standard}, {Amount: "0,1", Address: standard}, {Amount: "1e-2", Address: standard},
		{Amount: "0.1", Address: ""}, {Amount: "0.1", Address: standard[:94] + "Q"}, {Amount: "0.1", Address: address(19, 72)},
	} {
		if _, err := r.out(q); err == nil {
			t.Errorf("%+v passed", q)
		}
	}
	if _, err := r.s.QuoteOut(ctx, OutRequest{Amount: "0.005", Address: sub}); err != nil {
		t.Error("the least:", err)
	}
	r.w.Pause(true)
	if _, err := r.out(out); err == nil || !strings.Contains(err.Error(), "switched its bridge off") {
		t.Error(err)
	}
	if r.stands != 0 || r.w.Count(fakewagyu.Create) != 0 || len(r.s.View().Orders) != 0 {
		t.Fatal("something began")
	}
}

// Whatever goes wrong before the signature, nothing is sent and the bot trades again.
// sendTo makes Wagyu name an address for the HXMR, in its answer and in the order.
func sendTo(r *rig, a string) {
	r.w.Change(func(o *wagyu.Order) { o.SendTo = a })
	r.w.Answer(func(m map[string]any) { m["xmr1DepositAddress"] = a })
}

func TestOutEndsBeforeTheSignature(t *testing.T) {
	cases := map[string]struct {
		break_ func(*rig)
		state  string
		says   string
	}{
		"the orders do not come down": {func(r *rig) { r.noStand = errNotLive }, cancelled, "This needs the live account"},
		"no USDC for the charge":      {func(r *rig) { r.x.See(r.mine, func(a *fakehl.Account) { a.USDC = 0.5 }) }, cancelled, "1 USDC"},
		"the HXMR is in an offer": {func(r *rig) {
			r.x.See(r.mine, func(a *fakehl.Account) {
				a.Orders = append(a.Orders, &fakehl.Order{Coin: core.HXMR, Side: core.Sell, Sz: 0.45, Px: 1000})
			})
		}, cancelled, "is free"},
		"Wagyu refuses": {func(r *rig) {
			r.w.Fail(fakewagyu.Create, fakewagyu.Fault{Status: 400, Code: "no", Message: "Not now."})
		}, refused, "Nothing was sent"},
		"the answer is lost": {func(r *rig) { r.w.Fail(fakewagyu.Create, fakewagyu.Fault{Drop: true}) }, lost, "Nothing was signed"},
		"another Monero address": {func(r *rig) {
			r.w.Change(func(o *wagyu.Order) { o.ToAddress = sub })
		}, wrong, "the Monero address"},
		"another destination": {func(r *rig) { r.w.Change(func(o *wagyu.Order) { o.Destination = sub }) }, wrong, "the Monero address"},
		"another direction":   {func(r *rig) { r.w.Change(func(o *wagyu.Order) { o.Direction = wagyu.Deposit }) }, wrong, "the direction"},
		"another asset":       {func(r *rig) { r.w.Change(func(o *wagyu.Order) { o.Asset = "btc" }) }, wrong, "the coin"},
		"no address at all":   {func(r *rig) { r.w.Change(func(o *wagyu.Order) { o.SendTo = "" }) }, cancelled, "did not name an address"},
		"the account itself": {func(r *rig) {
			sendTo(r, r.mine)
		}, wrong, "your own account"},
		"the token's own address": {func(r *rig) {
			sendTo(r, "0x200000000000000000000000000000000000053b")
		}, wrong, "Hyperliquid's own"},
		"not an address":      {func(r *rig) { sendTo(r, "somewhere") }, wrong, "not an address"},
		"the bot has to sell": {func(r *rig) { r.sell = "The bot has to sell its HXMR now, so it stopped this." }, cancelled, "has to sell"},
	}
	defer func(d time.Duration) { sendAddressWithin = d }(sendAddressWithin)
	sendAddressWithin = 100 * time.Millisecond
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fund(0.5, 100)
			c.break_(r)
			_, err := r.out(out)
			r.must(err)
			r.over()
			s := r.state(c.state)
			if !strings.Contains(text(s), c.says) {
				t.Fatal(text(s))
			}
			if hxmr, _ := r.holding(); hxmr != 0.5 || r.x.Actions["spotSend"] != 0 || len(r.moved) != 0 {
				t.Fatal("something was sent")
			}
			if s.Sign != nil || r.s.View().Busy {
				t.Fatalf("%+v", s)
			}
		})
	}
}

// The order that is read back has to agree with the answer to the request, and the
// earlier of their two deadlines counts.
func TestOutReadsBackAnotherAnswer(t *testing.T) {
	t.Run("address", func(t *testing.T) {
		r := newRig(t)
		r.fund(0.5, 100)
		r.w.Change(func(o *wagyu.Order) { o.SendTo = "0x" + strings.Repeat("ab", 20) })
		_, err := r.out(out)
		r.must(err)
		r.over()
		if s := r.state(wrong); !strings.Contains(text(s), "the address for the HXMR") || s.Sign != nil {
			t.Fatal(text(s))
		}
	})
	ends := func(r *rig, in time.Duration) {
		r.w.Change(func(o *wagyu.Order) {
			o.ExpiresAt = time.UnixMilli(r.ms.Load()).Add(in).UTC().Format(time.RFC3339Nano)
		})
	}
	t.Run("a little time", func(t *testing.T) {
		r := newRig(t)
		r.fund(0.5, 100)
		ends(r, hideBefore+time.Minute)
		s := r.startOut()
		if s.Sign.Left != 60 {
			t.Fatal(s.Sign.Left)
		}
	})
	t.Run("none", func(t *testing.T) {
		r := newRig(t)
		r.fund(0.5, 100)
		ends(r, 20*time.Second)
		_, err := r.out(out)
		r.must(err)
		r.over()
		if s := r.state(cancelled); !strings.Contains(text(s), "Too little time") {
			t.Fatal(text(s))
		}
	})
}

// The deadline passes while the signed transfer is written down: nothing is sent.
func TestOutTooLateToSend(t *testing.T) {
	r := newRig(t)
	r.fund(0.5, 100)
	var passed atomic.Bool
	r.s.o.Changed = func(context.Context) {
		if v := r.s.View(); v.Orders[0].State == sending && !passed.Swap(true) {
			r.ms.Add((time.Hour - hideBefore).Milliseconds())
		}
	}
	r.sign(r.startOut().ID)
	r.over()
	s := r.state(cancelled)
	if !strings.Contains(text(s), "Too little time") || !passed.Load() || r.x.Actions["spotSend"] != 0 {
		t.Fatal(text(s), r.x.Actions["spotSend"])
	}
	kept, _ := r.s.get(s.ID)
	r.restart()
	if now, _ := r.s.get(s.ID); kept.Signed != nil || now.Signed != nil || now.State != cancelled {
		t.Fatalf("%+v %+v", kept, now)
	}
}

// A sale does not wait for Wagyu to name the address.
func TestASaleWhileWagyuNamesNoAddress(t *testing.T) {
	r := newRig(t)
	r.fund(0.5, 100)
	r.w.Change(func(o *wagyu.Order) { o.SendTo = "" })
	_, err := r.out(out)
	r.must(err)
	r.until("a read", func() bool { return r.w.Count(fakewagyu.Read) > 0 })
	r.mu.Lock()
	r.sell = "The bot has to sell its HXMR now, so it stopped this."
	r.mu.Unlock()
	start := time.Now()
	r.over()
	if s := r.state(cancelled); !strings.Contains(text(s), "has to sell") || time.Since(start) > sendAddressWithin/2 {
		t.Fatal(time.Since(start), text(s))
	}
}

// An address that Wagyu has no name for at first comes a moment later.
func TestAddressComesLater(t *testing.T) {
	r := newRig(t)
	r.fund(0.5, 100)
	var real string
	r.w.Change(func(o *wagyu.Order) { real, o.SendTo = o.SendTo, "" })
	_, err := r.out(out)
	r.must(err)
	r.until("a read", func() bool { return r.w.Count(fakewagyu.Read) > 0 })
	r.w.See(func(o *wagyu.Order) { o.SendTo = real })
	if s := r.state(signing); s.Sign.To != real {
		t.Fatal(s.Sign.To)
	}
}

func TestSignatureThatIsNotTheOneAskedFor(t *testing.T) {
	r := newRig(t)
	r.fund(0.5, 100)
	other, err := hl.ParseKey("0x0000000000000000000000000000000000000000000000000000000000000007")
	r.must(err)
	s := r.startOut()
	for name, sig := range map[string]string{
		"another wallet":  r.wallet(s.ID, other, nil),
		"another amount":  r.wallet(s.ID, r.k, func(a *hl.SpotSend) { a.Amount = "0.5" }),
		"another address": r.wallet(s.ID, r.k, func(a *hl.SpotSend) { a.Destination = "0x" + strings.Repeat("ab", 20) }),
		"another time":    r.wallet(s.ID, r.k, func(a *hl.SpotSend) { a.Time++ }),
		"not a signature": "0x1234",
	} {
		if _, err := r.s.Sign(s.ID, sig); err == nil {
			t.Error(name, "passed")
		}
	}
	if r.x.Actions["spotSend"] != 0 || r.newest().State != signing {
		t.Fatal("something happened")
	}
	// The right one still works, once.
	good := r.wallet(s.ID, r.k, nil)
	_, err = r.s.Sign(s.ID, good)
	r.must(err)
	if _, err := r.s.Sign(s.ID, good); err == nil {
		t.Fatal("a second tab sent it again")
	}
	r.over()
	if r.x.Actions["spotSend"] != 1 {
		t.Fatal(r.x.Actions["spotSend"])
	}
}

func TestCancelAndTooLate(t *testing.T) {
	for name, end := range map[string]func(*rig, int64){
		"cancel": func(r *rig, id int64) { _, err := r.s.Cancel(id); r.must(err) },
		"late":   func(r *rig, _ int64) { r.ms.Add(walletWithin.Milliseconds()) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fund(0.5, 100)
			s := r.startOut()
			sig := r.wallet(s.ID, r.k, nil)
			end(r, s.ID)
			if _, err := r.s.Sign(s.ID, sig); name == "late" && err == nil {
				t.Fatal("a signature after the end passed")
			}
			r.over()
			r.expect(r.newest(), cancelled, "Nothing was sent")
			if _, err := r.s.Sign(s.ID, sig); err == nil {
				t.Fatal("a signature after the end passed")
			}
			if _, err := r.s.Message(s.ID, 1); err == nil {
				t.Fatal("still something to sign")
			}
			if r.x.Actions["spotSend"] != 0 {
				t.Fatal("sent")
			}
		})
	}
}

func TestHyperliquidRefuses(t *testing.T) {
	r := newRig(t)
	r.fund(0.5, 100)
	s := r.startOut()
	sig := r.wallet(s.ID, r.k, nil)
	r.x.See(r.mine, func(a *fakehl.Account) { a.HXMR = 0.05 })
	_, err := r.s.Sign(s.ID, sig)
	r.must(err)
	r.over()
	r.expect(r.newest(), unsent, "The HXMR did not leave", "Insufficient balance", "still on your account")
	if len(r.moved) != 0 {
		t.Fatal(r.moved)
	}
	// Who has closed the page after the signature learns it from the journal.
	r.after(followEvery)
	if n := r.noted(); len(n) != 1 || !strings.Contains(n[0], "did not leave your account") {
		t.Fatalf("%q", n)
	}
}

// The answer to the transfer is lost, whether it went through or not. The ledger says
// which, and the bot waits until it does.
func TestLostAnswer(t *testing.T) {
	t.Run("sent", func(t *testing.T) {
		r := newRig(t)
		r.fund(0.5, 100)
		s := r.startOut()
		r.x.SetChaos(fakehl.Chaos{Lose: 1})
		r.blind.Store(true)
		sig := r.wallet(s.ID, r.k, nil)
		_, err := r.s.Sign(s.ID, sig)
		r.must(err)
		r.state(sending)
		if !r.still() {
			t.Fatal("orders may be placed before anybody knows")
		}
		r.until("the send", func() bool { hxmr, _ := r.holding(); return hxmr == 0.4 })
		r.x.SetChaos(fakehl.Chaos{})
		r.blind.Store(false)
		r.over()
		r.expect(r.newest(), awaitingDeposit, "The HXMR left your account")
		if r.x.Actions["spotSend"] != 1 || !slices.Equal(r.moved, []bool{true}) {
			t.Fatal(r.x.Actions["spotSend"], r.moved)
		}
	})
	t.Run("never arrived", func(t *testing.T) {
		r := newRig(t)
		r.fund(0.5, 100)
		s := r.startOut()
		sig := r.wallet(s.ID, r.k, nil)
		r.x.SetChaos(fakehl.Chaos{Break: 1})
		_, err := r.s.Sign(s.ID, sig)
		r.must(err)
		// It looks into the ledger only after the send has failed.
		r.until("a look into the ledger", func() bool { return r.looks.Load() > 0 })
		r.x.SetChaos(fakehl.Chaos{})
		r.ms.Add(ledgerFor.Milliseconds())
		r.over()
		// The last look of the standstill may have failed too. Then the follower looks.
		r.after(ledgerEvery)
		r.expect(r.newest(), unsent, "Hyperliquid shows no transfer", "keeps looking")
		// The account is read again all the same.
		if r.x.Actions["spotSend"] != 0 || !slices.Equal(r.moved, []bool{false}) {
			t.Fatal("sent", r.moved)
		}
	})
}

// A restart before the signature sends nothing. A restart after it looks in the ledger
// and never sends again.
func TestRestartDuringOut(t *testing.T) {
	t.Run("before the order", func(t *testing.T) {
		r := newRig(t)
		r.fund(0.5, 100)
		hold := make(chan struct{})
		r.onStand = func() { <-hold }
		_, err := r.out(out)
		r.must(err)
		go func() { time.Sleep(50 * time.Millisecond); close(hold) }()
		r.restart()
		r.onStand = nil
		r.expect(r.newest(), cancelled, "Nothing was sent")
		if r.w.Count(fakewagyu.Create) != 0 {
			t.Fatal("an order was made")
		}
	})
	t.Run("before the signature", func(t *testing.T) {
		r := newRig(t)
		r.fund(0.5, 100)
		s := r.startOut()
		sig := r.wallet(s.ID, r.k, nil)
		r.restart()
		r.expect(r.newest(), cancelled, "Nothing was sent")
		if _, err := r.s.Sign(s.ID, sig); err == nil || r.x.Actions["spotSend"] != 0 || r.newest().Sign != nil {
			t.Fatal("a signature from before the restart passed")
		}
	})
	t.Run("after the send", func(t *testing.T) {
		r := newRig(t)
		r.fund(0.5, 100)
		s := r.startOut()
		sig := r.wallet(s.ID, r.k, nil)
		r.x.SetChaos(fakehl.Chaos{Lose: 1})
		r.blind.Store(true)
		_, err := r.s.Sign(s.ID, sig)
		r.must(err)
		r.state(sending)
		r.until("the send", func() bool { hxmr, _ := r.holding(); return hxmr == 0.4 })
		r.restart()
		r.x.SetChaos(fakehl.Chaos{})
		r.blind.Store(false)
		r.expect(r.newest(), sending, "Do not send it again")
		if !r.s.View().Busy {
			t.Fatal("another could be started")
		}
		r.after(ledgerEvery)
		r.expect(r.newest(), awaitingDeposit, "The HXMR left your account")
		if r.x.Actions["spotSend"] != 1 || !slices.Equal(r.moved, []bool{true}) {
			t.Fatal(r.x.Actions["spotSend"], r.moved)
		}
	})
}

// What Wagyu says after it has the HXMR tells the person who has the money and where to
// write.
func TestAfterTheHXMRLeft(t *testing.T) {
	for kind, says := range map[string]string{failed: "has not paid the Monero", refunded: "sent the HXMR back", "needs_review": "A person at Wagyu has to look",
		expired: "HXMR left your account", paused: "Wagyu has your 0.1 HXMR", actionRequired: "Wagyu has your 0.1 HXMR"} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t)
			r.fund(0.5, 100)
			r.sign(r.startOut().ID)
			r.over()
			s := r.see(func(o *wagyu.Order) {
				if kind == "needs_review" {
					o.Status, o.State = kind, wagyu.State{Kind: processing}
					return
				}
				o.State = wagyu.State{Kind: kind}
			})
			if !strings.Contains(text(s), says) || s.Support == (kind == refunded) || strings.Contains(text(s), "Nothing was sent") || s.OrderID == "" {
				t.Fatal(s.Support, text(s))
			}
			if want := []bool{true, false}; kind == refunded && !slices.Equal(r.moved, want) {
				t.Fatal("the books were not told that the HXMR came back:", r.moved)
			}
		})
	}
}

var back = InRequest{Amount: "0.5", Address: sub}

func TestIn(t *testing.T) {
	r := newRig(t)
	r.fund(0, 1000)
	if _, err := r.s.In(ctx, back); err == nil {
		t.Fatal("without a call")
	}
	r.call = 0.8
	for _, q := range []InRequest{{"0.81", sub}, {"0.004", sub}, {"0.5", ""}, {"0.5", standard[:94] + "Q"}, {"0.000000001", sub}} {
		if _, err := r.s.In(ctx, q); err == nil {
			t.Errorf("%+v passed", q)
		}
	}
	if r.w.Count(fakewagyu.Create) != 0 || r.s.Coming() {
		t.Fatal("something was made")
	}
	v, err := r.s.In(ctx, back)
	r.must(err)
	s := v.Orders[0]
	r.expect(s, awaitingDeposit, "Send the Monero", "also if the call has ended")
	if d := s.Deposit; d == nil || d.Address != fakewagyu.DepositTo || d.Amount != "0.5" || d.Symbol != "XMR" || d.QR == "" || d.Left < 1000 {
		t.Fatalf("%+v", s.Deposit)
	}
	if want := `{"asset":"xmr","direction":"deposit","toAddress":"` + r.mine + `","refundAddress":"` + sub + `"}`; r.w.Bodies()[0] != want {
		t.Fatal(r.w.Bodies())
	}
	if !r.s.Coming() || r.s.Summary().Kind != wagyu.Deposit {
		t.Fatal("Monero is coming")
	}
	if _, err := r.s.In(ctx, back); err == nil {
		t.Fatal("a second one at once")
	}
	if _, err := r.out(out); err == nil {
		t.Fatal("a withdrawal at the same time")
	}
	// The call ends, and the order goes on.
	r.call = 0
	s = r.see(func(o *wagyu.Order) { o.State = wagyu.State{Kind: processing} })
	r.expect(s, processing, "Wagyu has your Monero")
	if !r.s.Coming() || s.Deposit != nil {
		t.Fatal(s.Deposit)
	}
	s = r.see(func(o *wagyu.Order) { o.State, o.Output = wagyu.State{Kind: completed}, "500000000000" })
	r.expect(s, completed, "0.5 HXMR arrived", "worth about $150.00 now", "No price is promised")
	if r.s.Coming() || !slices.Equal(r.moved, []bool{false}) || strings.Contains(strings.ToLower(text(s)), "profit") {
		t.Fatal(r.moved, text(s))
	}
}

func TestInReadsBackSomethingElse(t *testing.T) {
	for name, change := range map[string]func(*wagyu.Order){
		"another account":   func(o *wagyu.Order) { o.ToAddress = "0x" + strings.Repeat("ab", 20) },
		"another direction": func(o *wagyu.Order) { o.Direction = wagyu.Withdraw },
		"another asset":     func(o *wagyu.Order) { o.Asset = "btc" },
		"another refund":    func(o *wagyu.Order) { o.RefundAddress = standard },
		"another deposit":   func(o *wagyu.Order) { o.DepositAddress = standard },
		"no deposit":        func(o *wagyu.Order) { o.DepositAddress = "" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fund(0, 1000)
			r.call = 1
			r.w.Change(change)
			v, err := r.s.In(ctx, back)
			r.must(err)
			s := v.Orders[0]
			if s.State != wrong || s.Deposit != nil || strings.Contains(text(s), fakewagyu.DepositTo) {
				t.Fatal(s.State, text(s))
			}
		})
	}
	// A lost answer: no address is shown, and nothing is asked again.
	r := newRig(t)
	r.fund(0, 1000)
	r.call = 1
	r.w.Fail(fakewagyu.Create, fakewagyu.Fault{Drop: true})
	v, err := r.s.In(ctx, back)
	r.must(err)
	r.expect(v.Orders[0], lost, "No address was shown")
	r.after(time.Hour)
	if r.w.Count(fakewagyu.Create) != 1 {
		t.Fatal("asked again")
	}
}

// Nothing is taken down for an account or an estimate other than the one that was shown.
func TestOutOnlyOnWhatWasShown(t *testing.T) {
	r := newRig(t)
	r.fund(2, 100)
	e, err := r.s.QuoteOut(ctx, out)
	r.must(err)
	more, _ := new(big.Int).SetString(e.Out, 10)
	more.Mul(more, big.NewInt(2))
	for want, q := range map[string]OutRequest{
		"not the one that was shown": {Amount: out.Amount, Address: out.Address, SeenOut: e.Out},
		"less than was shown":        {Amount: out.Amount, Address: out.Address, SeenAccount: e.Account, SeenOut: more.String()},
	} {
		if _, err := r.s.Out(ctx, q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if n := len(r.s.View().Orders); n != 0 {
		t.Fatal(n)
	}
}

// A ledger that cannot be read does not hold the standstill for good, and nothing claims
// that the HXMR did not leave.
func TestLostAnswerAndNoLedger(t *testing.T) {
	for name, end := range map[string]func(*rig){
		"after the time": func(r *rig) { r.ms.Add(ledgerFor.Milliseconds()) },
		"for a sale":     func(r *rig) { r.mu.Lock(); defer r.mu.Unlock(); r.sell = "sell" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fund(0.5, 100)
			s := r.startOut()
			sig := r.wallet(s.ID, r.k, nil)
			r.x.SetChaos(fakehl.Chaos{Lose: 1})
			r.blind.Store(true)
			_, err := r.s.Sign(s.ID, sig)
			r.must(err)
			r.state(sending)
			// The state says so before the request is under way.
			r.until("the send", func() bool { hxmr, _ := r.holding(); return hxmr == 0.4 })
			r.x.SetChaos(fakehl.Chaos{})
			end(r)
			r.over()
			r.expect(r.newest(), sending, "Do not send it again")
			// The account is read again, so that the bot trades on what it holds now.
			if !r.s.Leaving() || !r.s.View().Busy || !slices.Equal(r.moved, []bool{false}) {
				t.Fatal("it is not settled yet", r.moved)
			}
			r.blind.Store(false)
			r.after(ledgerEvery)
			r.expect(r.newest(), awaitingDeposit, "The HXMR left your account")
			if r.s.Leaving() || r.x.Actions["spotSend"] != 1 || !slices.Equal(r.moved, []bool{false, true}) {
				t.Fatal(r.x.Actions["spotSend"], r.moved)
			}
		})
	}
}

// A second page asks for the message before the first has signed, with a wallet on
// another chain. The first signature is still that of the account.
func TestTwoPagesSign(t *testing.T) {
	r := newRig(t)
	r.fund(0.5, 100)
	id := r.startOut().ID
	first := r.wallet(id, r.k, nil)
	_, err := r.s.Message(id, 1)
	r.must(err)
	_, err = r.s.Sign(id, first)
	r.must(err)
	r.over()
	r.expect(r.newest(), awaitingDeposit, "The HXMR left your account")
}

// Monero that goes back brings no HXMR, so it holds back no buying. The order stays the
// one that is unfinished.
func TestInGoingBack(t *testing.T) {
	for _, state := range []wagyu.State{{Kind: actionRequired, Action: "refund_address"}, {Kind: paused, Reason: "preparing_refund"}} {
		r := newRig(t)
		r.fund(0, 1000)
		r.call = 1
		_, err := r.s.In(ctx, back)
		r.must(err)
		r.see(func(o *wagyu.Order) { o.State = state })
		if r.s.Coming() || !r.s.View().Busy {
			t.Fatal(state, r.s.Coming())
		}
	}
}

// An account that the bot has left is not said to be hedged.
func TestInToAnAccountThatWasLeft(t *testing.T) {
	r := newRig(t)
	r.fund(0, 1000)
	r.call = 1
	_, err := r.s.In(ctx, back)
	r.must(err)
	r.mu.Lock()
	r.live = ""
	r.mu.Unlock()
	s := r.see(func(o *wagyu.Order) { o.State, o.Output = wagyu.State{Kind: completed}, "500000000000" })
	r.expect(s, completed, "0.5 HXMR arrived", "does not hedge or sell")
	if strings.Contains(text(s), "The bot hedges it") {
		t.Fatal(text(s))
	}
	if got := r.noted(); !slices.Equal(got, []string{"URGENT The Monero arrived as HXMR on an account that the bot no longer trades on. Look after it at Hyperliquid."}) {
		t.Fatal(got)
	}
}

// A state that the program does not know is not headed as a request of Wagyu's.
func TestUnknownState(t *testing.T) {
	r := newRig(t)
	r.fund(0.5, 100)
	r.sign(r.startOut().ID)
	r.over()
	r.expect(r.see(kind("something_new")), unknown, "a state that the bot does not know")
	r = newRig(t)
	r.fund(0, 1000)
	r.call = 1
	_, err := r.s.In(ctx, back)
	r.must(err)
	r.expect(r.see(kind("something_new")), unknown, "a state that the bot does not know")
}
