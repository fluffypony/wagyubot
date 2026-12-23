package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// actionLife is how long an order may travel before the exchange must ignore it.
// pause is the time we give the exchange to show the last fills.
var (
	actionLife = 5 * time.Second
	pause      = time.Second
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

	mu   sync.Mutex
	sent time.Time // when the last action left
	busy sync.WaitGroup
}

// NewWire connects an API wallet key to the account it was approved for.
func NewWire(ctx context.Context, c *hl.Client, key *hl.Key, account string, g strategy.Grids, mark string, post func(feed.Raw)) *Wire {
	x := hl.NewExchange(c, key)
	x.TTL = actionLife
	return &Wire{ctx: ctx, client: c, x: x, account: strings.ToLower(account), grids: g, mark: mark, post: post}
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
	w.mu.Unlock()
	w.busy.Go(func() {
		ctx, stop := context.WithTimeout(w.ctx, 10*time.Second)
		defer stop()
		out, err := do(ctx)
		var refused *hl.Refused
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

// assetOf reads the market from the slot letter that every cloid of ours carries.
func (w *Wire) assetOf(cloid string) int {
	if slotOf(cloid) == 'h' {
		return w.grids.Perp.Asset
	}
	return w.grids.Spot.Asset
}

// slotOf is the first letter of the slot: 4 bytes of prefix, 1 of account, then the slot.
func slotOf(cloid string) byte {
	var b byte
	if len(cloid) >= 14 {
		_, _ = fmt.Sscanf(cloid[12:14], "%02x", &b)
	}
	return b
}

// Sync implements Outbox.
func (w *Wire) Sync(since, paid int64) {
	w.busy.Go(func() {
		for wait := time.Second; w.ctx.Err() == nil; wait = min(2*wait, 30*time.Second) {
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
	if _, err := w.CancelAll(ctx); err != nil {
		return core.AccountEvent{}, err
	}
	// Orders that are still travelling may rest after this. Wait until none can.
	w.mu.Lock()
	quiet := time.Until(w.sent.Add(actionLife + pause))
	w.mu.Unlock()
	w.sleep(max(quiet, 0))
	for {
		n, err := w.CancelAll(ctx)
		if err != nil {
			return core.AccountEvent{}, err
		}
		w.sleep(pause)
		if n == 0 {
			break
		}
	}
	e, _, err := w.read(ctx)
	if err != nil {
		return e, err
	}
	fills, err := w.client.FillsSince(ctx, w.account, since)
	if err != nil {
		return e, err
	}
	for _, f := range fills {
		if f.Coin == core.HXMR || f.Coin == core.XMR {
			e.Fills = append(e.Fills, feed.Fill(f))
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

// CancelAll cancels every order the bot left on the exchange and says how many.
func (w *Wire) CancelAll(ctx context.Context) (int, error) {
	open, err := w.client.OpenOrders(ctx, w.account)
	if err != nil {
		return 0, err
	}
	var ids []string
	for _, o := range open {
		if strings.HasPrefix(o.Cloid, w.mark) {
			ids = append(ids, o.Cloid)
		}
	}
	if len(ids) == 0 {
		return 0, nil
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
// the exchange shows none, or until the context ends.
func (w *Wire) Clear(ctx context.Context) error {
	last := errors.New("the exchange still shows some")
	for wait := pause / 2; ; wait = min(2*wait, 4*pause) {
		n, err := w.CancelAll(ctx)
		if err == nil && n == 0 {
			return nil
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
	w.busy.Go(func() {
		ctx, stop := context.WithTimeout(w.ctx, 20*time.Second)
		defer stop()
		e, volume, err := w.read(ctx)
		if err != nil {
			slog.Warn("cannot check the account", "err", err)
			return
		}
		e.Check = true
		w.say("own.account", e)
		if volume >= switchFrom {
			if err := w.x.ScheduleCancel(ctx, w.client.Now().Add(switchIn)); err != nil {
				slog.Warn("the exchange did not take the dead man's switch", "err", err)
			}
		}
	})
}

// read returns the account as the exchange sees it, and how much it has ever traded.
func (w *Wire) read(ctx context.Context) (core.AccountEvent, float64, error) {
	var e core.AccountEvent
	var spot []hl.SpotBalance
	var perp hl.PerpState
	var g sync.WaitGroup
	var err1, err2 error
	g.Go(func() { spot, err1 = w.client.SpotBalances(ctx, w.account) }) // together, so that they show the same moment
	g.Go(func() { perp, err2 = w.client.PerpState(ctx, w.account) })
	g.Wait()
	if err := errors.Join(err1, err2); err != nil {
		return e, 0, err
	}
	e.Time, e.Balance = perp.Time, Balance(spot, perp, w.grids.Spot.Token)
	fees, err := w.client.UserFees(ctx, w.account)
	if err != nil {
		return e, 0, err
	}
	e.Fees = core.Fees{SpotMaker: fees.SpotMaker.F(), SpotTaker: fees.SpotTaker.F(), PerpMaker: fees.PerpMaker.F(), PerpTaker: fees.PerpTaker.F()}
	quota, err := w.client.UserRateLimit(ctx, w.account)
	e.Quota = quota.Cap - quota.Used
	return e, quota.Volume.F(), err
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
