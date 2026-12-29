package live

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// actionLife is how long an order may travel before the exchange must ignore it.
// pause is the time we give the exchange to show the last fills.
// probeEvery is how often we try the key when there is nothing to send.
var (
	actionLife = 5 * time.Second
	pause      = time.Second
	probeEvery = time.Hour
)

// Wire sends orders to Hyperliquid and reads the account. Every method returns at
// once; the answers come back through post.
type Wire struct {
	ctx     context.Context
	client  *hl.Client
	x       *hl.Exchange
	account string
	grids   strategy.Grids
	mark    string // how our order IDs start
	post    func(feed.Raw)

	mu    sync.Mutex
	sent  time.Time // when the last action left, of this bot or of one that died before it
	tried time.Time // when we last saw whether the exchange takes our key
	open  int       // actions that have no answer yet
	lost  time.Time // when the last one left that never got a clear answer
	busy  sync.WaitGroup

	switching sync.Mutex   // held while the dead man's switch is set or removed
	armed     bool         // we have set it
	cleared   bool         // the orders are down for good, so it is not set again
	naps      atomic.Int64 // sleeps of the computer; a check that began before one sets no switch
}

// ErrKey means that the exchange does not know the key that we sign with.
var ErrKey = errors.New("Hyperliquid does not accept the bot's key")

// keyless reports whether a refusal means that.
func keyless(why string) bool {
	why = strings.ToLower(why)
	return strings.Contains(why, "does not exist") || strings.Contains(why, "not approved")
}

// NewWire connects an API wallet key to the account it was approved for.
func NewWire(ctx context.Context, c *hl.Client, key *hl.Key, account string, g strategy.Grids, mark string, post func(feed.Raw)) *Wire {
	x := hl.NewExchange(c, key)
	x.TTL = actionLife
	return &Wire{ctx: ctx, client: c, x: x, account: strings.ToLower(account), grids: g, mark: mark, post: post, sent: time.Now(), lost: time.Now()}
}

func (w *Wire) say(src string, v any) {
	d, err := json.Marshal(v)
	if err != nil {
		slog.Error("cannot encode", "src", src, "err", err)
		return
	}
	w.post(feed.Raw{T: time.Now().UnixMilli(), Src: src, Data: d})
}

func (w *Wire) market(coin string) hl.Market {
	if coin == core.HXMR {
		return w.grids.Spot
	}
	return w.grids.Perp
}

func (w *Wire) order(o *core.Order) hl.Order {
	return hl.Order{Market: w.market(o.Coin), Buy: o.Side == core.Buy, Px: o.Px, Sz: o.Sz, Tif: o.Tif, ReduceOnly: o.ReduceOnly, Cloid: o.Cloid}
}

// Act implements Outbox. Cancels, changes and new orders travel side by side, since
// the engine never has two actions for one order on the way.
func (w *Wire) Act(acts []core.Action) {
	var places, changes []hl.Order
	var cancels []string
	for _, a := range acts {
		switch {
		case a.Place != nil:
			places = append(places, w.order(a.Place))
		case a.Modify != nil:
			changes = append(changes, w.order(a.Modify))
		case a.Cancel != "":
			cancels = append(cancels, a.Cancel)
		}
	}
	if len(cancels) > 0 {
		w.send(cancels, func(ctx context.Context) ([]core.OrderAnswer, error) { return w.cancel(ctx, cancels) })
	}
	for _, g := range []struct {
		orders []hl.Order
		do     func(context.Context, []hl.Order) ([]hl.OrderResult, error)
	}{{places, w.x.Place}, {changes, w.x.Modify}} {
		if len(g.orders) == 0 {
			continue
		}
		ids := make([]string, len(g.orders))
		for i, o := range g.orders {
			ids[i] = o.Cloid
		}
		w.send(ids, func(ctx context.Context) ([]core.OrderAnswer, error) {
			res, err := g.do(ctx, g.orders)
			out := make([]core.OrderAnswer, len(res))
			for i, r := range res {
				out[i] = answer(ids[i], r)
			}
			return out, err
		})
	}
}

func answer(cloid string, r hl.OrderResult) core.OrderAnswer {
	a := core.OrderAnswer{Cloid: cloid, Oid: r.Oid, Filled: r.Filled, Status: "open"}
	switch {
	case r.Err != nil && gone(r.Err):
		a.Status = "gone"
	case r.Err != nil && strings.Contains(r.Err.Error(), "could not immediately match"):
		a.Status = "done" // an IOC order that found nothing
	case r.Err != nil:
		a.Status = "rejected: " + r.Err.Error()
	case r.Filled > 0:
		a.Status = "done"
	}
	return a
}

func gone(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "already canceled") || strings.Contains(s, "canceled or filled")
}

func (w *Wire) send(ids []string, do func(context.Context) ([]core.OrderAnswer, error)) {
	w.mu.Lock()
	w.sent = time.Now()
	w.tried = w.sent
	w.open++
	left := w.sent
	w.mu.Unlock()
	w.busy.Go(func() {
		ctx, stop := context.WithTimeout(w.ctx, 10*time.Second)
		defer stop()
		out, err := do(ctx)
		var refused *hl.Refused
		w.mu.Lock()
		w.open--
		if err != nil && !errors.As(err, &refused) && !errors.Is(err, hl.ErrRateLimited) && left.After(w.lost) {
			w.lost = left
		}
		w.mu.Unlock()
		switch {
		case w.ctx.Err() != nil:
			return
		case errors.As(err, &refused), errors.Is(err, hl.ErrRateLimited):
			// Nothing in the batch was executed.
			out = nil
			for _, id := range ids {
				out = append(out, core.OrderAnswer{Cloid: id, Status: "rejected: " + err.Error()})
			}
		case err != nil:
			slog.Warn("no clear answer from the exchange", "err", err)
			w.say("own.answer", core.AnswerEvent{Error: err.Error()})
			return
		}
		for _, a := range out {
			if strings.HasPrefix(a.Status, "rejected") {
				slog.Info("order refused", "cloid", a.Cloid, "why", a.Status)
			}
		}
		w.say("own.answer", core.AnswerEvent{Orders: out})
	})
}

func (w *Wire) cancel(ctx context.Context, cloids []string) ([]core.OrderAnswer, error) {
	refs := make([]hl.CancelRef, len(cloids))
	for i, c := range cloids {
		refs[i] = hl.CancelRef{Asset: w.assetOf(c), Cloid: c}
	}
	errs, err := w.x.Cancel(ctx, refs)
	var no *hl.Refused
	if errors.As(err, &no) && keyless(no.Why) {
		err = fmt.Errorf("%w: %w", ErrKey, err)
	}
	if err != nil {
		return nil, err
	}
	out := make([]core.OrderAnswer, len(cloids))
	for i, c := range cloids {
		out[i] = core.OrderAnswer{Cloid: c, Status: "done"}
		if errs[i] != nil {
			out[i] = answer(c, hl.OrderResult{Err: errs[i]})
		}
	}
	return out, nil
}

// probe asks for the cancel of an order that never was. What the exchange says to that
// shows whether it takes our key.
func (w *Wire) probe(ctx context.Context) error {
	w.mu.Lock()
	w.tried = time.Now()
	w.mu.Unlock()
	_, err := w.cancel(ctx, []string{w.mark + strings.Repeat("0", 24)})
	return err
}

// assetOf reads the market from the slot that every cloid of ours carries.
func (w *Wire) assetOf(cloid string) int {
	if slotOf(cloid) == "h" {
		return w.grids.Perp.Asset
	}
	return w.grids.Spot.Asset
}

// slotOf reads the slot: it follows 4 bytes of prefix and 1 of account, and has 3.
func slotOf(cloid string) string {
	if len(cloid) < 18 {
		return ""
	}
	b, _ := hex.DecodeString(cloid[12:18])
	return strings.TrimRight(string(b), "\x00")
}

// Sync implements Outbox.
func (w *Wire) Sync(since, paid int64) {
	w.busy.Go(func() {
		for wait := time.Second; w.ctx.Err() == nil; wait = min(2*wait, 10*time.Second) {
			e, err := w.sync(since, paid)
			if err == nil {
				w.say("own.account", e)
				return
			}
			if w.ctx.Err() == nil {
				slog.Warn("cannot read the account yet", "err", err, "retry", wait)
			}
			w.sleep(wait)
		}
	})
}

func (w *Wire) sleep(d time.Duration) {
	select {
	case <-w.ctx.Done():
	case <-time.After(d):
	}
}

func (w *Wire) sync(since, paid int64) (core.AccountEvent, error) {
	ctx, stop := context.WithTimeout(w.ctx, time.Minute)
	defer stop()
	n, err := w.CancelAll(ctx)
	if n == 0 && err == nil {
		err = w.probe(ctx)
	}
	refused := errors.Is(err, ErrKey) // then nobody can take them down, and we only read
	if err != nil && !refused {
		return core.AccountEvent{}, err
	}
	if !refused {
		// Orders that are still travelling may rest after this. Wait until none can.
		w.mu.Lock()
		quiet := time.Until(w.sent.Add(actionLife + pause))
		w.mu.Unlock()
		w.sleep(max(quiet, 0))
		for n = 1; n > 0; {
			if n, err = w.CancelAll(ctx); err != nil {
				return core.AccountEvent{}, err
			}
			w.sleep(pause)
		}
	}
	e, _, err := w.read(ctx)
	if err != nil {
		return e, err
	}
	// Two looks in a row must show the same, or the price has moved within one of them.
	// A market that never rests gets ten tries, and the last two must then be as close as
	// the check of every minute asks.
	near := false
	for range 10 {
		b, at, err := w.holds(ctx)
		if err != nil {
			return e, err
		}
		near = agree(b, e.Balance)
		if math.Abs(b.USDC-e.Balance.USDC) < 0.001 && b.HXMR == e.Balance.HXMR && b.Perp == e.Balance.Perp {
			break
		}
		e.Balance, e.Time = b, at
	}
	if !near {
		return e, errors.New("the account changes too fast to be read")
	}
	if e.Refused = refused; refused {
		if e.Open, err = w.ours(ctx); err != nil {
			return e, err
		}
	}
	fills, err := w.client.FillsSince(ctx, w.account, since)
	if err != nil {
		return e, err
	}
	for _, f := range fills {
		if (f.Coin == core.HXMR || f.Coin == core.XMR) && f.Time <= e.Time { // a later one is not in the balance yet
			e.Fills = append(e.Fills, feed.Fill(f, w.account))
		}
	}
	payments, err := w.client.FundingSince(ctx, w.account, paid+1)
	for _, f := range payments {
		if f.Coin == core.XMR && f.Time <= e.Time { // a later one is not in the balance yet
			e.Funding += f.USDC.F()
		}
	}
	return e, err
}

// ours lists the orders that the bot has at the exchange.
func (w *Wire) ours(ctx context.Context) (out []core.Resting, err error) {
	open, err := w.client.OpenOrders(ctx, w.account)
	for _, o := range open {
		if !strings.HasPrefix(o.Cloid, w.mark) {
			continue
		}
		r := core.Resting{Oid: o.Oid, Order: core.Order{Slot: slotOf(o.Cloid), Coin: o.Coin, Side: core.Buy, Px: o.LimitPx.F(), Sz: o.Sz.F(), Tif: core.PostOnly, Cloid: o.Cloid}}
		if o.Side == "A" {
			r.Side = core.Sell
		}
		out = append(out, r)
	}
	return out, err
}

// CancelAll cancels every order the bot left on the exchange and says how many.
func (w *Wire) CancelAll(ctx context.Context) (int, error) {
	open, err := w.ours(ctx)
	if err != nil || len(open) == 0 {
		return 0, err
	}
	var ids []string
	for _, o := range open {
		ids = append(ids, o.Cloid)
	}
	out, err := w.cancel(ctx, ids)
	for _, a := range out {
		if strings.HasPrefix(a.Status, "rejected") {
			return len(ids), errors.New(a.Status)
		}
	}
	return len(ids), err
}

// Clear takes down every order that the bot left on the exchange. It tries again until
// the exchange shows none, or until the context ends. When the exchange does not take
// our key it gives up at once, with ErrKey.
func (w *Wire) Clear(ctx context.Context) error {
	last := errors.New("the exchange still shows some")
	for wait := pause / 2; ; wait = min(2*wait, 4*pause) {
		n, err := w.CancelAll(ctx)
		if err == nil && n == 0 {
			w.disarm(ctx)
		}
		if err == nil && n == 0 || errors.Is(err, ErrKey) {
			return err
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("cannot take the orders down yet", "err", err)
			last = err
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(wait):
		}
	}
}

// The exchange cancels all orders of an account that goes silent, if the account asks
// for it and has traded this much.
const (
	switchFrom = 1_000_000 // USD
	switchIn   = 3 * time.Minute
)

// Check implements Outbox.
func (w *Wire) Check() {
	naps := w.naps.Load()
	w.busy.Go(func() {
		ctx, stop := context.WithTimeout(w.ctx, 20*time.Second)
		defer stop()
		e, volume, err := w.read(ctx)
		if err != nil {
			slog.Warn("cannot check the account", "err", err)
			return
		}
		e.Check = true
		w.mu.Lock()
		idle := time.Since(w.tried)
		w.mu.Unlock()
		// A bot that has nothing to do would learn only when it must sell that it cannot.
		if idle > probeEvery {
			e.Refused = errors.Is(w.probe(ctx), ErrKey)
		}
		w.say("own.account", e)
		if volume >= switchFrom {
			w.arm(ctx, naps)
		}
	})
}

func (w *Wire) arm(ctx context.Context, naps int64) {
	w.switching.Lock()
	defer w.switching.Unlock()
	if w.cleared || w.naps.Load() != naps {
		return
	}
	w.armed = true // also when the answer gets lost
	if err := w.x.ScheduleCancel(ctx, w.client.Now().Add(switchIn)); err != nil {
		slog.Warn("the exchange did not take the dead man's switch", "err", err)
	}
}

// stays is what the log says about a switch that nobody could remove.
const stays = "cannot remove the dead man's switch, so it may still cancel all orders of the account"

// disarm removes the switch after a clean end. Left alone it would still fire, and
// cancel the orders that the user has placed by hand. A run that crashed may have set
// it, so this one asks even if it did not; the exchange refuses that to a small account,
// which has no switch.
func (w *Wire) disarm(ctx context.Context) {
	w.switching.Lock()
	defer w.switching.Unlock()
	w.cleared = true
	if err := w.x.ScheduleCancel(ctx, time.Time{}); err != nil {
		level := slog.LevelDebug
		if w.armed {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, stays, "err", err)
	}
}

// Settled reports whether no action can still arrive at the exchange: each one has
// had a clear answer or left too long ago. What rests there then is what it shows.
func (w *Wire) Settled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	last := w.lost
	if w.open > 0 {
		last = w.sent
	}
	return time.Since(last) > actionLife+pause
}

// Unarm removes the switch before the computer sleeps, once the orders are down. It
// would fire during the sleep and cancel the orders that the user has placed by hand.
// The next Check sets it again.
func (w *Wire) Unarm(ctx context.Context) {
	w.naps.Add(1)
	for !w.switching.TryLock() { // a check may hold it for as long as the network is slow
		select {
		case <-ctx.Done():
			slog.Warn(stays, "err", ctx.Err())
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer w.switching.Unlock()
	if !w.armed {
		return
	}
	if err := w.x.ScheduleCancel(ctx, time.Time{}); err != nil {
		slog.Warn(stays, "err", err)
		return
	}
	w.armed = false
}

// read returns the account as the exchange sees it, and how much it has ever traded.
func (w *Wire) read(ctx context.Context) (core.AccountEvent, float64, error) {
	var e core.AccountEvent
	var err error
	if e.Balance, e.Time, err = w.holds(ctx); err != nil {
		return e, 0, err
	}
	fees, err := w.client.UserFees(ctx, w.account)
	if err != nil {
		return e, 0, err
	}
	e.Fees = core.Fees{SpotMaker: fees.SpotMaker.F(), SpotTaker: fees.SpotTaker.F(), PerpMaker: fees.PerpMaker.F(), PerpTaker: fees.PerpTaker.F()}
	quota, err := w.client.UserRateLimit(ctx, w.account)
	e.Quota = quota.Cap - quota.Used
	return e, quota.Volume.F(), err
}

// holds reads what is in the account, and when that was. It takes two answers. When the
// price moves between them, the cash is wrong by what the hedge gained in that moment.
func (w *Wire) holds(ctx context.Context) (core.Balance, int64, error) {
	var spot []hl.SpotBalance
	var perp hl.PerpState
	var g sync.WaitGroup
	var err1, err2 error
	g.Go(func() { spot, err1 = w.client.SpotBalances(ctx, w.account) })
	g.Go(func() { perp, err2 = w.client.PerpState(ctx, w.account) })
	g.Wait()
	return Balance(spot, perp, w.grids.Spot.Token), perp.Time, errors.Join(err1, err2)
}

// Holds asks the exchange what is in the account now.
func (w *Wire) Holds(ctx context.Context) (core.Balance, error) {
	b, _, err := w.holds(ctx)
	return b, err
}

// Balance reads a unified account. The USDC there includes the open profit of all
// perps, which we count apart.
func Balance(spot []hl.SpotBalance, perp hl.PerpState, hxmr int) core.Balance {
	var b core.Balance
	for _, t := range spot {
		switch t.Token {
		case 0:
			b.USDC = t.Total.F()
		case hxmr:
			b.HXMR = t.Total.F()
		}
	}
	for _, p := range perp.Positions {
		b.USDC -= p.Unrealized.F()
		if p.Coin == core.XMR {
			b.Perp, b.PerpEntry = p.Size.F(), p.EntryPx.F()
		}
	}
	return b
}

// Wait blocks until every request has its answer.
func (w *Wire) Wait() { w.busy.Wait() }
