package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fluffypony/wagyubot/internal/hl"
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
	// Note writes a line in the journal and waits until the disk has it.
	Note func(ctx context.Context, level store.Level, text string) error
	// Changed is told that there is something new to show.
	Changed func(ctx context.Context)
	// Least is what an account must hold before the bot can go live, in dollars.
	Least int64

	// What follows is for the bridge, where the HXMR of the live account is at stake.

	// Exchange is Hyperliquid, which takes the transfer that a person signs.
	Exchange *hl.Client
	// Holds says what the live account holds.
	Holds func() Holdings
	// Call is the most Monero that a standing call asks for, or 0.
	Call func() float64
	// BridgeTakes is the least XMR that Wagyu's bridge takes now, or 0 when that is not
	// known.
	BridgeTakes func() float64
	// Stands says why the bot asks Wagyu for no address after all for this much Monero and
	// this account, or nil. It is asked once the order is on the disk.
	Stands func(ctx context.Context, account string, xmr float64) error
	// Stand takes every order of the live account down and returns when the exchange has
	// confirmed it. Until Resume the bot places nothing, also when Stand failed.
	Stand  func(ctx context.Context) error
	Resume func(ctx context.Context)
	// MustSell says why a standstill has to end at once, or "".
	MustSell func(ctx context.Context) string
	// Moved is told that money left the live account, or reached it, outside trading.
	Moved func(ctx context.Context, out bool)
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
	// The account that was looked at last, and what it held in dollars.
	checked string
	holds   *big.Rat
	op      *withdrawal // the one that runs, or nil

	ctx  context.Context // ends the withdrawal that runs
	end  context.CancelFunc
	runs sync.WaitGroup
}

// New returns the drain with the orders of earlier runs.
func New(o Options) (*Service, error) {
	s := &Service{o: o, trouble: map[int64]bool{}}
	s.ctx, s.end = context.WithCancel(context.Background())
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
		changed := false
		switch {
		case r.held() && (r.State == stilling || r.State == asking || r.State == checking || r.State == signing):
			r.Problem, changed = "The program stopped before anything was signed.", true
			r.enter(cancelled, now)
		case r.State == asking:
			changed = true
			r.enter(lost, now)
		}
		if changed {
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
	defer func() {
		s.mu.Lock()
		s.end()
		s.mu.Unlock()
		s.runs.Wait()
	}()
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

// follow reads the orders that are due, and writes in the journal what is not there yet
// because an earlier run ended first.
func (s *Service) follow(ctx context.Context) {
	now, live := s.o.Now(), s.o.Live()
	var due, untold []int64
	s.mu.Lock()
	for _, r := range s.orders {
		running := s.op != nil && s.op.id == r.ID
		if every := r.interval(now); every > 0 && !running && (now >= s.quiet || r.held()) && now-r.checked >= every.Milliseconds() {
			due = append(due, r.ID)
		}
		if key, _, _ := r.news(live); key != "" && key != r.Noted {
			untold = append(untold, r.ID)
		}
	}
	s.mu.Unlock()
	for _, id := range untold {
		s.attend(ctx, id, s.tell)
	}
	for _, id := range due {
		s.attend(ctx, id, s.check)
	}
}

// attend does something with one order. The bot also trades, so a fault here must not end
// the program.
func (s *Service) attend(ctx context.Context, id int64, do func(context.Context, int64)) {
	s.work.Lock()
	defer s.work.Unlock()
	defer func() {
		if fault := recover(); fault != nil {
			slog.Error("following an order of the drain", "number", id, "fault", fault, "stack", string(debug.Stack()))
		}
	}()
	do(ctx, id)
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
	if !ok || r.interval(now) == 0 {
		return
	}
	if r.held() {
		s.look(ctx, r)
		return
	}
	if quiet {
		return
	}
	// Too late to show the address at all: nothing can have been sent to it.
	if r.State == checking && r.late(now) {
		r.enter(lost, now)
		s.keep(ctx, r)
		return
	}
	read := s.o.Wagyu.Order
	if r.Dir != "" {
		read = s.o.Wagyu.BridgeOrder
	}
	o, err := read(ctx, r.OrderID, r.Session)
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
		s.quiet = now + min(max(e.Retry, followEvery), followLate).Milliseconds()
		s.mu.Unlock()
		trouble = true
	case err != nil:
		trouble, down = true, e == nil || e.Status >= 500
	default:
		differs := r.differs
		if r.Dir != "" {
			differs = r.bridgeDiffers
		}
		switch what := differs(o, now); {
		case what != "":
			if r.Read != nil {
				r.Doubt = what
			}
			r.Problem = what
			r.enter(wrong, now)
		case r.Doubt != "" && o.State.Kind == awaitingDeposit:
			// Nothing has happened since: there is still nothing to send it.
			r.Problem = r.Doubt
			r.enter(wrong, now)
		default:
			r.take(o, now)
		}
	}
	s.mu.Lock()
	changed := s.down != down || s.trouble[id] != trouble
	s.down, s.trouble[id] = down, trouble
	s.mu.Unlock()
	before, _ := s.get(id)
	if !s.keep(ctx, r) && changed {
		s.publish(ctx)
	}
	// Money that the bridge paid in, or sent back, is to be read at once.
	if after, _ := s.get(id); after.State != before.State && (after.Dir == wagyu.Deposit && after.State == completed || after.Dir == wagyu.Withdraw && after.State == refunded) {
		s.o.Moved(ctx, false)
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
	s.set(r)
	s.tell(ctx, r.ID)
	s.publish(ctx)
	return true
}

// tell writes in the journal what is new about an order. That it was told is written down
// only once the journal has the line, so that a program which ends in between tells it
// when it runs again. The caller holds work.
func (s *Service) tell(ctx context.Context, id int64) {
	r, ok := s.get(id)
	if !ok {
		return
	}
	key, line, urgent := r.news(s.o.Live())
	if key == "" || key == r.Noted {
		return
	}
	level := store.Notice
	if urgent {
		level = store.Urgent
	}
	ctx = context.WithoutCancel(ctx)
	err := s.o.Note(ctx, level, line)
	r.Noted = key
	if err == nil {
		_, err = s.o.Store.SaveOrder(ctx, r.ID, r)
	}
	if err != nil {
		slog.Warn("telling the journal about an order", "err", err)
	}
	s.set(r)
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
	Kind  string `json:"kind,omitempty"`  // "" for a swap, or deposit or withdraw of Monero
}

// Need is what a person is told when an order waits for them.
func (m Summary) Need() string {
	switch m.Kind {
	case wagyu.Withdraw:
		return "Taking out Monero needs you. Open it on this dashboard."
	case wagyu.Deposit:
		return "The Monero that you are sending needs you. Open it on this dashboard."
	}
	return "A swap at Wagyu needs you. Open it on this dashboard."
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
		if r.open(now) && !m.Open {
			first, m.Open = r, true
		}
		m.Needs = m.Needs || r.needs(now)
	}
	m.State, m.Since, m.Kind = first.State, first.Since, first.Dir
	// The top of the page must not ask for coins that are on their way already. What
	// left the account for a withdrawal has its own line.
	if first.State == awaitingDeposit && first.Paid && first.Dir != wagyu.Withdraw && (first.owed() == "" || first.late(now)) {
		m.State = seen
	} else if m.Open && first.State == awaitingDeposit && first.Dir == wagyu.Deposit && first.late(now) {
		m.State = tooLate
	}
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
	// Of the live account: what it holds in HXMR, and the most Monero that a standing
	// call asks for.
	HXMR string  `json:"hxmr,omitempty"`
	Call float64 `json:"call,omitempty"`
	// Least is the least XMR that a deposit for the call may be now.
	Least float64 `json:"least,omitempty"`
}

// View returns what the page shows now.
func (s *Service) View() View {
	to, live := s.to()
	liveAccount := ""
	if live {
		liveAccount = to
	}
	now := s.o.Now()
	held := s.o.Holds()
	var call float64 // asked outside the lock, as it may ask the drain back
	if live {
		call = s.o.Call()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v := View{Account: to, Live: live, Chains: chains, Coins: listed, Orders: []Shown{}, Down: s.down, Busy: s.creating}
	if live {
		v.HXMR = strconv.FormatFloat(math.Floor(held.HXMR*1e8+0.01)/1e8, 'f', -1, 64)
		v.Call, v.Least = call, s.leastIn(held)
	}
	for _, r := range slices.Backward(s.orders) {
		v.Orders = append(v.Orders, r.show(now, liveAccount, held.Worth, s.trouble[r.ID]))
		v.Busy = v.Busy || r.unfinished(now)
	}
	return v
}

// Request names a coin and how much of it, as a person typed it.
type Request struct {
	Chain   int64  `json:"chain"`
	Address string `json:"address"`
	Amount  string `json:"amount"`
	// What the estimate showed the person, for an order: it is made only while that still
	// holds. Neither says where the USDC goes.
	SeenAccount string `json:"seenAccount,omitempty"`
	SeenOut     string `json:"seenOut,omitempty"`
}

// Estimate is what a swap would bring, by a quote that nobody guarantees.
type Estimate struct {
	Coin    Coin   `json:"coin"`
	Chain   string `json:"chain"`
	Amount  string `json:"amount"` // as it would be sent
	Account string `json:"account"`
	USD     string `json:"usd,omitempty"` // what goes in is worth
	USDC    string `json:"usdc"`          // about what arrives
	Out     string `json:"out"`           // the same in the smallest unit, to send back with an order
	Cost    string `json:"cost,omitempty"`
	Percent string `json:"percent,omitempty"`
	Dear    string `json:"dear,omitempty"`  // why it costs more than one part in twenty
	Small   string `json:"small,omitempty"` // why it is not enough to go live with
	Time    string `json:"time"`
	Refuse  string `json:"refuse,omitempty"` // why the bot makes no order for this

	swap wagyu.Swap
}

const (
	dearPercent = 5  // above this share of the worth, the page says why it is dear
	tooDear     = 50 // above this one, the bot makes no order
	// fixedPart: a cost under this many dollars is mostly the fixed part that Wagyu takes.
	// A higher one is lost in the trade itself.
	fixedPart = 5
)

// Quote says what a swap would bring now.
func (s *Service) Quote(ctx context.Context, q Request) (*Estimate, error) {
	to, live := s.to()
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
	e := &Estimate{Coin: coin, Chain: chainName(coin.Chain), Amount: amount(swap.Amount, coin), Account: to,
		USDC: usdc(quote.ToAmount), Out: quote.ToAmount, swap: swap}
	if err := e.weigh(quote); err != nil {
		return nil, err
	}
	if !live && e.Refuse == "" {
		e.Small = s.small(to, e.Out)
	}
	e.Time = s.usual(ctx, swap)
	return e, nil
}

// Holds is told what an account that was just looked at holds, in dollars, so that an
// estimate can say when a swap is not enough to go live with.
func (s *Service) Holds(account string, dollars float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cents := int64(math.Round(min(max(dollars, 0), 1e12) * 100))
	s.checked, s.holds = strings.ToLower(strings.TrimSpace(account)), big.NewRat(cents, 100)
}

// small says that an account would still hold too little to go live after a swap that
// brings out, or "".
func (s *Service) small(account, out string) string {
	s.mu.Lock()
	holds := s.holds
	if s.checked != account {
		holds = nil
	}
	s.mu.Unlock()
	sum := inUSDC(out)
	if holds != nil {
		sum.Add(sum, holds)
	}
	needs := fmt.Sprintf("The bot needs $%d on the account to go live.", s.o.Least)
	switch {
	case sum.Cmp(big.NewRat(s.o.Least, 1)) >= 0:
		return ""
	case holds == nil: // what it holds now is not known here
		return needs
	case holds.Sign() == 0:
		return needs + " With about " + usdc(out) + " USDC, it still has too little."
	}
	return needs + " With the $" + holds.FloatString(2) + " that it holds and about " + usdc(out) + " USDC more, it still has too little."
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
	if percent.Cmp(big.NewRat(dearPercent, 1)) > 0 {
		e.Dear = "That is dear. Wagyu takes a fixed part of about $2.30 from every swap, which weighs more on a small one: some 9 to 10% of $25, and 2 to 3% of $100."
		if cost.Cmp(big.NewRat(fixedPart, 1)) >= 0 {
			e.Dear = "That is dear: you get much less than the coins are worth, perhaps because little of this coin is traded."
		}
	}
	switch {
	case in.Cmp(least) < 0:
		e.Refuse = fmt.Sprintf("This is worth about $%s. Wagyu takes a deposit only when it is worth $%s or more.", e.USD, q.MinDepositUSD)
	case percent.Cmp(big.NewRat(tooDear, 1)) > 0:
		e.Refuse = fmt.Sprintf("Wagyu offers only about %s USDC for coins worth about $%s. The bot makes no order for such a swap.", e.USDC, e.USD)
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

// Coming says that a deposit may still bring HXMR to the account, also when the time to
// send for it is over.
func (s *Service) Coming() bool { return s.coming(true) }

// Awaited is Coming without an order that is still being made, for which nobody can have
// sent anything. The call waits for what is awaited, and so stands while its order is made.
func (s *Service) Awaited() bool { return s.coming(false) }

func (s *Service) coming(making bool) bool {
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.orders, func(r *record) bool {
		return r.Dir == wagyu.Deposit && r.open(now) && !r.goingBack() && (making || r.State != asking)
	})
}

// Leaving says that a transfer was signed and the ledger has not yet settled whether the
// HXMR left.
func (s *Service) Leaving() bool {
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.orders, func(r *record) bool { return r.held() && r.interval(now) > 0 })
}

var errBusy = errors.New("there is an unfinished order; it has to end before the next one")

// begin keeps everybody else from making an order until the returned function is called.
// It refuses while an order is unfinished.
func (s *Service) begin() (func(), error) {
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.creating {
		return nil, errors.New("an order is being made; wait for it")
	}
	if s.op != nil || slices.ContainsFunc(s.orders, func(r *record) bool { return r.unfinished(now) }) {
		return nil, errBusy
	}
	s.creating = true
	return func() {
		s.mu.Lock()
		s.creating = false
		s.mu.Unlock()
	}, nil
}

// add writes a new order down and puts it in the list.
func (s *Service) add(ctx context.Context, r *record) error {
	id, err := s.o.Store.SaveOrder(context.WithoutCancel(ctx), 0, r)
	if err != nil {
		slog.Warn("writing an order", "err", err)
		return errors.New("the bot cannot write to its disk, so it made no order")
	}
	r.ID = id
	s.mu.Lock()
	first := *r
	s.orders = append(s.orders, &first)
	s.mu.Unlock()
	s.publish(ctx)
	return nil
}

// Order makes one order. It runs when a person asks and never again by itself: Wagyu has
// no way to make a second request harmless. An error means that nothing was asked of
// Wagyu; whatever became of an order that was asked for is in the view.
func (s *Service) Order(ctx context.Context, q Request) (View, error) {
	done, err := s.begin()
	if err != nil {
		return View{}, err
	}
	defer done()
	s.work.Lock()
	defer s.work.Unlock()

	now := s.o.Now()
	e, err := s.Quote(ctx, q)
	if err != nil {
		return View{}, err
	}
	if e.Refuse != "" {
		return View{}, errors.New(e.Refuse)
	}
	// The order is made on what the person saw, or not at all.
	if !strings.EqualFold(q.SeenAccount, e.Account) {
		return View{}, errors.New("the account that the USDC goes to is not the one that was shown; look at the estimate again")
	}
	if muchLess(e.Out, q.SeenOut) {
		return View{}, fmt.Errorf("Wagyu now gives less than was shown, about %s USDC; look at the estimate again", e.USDC)
	}

	// What is asked for is on the disk before Wagyu hears of it.
	r := record{State: asking, Made: now, Since: now, Swap: e.swap, Coin: e.Coin, Expected: e.Out}
	if err := s.add(ctx, &r); err != nil {
		return View{}, err
	}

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
	case err != nil || !made.Valid() || !owned(e.swap.FromChain, made.DepositAddress, e.swap.FromToken):
		r.enter(lost, now)
	default:
		r.OrderID, r.Session, r.Address = made.OrderID, made.Session, made.DepositAddress
		r.Expires = min(made.Ends().UnixMilli(), now+lifetime.Milliseconds())
		r.enter(checking, now)
	}
	s.keep(ctx, r)
	s.check(ctx, r.ID) // reads a new order back before anybody sees its address
	return s.View(), nil
}

// fewer is how much less than the estimate showed an order may still bring, in percent.
const fewer = 3

// muchLess says that an amount is more than a little under the one that was seen.
func muchLess(now, seen string) bool {
	a, ok := new(big.Int).SetString(now, 10)
	b, ok2 := new(big.Int).SetString(seen, 10)
	return !ok || !ok2 || a.Mul(a, big.NewInt(100)).Cmp(b.Mul(b, big.NewInt(100-fewer))) < 0
}

// refundWithin is how long Wagyu gets to take a refund address.
const refundWithin = 20 * time.Second

// Refund gives Wagyu the address that it asks for, to send a deposit back to.
func (s *Service) Refund(ctx context.Context, id int64, address string) (View, error) {
	s.work.Lock()
	defer s.work.Unlock()
	r, ok := s.get(id)
	if !ok || r.State != actionRequired || r.Read == nil || r.Read.State.Action != "refund_address" || r.Dir == wagyu.Withdraw {
		return View{}, errors.New("this order does not ask for a refund address now")
	}
	address = strings.TrimSpace(address)
	if r.Dir == wagyu.Deposit {
		var err error
		if address, err = monero(address); err != nil {
			return View{}, err
		}
	} else if chain := r.refundChain(); chain == 0 {
		return View{}, errors.New("this program does not know the chain that Wagyu wants the address on; write to Wagyu support with the order number")
	} else if what := mistyped(chain, address, r.Swap.FromToken); what != "" {
		return View{}, errors.New(what)
	}
	address = strings.TrimSpace(address)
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
