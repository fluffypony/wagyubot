package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Options is what the drain needs from the program around it.
type Options struct {
	Wagyu *wagyu.Client
	Store *store.Store
	// Plain makes text from outside safe to show: no control characters, at most n long.
	Plain func(text string, n int) string
	// Now is the bot's clock, in Unix ms.
	Now func() int64
	// Live returns the account of the live bot, or "".
	Live func() string
	// Note writes a line in the journal.
	Note func(ctx context.Context, level store.Level, text string)
	// Changed is told that there is something new to show.
	Changed func(ctx context.Context)
}

// Service is the drain. It is safe for concurrent use.
type Service struct {
	o      Options
	prover prover

	// work is held for each talk with Wagyu about an order, from the request to the writing
	// down of what came of it. Nobody holds it just to look.
	work sync.Mutex

	mu       sync.Mutex
	orders   []*record // the first made first
	trouble  map[int64]bool
	creating bool
	down     bool  // Wagyu did not answer the last read
	quiet    int64 // no reads before this time: Wagyu asked for it
	routes   []wagyu.Route
	routesAt int64
	rev      int64
}

// New returns the drain with the orders of earlier runs.
func New(o Options) (*Service, error) {
	s := &Service{o: o, trouble: map[int64]bool{}}
	ctx := context.Background()
	kept, err := o.Store.Orders(ctx)
	if err != nil {
		return nil, err
	}
	now := o.Now()
	for _, k := range kept {
		r := &record{}
		if err := json.Unmarshal(k.Data, r); err != nil {
			slog.Error("an order of the drain cannot be read", "number", k.ID, "err", err)
			continue
		}
		r.ID = k.ID
		// The program ended while an order was being made. Its address was never shown.
		if r.State == asking {
			r.enter(lost, now)
			if _, err := o.Store.SaveOrder(ctx, r.ID, r); err != nil {
				slog.Warn("writing an order", "err", err)
			}
		}
		s.orders = append(s.orders, r)
	}
	s.rev = now
	return s, nil
}

// Run follows the orders until ctx ends, whether anybody looks or not.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		s.follow(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// follow reads the orders that are due.
func (s *Service) follow(ctx context.Context) {
	now := s.o.Now()
	var due []int64
	s.mu.Lock()
	for _, r := range s.orders {
		if every := r.interval(now); every > 0 && now >= s.quiet && now-r.checked >= every.Milliseconds() {
			due = append(due, r.ID)
		}
	}
	s.mu.Unlock()
	for _, id := range due {
		s.work.Lock()
		s.check(ctx, id)
		s.work.Unlock()
	}
}

// get returns a copy of an order.
func (s *Service) get(id int64) (record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.index(id); i >= 0 {
		return *s.orders[i], true
	}
	return record{}, false
}

func (s *Service) index(id int64) int {
	return slices.IndexFunc(s.orders, func(r *record) bool { return r.ID == id })
}

// check reads an order at Wagyu and takes in what it says. The caller holds work.
func (s *Service) check(ctx context.Context, id int64) {
	r, ok := s.get(id)
	now := s.o.Now()
	s.mu.Lock()
	quiet := now < s.quiet
	s.mu.Unlock()
	if !ok || r.interval(now) == 0 || quiet {
		return
	}
	// Too late to show the address at all: nothing can have been sent to it.
	if r.State == checking && r.late(now) {
		r.enter(lost, now)
		s.keep(ctx, r)
		return
	}
	o, err := s.o.Wagyu.Order(ctx, r.OrderID, r.Session)
	if err != nil && ctx.Err() != nil {
		return
	}
	now = s.o.Now()
	r.checked = now
	var e *wagyu.Error
	trouble, down := false, false
	switch {
	case errors.As(err, &e) && e.Status == 409:
		r.Problem = "Wagyu says: " + s.o.Plain(e.Message, 300)
		r.enter(locked, now)
	case errors.As(err, &e) && e.Status == 429:
		s.mu.Lock()
		s.quiet = now + max(e.Retry, followEvery).Milliseconds()
		s.mu.Unlock()
		trouble = true
	case err != nil:
		trouble, down = true, e == nil || e.Status >= 500
	default:
		if what := r.differs(o, r.State == checking, now); what != "" {
			r.Problem = what
			r.enter(wrong, now)
		} else {
			r.take(o, now)
		}
	}
	s.mu.Lock()
	changed := s.down != down || s.trouble[id] != trouble
	s.down, s.trouble[id] = down, trouble
	s.mu.Unlock()
	if !s.keep(ctx, r) && changed {
		s.publish(ctx)
	}
}

// keep writes down what an order has become, tells the journal and the page what is new,
// and says whether anything was. The caller holds work.
func (s *Service) keep(ctx context.Context, r record) bool {
	old, _ := s.get(r.ID)
	a, _ := json.Marshal(old)
	b, _ := json.Marshal(r)
	if string(a) == string(b) {
		s.set(r) // for when it was last read
		return false
	}
	ctx = context.WithoutCancel(ctx)
	_, err := s.o.Store.SaveOrder(ctx, r.ID, r)
	if err != nil {
		slog.Warn("writing an order", "err", err)
		// Money follows what is shown, so no address is shown that the disk does not have.
		switch {
		case old.State == asking && r.State == checking:
			r.Problem = "The bot could not write the order to its disk."
			r.enter(lost, s.o.Now())
		case old.State == checking && r.State == awaitingDeposit:
			old.checked = r.checked
			s.set(old) // it is read again
			return false
		}
	}
	key, line, urgent := r.news(s.o.Live())
	tell := key != "" && key != r.Noted
	if tell {
		r.Noted = key
		if err == nil {
			if _, err := s.o.Store.SaveOrder(ctx, r.ID, r); err != nil {
				slog.Warn("writing an order", "err", err)
			}
		}
	}
	s.set(r)
	if tell {
		level := store.Notice
		if urgent {
			level = store.Urgent
		}
		s.o.Note(ctx, level, line)
	}
	s.publish(ctx)
	return true
}

func (s *Service) set(r record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.index(r.ID); i >= 0 {
		s.orders[i] = &r
	}
}

func (s *Service) publish(ctx context.Context) {
	s.mu.Lock()
	s.rev = max(s.rev+1, s.o.Now())
	s.mu.Unlock()
	s.o.Changed(ctx)
}

// Summary is what everybody may know about the drain: that there is an order, how far it
// is and whether a person has to act. It names no coin, number or address.
type Summary struct {
	State string `json:"state"` // of the newest order that goes on, or else of the newest one
	Since int64  `json:"since"`
	Open  bool   `json:"open,omitempty"`  // something can still happen
	Needs bool   `json:"needs,omitempty"` // a person has to act
	Rev   int64  `json:"rev"`             // grows with every change
}

// Summary returns it, or nil while there has been no order.
func (s *Service) Summary() *Summary {
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.orders) == 0 {
		return nil
	}
	m := &Summary{Rev: s.rev}
	first := s.orders[len(s.orders)-1]
	for _, r := range slices.Backward(s.orders) {
		if r.unfinished(now) && !m.Open {
			first, m.Open = r, true
		}
		m.Needs = m.Needs || r.needs(now)
	}
	m.State, m.Since = first.State, first.Since
	return m
}

// to is the account that the USDC goes to, and whether it is the account of the live bot.
func (s *Service) to() (string, bool) {
	if a, err := account(s.o.Live()); err == nil {
		return a, true
	}
	return s.prover.account(), false
}

var errNoAccount = errors.New("first show the bot which account is yours")

// Challenge makes the text that the wallet of an account signs to show that it is the
// person's.
func (s *Service) Challenge(address string) (string, error) {
	return s.prover.challenge(address, time.UnixMilli(s.o.Now()))
}

// Prove takes the wallet's signature of the text.
func (s *Service) Prove(signature string) error {
	return s.prover.prove(signature, time.UnixMilli(s.o.Now()))
}

// Choose is told which account the person chose, so that a proof of another one ends.
func (s *Service) Choose(address string) {
	s.prover.choose(strings.ToLower(strings.TrimSpace(address)))
}

// View is what the drain's page shows.
type View struct {
	Account string  `json:"account,omitempty"` // where the USDC goes, "" while nothing shows whose it is
	Live    bool    `json:"live,omitempty"`    // it is the account of the live bot
	Chains  []Chain `json:"chains"`
	Coins   []Coin  `json:"coins"`
	Orders  []Shown `json:"orders"`         // the newest first
	Busy    bool    `json:"busy,omitempty"` // an order is unfinished, so there can be no other
	Down    bool    `json:"down,omitempty"` // Wagyu does not answer
}

// View returns what the page shows now.
func (s *Service) View() View {
	to, live := s.to()
	liveAccount := ""
	if live {
		liveAccount = to
	}
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	v := View{Account: to, Live: live, Chains: chains, Coins: listed, Orders: []Shown{}, Down: s.down, Busy: s.creating}
	for _, r := range slices.Backward(s.orders) {
		v.Orders = append(v.Orders, r.shown(now, liveAccount, s.trouble[r.ID]))
		v.Busy = v.Busy || r.unfinished(now)
	}
	return v
}

// Request names a coin and how much of it, as a person typed it.
type Request struct {
	Chain   int64  `json:"chain"`
	Address string `json:"address"`
	Amount  string `json:"amount"`
}

// Estimate is what a swap would bring, by a quote that nobody guarantees.
type Estimate struct {
	Coin    Coin   `json:"coin"`
	Amount  string `json:"amount"` // as it would be sent
	Account string `json:"account"`
	USD     string `json:"usd,omitempty"` // what goes in is worth
	USDC    string `json:"usdc"`          // about what arrives
	Cost    string `json:"cost,omitempty"`
	Percent string `json:"percent,omitempty"`
	Dear    bool   `json:"dear,omitempty"` // it costs more than one part in twenty
	Time    string `json:"time"`
	Refuse  string `json:"refuse,omitempty"` // why the bot makes no order for this

	swap     wagyu.Swap
	expected string
}

const dearPercent = 5

// Quote says what a swap would bring now.
func (s *Service) Quote(ctx context.Context, q Request) (*Estimate, error) {
	to, _ := s.to()
	if to == "" {
		return nil, errNoAccount
	}
	coin, err := s.Coin(ctx, q.Chain, q.Address)
	if err != nil {
		return nil, err
	}
	n, err := parseAmount(q.Amount, coin.Decimals)
	if err != nil {
		return nil, err
	}
	swap := wagyu.Swap{FromChain: coin.Chain, ToChain: wagyu.Hyperliquid, FromToken: coin.Address, ToToken: wagyu.USDC, Amount: n.String(), To: to}
	quote, err := s.o.Wagyu.Quote(ctx, swap)
	if err != nil {
		return nil, plainly(err, s.o.Plain)
	}
	e := &Estimate{Coin: coin, Amount: amount(swap.Amount, coin), Account: to, USDC: usdc(quote.ToAmount), swap: swap, expected: quote.ToAmount}
	if err := e.weigh(quote); err != nil {
		return nil, err
	}
	e.Time = s.usual(ctx, swap)
	return e, nil
}

// weigh adds what the swap costs, and whether the bot makes an order for it at all.
func (e *Estimate) weigh(q *wagyu.Quote) error {
	least := dollars(q.MinDepositUSD.String())
	if least == nil {
		return errors.New("Wagyu sent a quote that the bot cannot read")
	}
	in := dollars(q.FromAmountUSD)
	if in == nil || in.Sign() == 0 {
		e.Refuse = "Wagyu gives no price for this coin, so the bot cannot tell what the swap would cost. It makes no order for it."
		return nil
	}
	cost := new(big.Rat).Sub(in, inUSDC(q.ToAmount))
	if cost.Sign() < 0 {
		cost.SetInt64(0)
	}
	percent := new(big.Rat).Quo(new(big.Rat).Mul(cost, big.NewRat(100, 1)), in)
	e.USD, e.Cost, e.Percent = in.FloatString(2), cost.FloatString(2), percent.FloatString(1)
	e.Dear = percent.Cmp(big.NewRat(dearPercent, 1)) > 0
	if in.Cmp(least) < 0 {
		e.Refuse = fmt.Sprintf("This is worth about $%s. Wagyu takes a deposit only when it is worth $%s or more.", e.USD, q.MinDepositUSD)
	}
	return nil
}

// routesFor is how long the list of usual times is good for.
const routesFor = 10 * time.Minute

// usual says how long swaps like this have taken.
func (s *Service) usual(ctx context.Context, swap wagyu.Swap) string {
	now := s.o.Now()
	s.mu.Lock()
	routes, fresh := s.routes, s.routes != nil && now-s.routesAt < routesFor.Milliseconds()
	s.mu.Unlock()
	if !fresh {
		if l, err := s.o.Wagyu.Routes(ctx); err == nil {
			routes = l
			s.mu.Lock()
			s.routes, s.routesAt = l, now
			s.mu.Unlock()
		}
	}
	for _, r := range routes {
		if r.FromChain == swap.FromChain && sameAddress(swap.FromChain, r.FromToken, swap.FromToken) &&
			r.ToChain == swap.ToChain && strings.EqualFold(r.ToToken, swap.ToToken) && r.Median > 0 {
			if r.Median < 90 {
				return "Swaps like this usually take about a minute."
			}
			return fmt.Sprintf("Swaps like this usually take about %.0f minutes.", r.Median/60)
		}
	}
	return "Wagyu has no figure for how long this takes."
}

// createWithin is how long Wagyu gets to make an order.
const createWithin = 20 * time.Second

// Order makes one order. It runs when a person asks and never again by itself: Wagyu has
// no way to make a second request harmless. An error means that nothing was asked of
// Wagyu; whatever became of an order that was asked for is in the view.
func (s *Service) Order(ctx context.Context, q Request) (View, error) {
	busy := errors.New("there is an unfinished order; it has to end before the next one")
	s.mu.Lock()
	if s.creating {
		s.mu.Unlock()
		return View{}, errors.New("an order is being made; wait for it")
	}
	s.creating = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.creating = false
		s.mu.Unlock()
	}()
	s.work.Lock()
	defer s.work.Unlock()

	now := s.o.Now()
	s.mu.Lock()
	unfinished := slices.ContainsFunc(s.orders, func(r *record) bool { return r.unfinished(now) })
	s.mu.Unlock()
	if unfinished {
		return View{}, busy
	}
	e, err := s.Quote(ctx, q)
	if err != nil {
		return View{}, err
	}
	if e.Refuse != "" {
		return View{}, errors.New(e.Refuse)
	}

	// What is asked for is on the disk before Wagyu hears of it.
	r := record{State: asking, Made: now, Since: now, Swap: e.swap, Coin: e.Coin, Expected: e.expected}
	if r.ID, err = s.o.Store.SaveOrder(context.WithoutCancel(ctx), 0, r); err != nil {
		slog.Warn("writing an order", "err", err)
		return View{}, errors.New("the bot cannot write to its disk, so it made no order")
	}
	s.mu.Lock()
	first := r
	s.orders = append(s.orders, &first)
	s.mu.Unlock()
	s.publish(ctx)

	// A page that is closed now does not stop the request halfway.
	ctx = context.WithoutCancel(ctx)
	within, cancel := context.WithTimeout(ctx, createWithin)
	made, err := s.o.Wagyu.Create(within, e.swap)
	cancel()
	now = s.o.Now()
	var refusal *wagyu.Error
	switch {
	case errors.As(err, &refusal) && refusal.Refused():
		r.Problem = plainly(err, s.o.Plain).Error() + "."
		r.enter(refused, now)
	case err != nil || !made.Valid() || !formed(e.swap.FromChain, made.DepositAddress):
		r.enter(lost, now)
	default:
		r.OrderID, r.Session, r.Address, r.Expires = made.OrderID, made.Session, made.DepositAddress, made.Ends().UnixMilli()
		r.enter(checking, now)
	}
	s.keep(ctx, r)
	s.check(ctx, r.ID) // reads a new order back before anybody sees its address
	return s.View(), nil
}

// refundWithin is how long Wagyu gets to take a refund address.
const refundWithin = 20 * time.Second

// Refund gives Wagyu the address that it asks for, to send a deposit back to.
func (s *Service) Refund(ctx context.Context, id int64, address string) (View, error) {
	s.work.Lock()
	defer s.work.Unlock()
	r, ok := s.get(id)
	if !ok || r.State != actionRequired || r.Read == nil || r.Read.State.Action != "refund_address" {
		return View{}, errors.New("this order does not ask for a refund address now")
	}
	chain := r.refundChain()
	if address = strings.TrimSpace(address); !formed(chain, address) {
		return View{}, fmt.Errorf("that is not an address on %s", chainName(chain))
	}
	within, cancel := context.WithTimeout(context.WithoutCancel(ctx), refundWithin)
	err := s.o.Wagyu.Refund(within, r.OrderID, r.Session, address)
	cancel()
	// Whatever the answer was, the order says what Wagyu has now.
	s.check(context.WithoutCancel(ctx), id)
	if err != nil {
		return View{}, plainly(err, s.o.Plain)
	}
	return s.View(), nil
}

// plainly says what went wrong with a request to Wagyu in words for a person.
func plainly(err error, plain func(string, int) string) error {
	var e *wagyu.Error
	switch {
	case errors.As(err, &e) && e.Status == 429:
		return errors.New("Wagyu has had too many requests; wait a minute and try again")
	case errors.As(err, &e) && e.Code == "no_route":
		return errors.New("Wagyu has no route for this coin right now")
	case errors.As(err, &e) && e.Status < 500 && e.Message != "":
		return errors.New("Wagyu says: " + strings.TrimSuffix(plain(e.Message, 300), "."))
	case errors.Is(err, context.Canceled):
		return err
	}
	return errors.New("Wagyu does not answer right now; try again in a moment")
}
