package drain

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Wagyu's bridge is the only way from HXMR to Monero and back. Taking Monero out sends
// HXMR of the live account to Wagyu, which the bot's key cannot do: the person's wallet
// signs one transfer, while the bot places no order.
//
// A deposit for a call is an order like a swap's, which the follower takes to its end.
// A withdrawal first runs here, step by step, until the HXMR has left or has not:
//
//	stilling  the orders come down
//	asking    Wagyu is asked for an order, once
//	checking  the order is read back, until it has an address for the HXMR
//	signing   the wallet is to sign the transfer
//	sending   the transfer went to Hyperliquid, once, and nobody has seen it yet
//
// The standstill lasts for as long as this runs.

const (
	xmrPlaces = 8 // HXMR moves in 1e-8
	// The bridge takes no less than this, in 1e-8 XMR.
	leastXMR = 500_000
	// A deposit for a call is worth no less than this in USD, as with a swap, so that the
	// HXMR that arrives can be sold again.
	leastDeposit = 20
	// Below this value in USD the 1 USDC makes a withdrawal dear.
	dearUnder = 50
	// newAccountFee is what Hyperliquid takes for a first send to an address, and Wagyu
	// gives each order a new one.
	newAccountFee = 1
	xmrSymbol     = "XMR"
	hxmrSymbol    = "HXMR"
)

var (
	// walletWithin is how long the wallet has to sign.
	walletWithin = 2 * time.Minute
	// sendAddressWithin is how long Wagyu has to name the address that the HXMR goes to.
	sendAddressWithin = 20 * time.Second
	// ledgerFor is how long a transfer with a lost answer is waited for.
	ledgerFor = 2 * time.Minute
)

const step = 200 * time.Millisecond

// Holdings is what the live account holds, as the bot knows it.
type Holdings struct {
	HXMR  float64
	Worth float64 // USD of one HXMR, or 0
	Hedge float64 // the share of a value that buying back its hedge costs
}

var (
	xmrCoin  = Coin{Symbol: xmrSymbol, Name: "Monero", Decimals: wagyu.XMRDecimals, Listed: true}
	hxmrCoin = Coin{Symbol: hxmrSymbol, Name: "HXMR", Decimals: wagyu.XMRDecimals, Listed: true}
)

var errNotLive = errors.New("this needs the live account: the bot has to trade real money")

// xmrAmount reads an amount of XMR or HXMR in atomic units of 12 places.
func xmrAmount(text string) (*big.Int, error) {
	n, err := parseAmount(text, xmrPlaces)
	if err != nil {
		return nil, err
	}
	if n.Cmp(big.NewInt(leastXMR)) < 0 {
		return nil, errors.New("the bridge takes 0.005 XMR or more")
	}
	return n.Mul(n, big.NewInt(10_000)), nil
}

func xmrFloat(atomic string) float64 {
	f, _ := strconv.ParseFloat(wholes(atomic, wagyu.XMRDecimals), 64)
	return f
}

// OutRequest is what a person types to take Monero out.
type OutRequest struct {
	Amount  string `json:"amount"`
	Address string `json:"address"`
	// What the estimate showed, for the order itself, as in Request.
	SeenAccount string `json:"seenAccount,omitempty"`
	SeenOut     string `json:"seenOut,omitempty"`
}

// OutEstimate is what taking Monero out would bring and cost now. Each cost is also a
// share of the amount, in percent.
type OutEstimate struct {
	Account      string `json:"account"` // that the HXMR leaves
	Out          string `json:"out"`     // what arrives in the smallest unit, to send back with an order
	Amount       string `json:"amount"`
	Address      string `json:"address"`
	Arrives      string `json:"arrives"` // XMR
	Fee          string `json:"fee"`     // XMR, Wagyu's
	FeePercent   string `json:"feePercent"`
	USDC         string `json:"usdc"` // Hyperliquid's charge for the new address
	USDCPercent  string `json:"usdcPercent"`
	Hedge        string `json:"hedge"` // USD, about what buying back the hedge costs
	HedgePercent string `json:"hedgePercent"`
	Value        string `json:"value"`          // USD of the amount
	Dear         bool   `json:"dear,omitempty"` // under $50, where the 1 USDC weighs
	First        bool   `json:"first,omitempty"`

	atomic string
}

// QuoteOut says what taking Monero out would bring.
func (s *Service) QuoteOut(ctx context.Context, q OutRequest) (*OutEstimate, error) {
	live := s.o.Live()
	if live == "" {
		return nil, errNotLive
	}
	n, err := xmrAmount(q.Amount)
	if err != nil {
		return nil, err
	}
	to, err := monero(q.Address)
	if err != nil {
		return nil, err
	}
	h := s.o.Holds()
	amount := n.String()
	switch {
	case xmrFloat(amount) > h.HXMR+1e-9:
		return nil, fmt.Errorf("the account holds %s HXMR", strconv.FormatFloat(math.Floor(h.HXMR*1e8+0.01)/1e8, 'f', -1, 64))
	case !(h.Worth > 0):
		return nil, errors.New("the bot has no price right now; try again in a moment")
	}
	quote, err := s.o.Wagyu.BridgeQuote(ctx, wagyu.Withdraw, amount, live)
	if err != nil {
		return nil, plainly(err)
	}
	switch {
	case quote.Available != nil && !*quote.Available:
		return nil, errors.New("Wagyu has switched its bridge off for now; try again later")
	case quote.Below:
		return nil, fmt.Errorf("the bridge takes %s XMR or more", wholes(quote.Minimum, wagyu.XMRDecimals))
	}
	value := xmrFloat(amount) * h.Worth
	share := func(part float64) string { return strconv.FormatFloat(100*part, 'f', 1, 64) }
	s.mu.Lock()
	first := !slices.ContainsFunc(s.orders, func(r *record) bool { return r.Dir == wagyu.Withdraw && r.State == completed })
	s.mu.Unlock()
	return &OutEstimate{
		Account: live, Out: quote.Net, Amount: wholes(amount, wagyu.XMRDecimals), Address: to,
		Arrives: wholes(quote.Net, wagyu.XMRDecimals), Fee: wholes(quote.Fee, wagyu.XMRDecimals), FeePercent: share(xmrFloat(quote.Fee) / xmrFloat(amount)),
		USDC: strconv.Itoa(newAccountFee), USDCPercent: share(newAccountFee / value),
		Hedge: strconv.FormatFloat(value*h.Hedge, 'f', 2, 64), HedgePercent: share(h.Hedge),
		Value: strconv.FormatFloat(value, 'f', 2, 64), Dear: value < dearUnder, First: first,
		atomic: amount,
	}, nil
}

// withdrawal is the one that runs. Everything in it but the channels is guarded by mu.
type withdrawal struct {
	id     int64
	stop   chan struct{} // closed when the person cancels
	signed chan hl.Signature
	// What each page was given to sign, by the chain that its wallet was on, and then
	// the one that was signed.
	asked  map[uint64]hl.SpotSend
	action hl.SpotSend
	until  int64 // when the wallet has had its time
	over   bool  // cancelled or signed: nothing more is taken
}

// Out starts a withdrawal. It returns at once; the view says how far it is.
func (s *Service) Out(ctx context.Context, q OutRequest) (View, error) {
	done, err := s.begin()
	if err != nil {
		return View{}, err
	}
	defer done()
	e, err := s.QuoteOut(ctx, q)
	if err != nil {
		return View{}, err
	}
	// The order is made on what the person saw, or not at all.
	if !strings.EqualFold(q.SeenAccount, e.Account) {
		return View{}, errors.New("the account is not the one that was shown; look at the estimate again")
	}
	if muchLess(e.Out, q.SeenOut) {
		return View{}, fmt.Errorf("Wagyu now gives less than was shown, about %s XMR; look at the estimate again", e.Arrives)
	}
	now := s.o.Now()
	r := record{Dir: wagyu.Withdraw, State: stilling, Made: now, Since: now, Coin: hxmrCoin, Expected: e.Out, Monero: e.Address,
		Swap: wagyu.Swap{To: s.o.Live(), Amount: e.atomic}}
	if err := s.add(ctx, &r); err != nil {
		return View{}, err
	}
	op := &withdrawal{id: r.ID, stop: make(chan struct{}), signed: make(chan hl.Signature, 1), asked: map[uint64]hl.SpotSend{}}
	s.mu.Lock()
	if s.ctx.Err() == nil { // else the record says that nothing was signed, at the next start
		s.op = op
		s.runs.Add(1)
		go s.withdraw(op, r)
	}
	s.mu.Unlock()
	s.publish(ctx)
	return s.View(), nil
}

// withdraw runs a withdrawal until the HXMR has left or has not, and then lets the bot
// place orders again. When the program ends first, the record says where it was.
func (s *Service) withdraw(op *withdrawal, r record) {
	ctx := s.ctx
	defer s.runs.Done()
	// The bot also trades, so a fault here must not end the program.
	defer func() {
		if fault := recover(); fault != nil {
			slog.Error("taking Monero out", "number", r.ID, "fault", fault, "stack", string(debug.Stack()))
		}
	}()
	defer func() {
		if ctx.Err() == nil {
			s.o.Resume(ctx)
		}
		s.mu.Lock()
		s.op = nil
		s.mu.Unlock()
		if ctx.Err() == nil {
			s.publish(ctx)
		}
	}()
	// write takes the record into its next state. It says false when the program ends.
	write := func(state, problem string) bool {
		if ctx.Err() != nil {
			return false
		}
		r.Problem = problem
		r.enter(state, s.o.Now())
		s.work.Lock()
		defer s.work.Unlock()
		s.keep(ctx, r)
		return true
	}
	cancelled_ := func() (string, bool) {
		select {
		case <-op.stop:
			return "You cancelled it.", true
		default:
		}
		if why := s.o.MustSell(ctx); why != "" {
			return why, true
		}
		return "", false
	}

	if err := s.o.Stand(ctx); err != nil {
		write(cancelled, sentence(err.Error()))
		return
	}
	if why, yes := cancelled_(); yes {
		write(cancelled, why)
		return
	}
	if err := s.enough(ctx, r); err != nil {
		write(cancelled, sentence(err.Error()))
		return
	}
	if !write(asking, "") {
		return
	}
	within, cancel := context.WithTimeout(ctx, createWithin)
	made, err := s.o.Wagyu.CreateBridge(within, wagyu.Bridge{Asset: wagyu.XMR, Direction: wagyu.Withdraw, To: r.Monero})
	cancel()
	var refusal *wagyu.Error
	switch {
	case ctx.Err() != nil:
		return
	case errors.As(err, &refusal) && refusal.Refused():
		write(refused, sentence(plainly(err).Error()))
		return
	case err != nil || !made.Valid():
		write(lost, "")
		return
	}
	// The order that is read back has to name the same address, when this answer has one.
	r.OrderID, r.Session, r.Expires, r.Address = made.OrderID, made.Session, made.Ends().UnixMilli(), strings.ToLower(made.SendTo)
	if !write(checking, "") {
		return
	}
	o, state, problem := s.readBack(ctx, op, r)
	if state != "" {
		write(state, problem)
		return
	}
	if ctx.Err() != nil {
		return
	}
	r.Read, r.Address = o, strings.ToLower(o.SendTo)
	// The earlier deadline counts.
	r.Expires = min(r.Expires, o.Ends().UnixMilli())
	r.Time = uint64(s.o.Now())
	// A signature that comes when the order is about to end would send HXMR to nowhere.
	until := min(s.o.Now()+walletWithin.Milliseconds(), r.Expires-hideBefore.Milliseconds())
	if until <= s.o.Now() {
		write(cancelled, noTimeLeft)
		return
	}
	s.mu.Lock()
	op.until = until
	s.mu.Unlock()
	if !write(signing, "") {
		return
	}

	var sig hl.Signature
	for signed := false; !signed; {
		select {
		case <-ctx.Done():
			return
		case sig = <-op.signed:
			signed = true
		case <-time.After(step):
			why, yes := cancelled_()
			if s.o.Now() >= until {
				why, yes = "No signature came in time.", true
			}
			if yes && s.close(op) {
				write(cancelled, why)
				return
			}
		}
	}
	s.mu.Lock()
	action := op.action
	s.mu.Unlock()
	r.Signed = &hl.SignedSpotSend{Action: action, Nonce: action.Time, Signature: sig}
	// The signed transfer is on the disk before Hyperliquid hears of it.
	r.enter(sending, s.o.Now())
	if _, err := s.o.Store.SaveOrder(context.WithoutCancel(ctx), r.ID, r); err != nil {
		slog.Warn("writing an order", "err", err)
		r.Signed = nil
		write(cancelled, "The bot could not write to its disk, so it sent nothing.")
		return
	}
	s.set(r)
	s.publish(ctx)
	// Looked at last, because writing takes time: what arrives after the deadline needs
	// Wagyu's support.
	if r.late(s.o.Now()) {
		r.Signed = nil
		write(cancelled, noTimeLeft)
		return
	}

	within, cancel = context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	err = s.o.Exchange.SendSpot(within, *r.Signed)
	cancel()
	var no *hl.Refused
	switch {
	// Both are final: nothing is looked for after them, and the signature goes.
	case errors.As(err, &no):
		r.Signed = nil
		write(unsent, sentence("Hyperliquid refused it: "+core.Plain(no.Why, 200)))
		return
	case errors.Is(err, hl.ErrRateLimited):
		r.Signed = nil
		write(unsent, "Hyperliquid has had too many requests and did not take it.")
		return
	case err == nil:
		s.work.Lock()
		defer s.work.Unlock()
		s.left(ctx, r, s.o.Now())
		return
	}
	slog.Warn("sending HXMR", "err", err)
	// Nobody knows whether it was sent. The ledger does, and the standstill holds until
	// it says. A ledger that cannot be read must not hold it for good, or hold back a
	// sale: then the follower goes on looking, and the bot trades on what the account
	// shows.
	for !s.lookAgain(ctx, r.ID) {
		if s.o.Now()-r.Since >= ledgerFor.Milliseconds() || s.o.MustSell(ctx) != "" {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(step * 5):
		}
	}
	// Unless the transfer was seen, what the bot last knew may be HXMR that is gone: the
	// account is read again before the standstill ends.
	if now, _ := s.get(r.ID); now.Left == 0 {
		s.o.Moved(ctx, false)
	}
}

const noTimeLeft = "Too little time was left on Wagyu's order, so the bot sent nothing."

// lookAgain looks for a transfer that is still being looked for, and says whether it is
// known by now.
func (s *Service) lookAgain(ctx context.Context, id int64) (known bool) {
	s.work.Lock()
	defer s.work.Unlock()
	r, ok := s.get(id)
	if ok && r.State == sending {
		s.look(ctx, r)
		r, ok = s.get(id)
	}
	return !ok || r.State != sending
}

// close ends the chance to sign or cancel, and says false when a signature came first.
func (s *Service) close(op *withdrawal) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(op.signed) > 0 {
		return false
	}
	op.over = true
	return true
}

// enough reads the account at the exchange, after its orders are down, so that nothing is
// asked of Wagyu that cannot be sent.
func (s *Service) enough(ctx context.Context, r record) error {
	list, err := s.o.Exchange.SpotBalances(ctx, r.Swap.To)
	var market hl.Market
	if err == nil {
		// By its ID, because a name can be copied.
		market, err = s.o.Exchange.SpotMarket(ctx, core.HXMRToken)
	}
	if err != nil {
		return errors.New("Hyperliquid does not answer right now")
	}
	var hxmr, usdc float64
	for _, b := range list {
		switch b.Token {
		case market.Token:
			hxmr = b.Total.F() - b.Hold.F()
		case 0:
			usdc = b.Total.F() - b.Hold.F()
		}
	}
	switch {
	case hxmr < xmrFloat(r.Swap.Amount)-1e-9:
		return errors.New("not that much HXMR is free on the account")
	case usdc < newAccountFee:
		return errors.New("Hyperliquid takes 1 USDC for this, and the account has less than that free")
	}
	return nil
}

// readBack reads a new withdrawal until Wagyu names the address for the HXMR. It returns
// the order, or the state that the record goes to and why.
func (s *Service) readBack(ctx context.Context, op *withdrawal, r record) (o *wagyu.Order, state, problem string) {
	until := time.Now().Add(sendAddressWithin)
	for {
		o, err := s.o.Wagyu.BridgeOrder(ctx, r.OrderID, r.Session)
		var e *wagyu.Error
		switch {
		case ctx.Err() != nil:
			return nil, "", ""
		case errors.As(err, &e) && e.Status == 409:
			return nil, locked, "Wagyu says: " + core.Plain(e.Message, 300)
		case err == nil:
			what := r.bridgeDiffers(o, s.o.Now())
			if what == "" && o.SendTo != "" {
				what = s.badSendTo(r, o.SendTo)
			}
			switch {
			case what != "":
				return nil, wrong, what
			case o.State.Kind != awaitingDeposit:
				return nil, wrong, "the order is not waiting for HXMR"
			case o.SendTo != "":
				return o, "", ""
			}
		}
		if !time.Now().Before(until) {
			return nil, cancelled, "Wagyu did not name an address for the HXMR in time."
		}
		select {
		case <-ctx.Done():
			return nil, "", ""
		case <-op.stop:
			return nil, cancelled, "You cancelled it."
		case <-time.After(step * 5):
		}
		// A sale does not wait for Wagyu.
		if why := s.o.MustSell(ctx); why != "" {
			return nil, cancelled, why
		}
	}
}

// badSendTo says why the HXMR must not go to an address, or "". It has to be a new
// account of Hyperliquid that nothing else is known about.
func (s *Service) badSendTo(r record, to string) string {
	a, err := account(to)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err != nil || a == "0x"+strings.Repeat("0", 40):
		return "the address for the HXMR is not an address of Hyperliquid"
	case strings.EqualFold(a, r.Swap.To):
		return "the address for the HXMR is your own account"
	// Addresses that start like this are Hyperliquid's own, one for each token.
	case strings.HasPrefix(a, "0x2000000000000000000000000000000000") || strings.HasPrefix(a, "0x22222222"):
		return "the address for the HXMR is one of Hyperliquid's own"
	case slices.ContainsFunc(s.orders, func(x *record) bool { return x.ID != r.ID && strings.EqualFold(x.Address, a) }):
		return "the address for the HXMR was used by an earlier order"
	}
	return ""
}

// look asks the ledger of the account whether the HXMR of a transfer left. The caller
// holds work.
func (s *Service) look(ctx context.Context, r record) {
	now := s.o.Now()
	r.checked = now
	// Far back, because r.Time may be this computer's clock and the ledger has the
	// exchange's. The address of each order is new, so an old line cannot match.
	list, err := s.o.Exchange.Transfers(ctx, r.Swap.To, int64(r.Time)-(48*time.Hour).Milliseconds())
	if err != nil {
		s.set(r)
		return
	}
	for _, t := range list {
		if t.Token == hxmrSymbol && strings.EqualFold(t.Destination, r.Address) && math.Abs(t.Amount.F()-xmrFloat(r.Swap.Amount)) < 1e-9 {
			s.left(ctx, r, t.Time)
			return
		}
	}
	if r.State == sending && now-r.Since >= ledgerFor.Milliseconds() {
		r.Problem = "Hyperliquid shows no transfer."
		r.enter(unsent, now)
		s.keep(ctx, r)
		return
	}
	s.set(r)
}

// left records that the HXMR has left the account. The caller holds work.
func (s *Service) left(ctx context.Context, r record, at int64) {
	r.Left, r.Paid, r.Problem, r.checked = at, true, "", 0
	r.enter(awaitingDeposit, s.o.Now())
	// The books are told first, so that no order is placed on what the account held.
	s.o.Moved(ctx, true)
	s.keep(ctx, r)
}

// Message is what the wallet of the live account is to sign to send the HXMR, as
// eth_signTypedData_v4 wants it. chainID is the chain that the wallet is on.
func (s *Service) Message(id int64, chainID uint64) (any, error) {
	r, ok := s.get(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok || s.op == nil || s.op.id != id || r.State != signing || s.op.over || s.o.Now() >= s.op.until {
		return nil, errOver
	}
	a := hl.NewSpotSend(chainID, r.Address, hxmrSymbol+":"+core.HXMRToken, wholes(r.Swap.Amount, wagyu.XMRDecimals), r.Time)
	s.op.asked[chainID] = a
	return a.TypedData(chainID), nil
}

var errOver = errors.New("there is nothing to sign any more; nothing was sent")

// Sign takes the wallet's signature of the message. It is sent only when the wallet is
// that of the account and signed exactly what it was given.
func (s *Service) Sign(id int64, signature string) (View, error) {
	sig, err := hl.WalletSignature(signature)
	if err != nil {
		return View{}, errors.New("this wallet signs in a way that Hyperliquid cannot check; use an ordinary wallet")
	}
	r, ok := s.get(id)
	err = func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !ok || s.op == nil || s.op.id != id || len(s.op.asked) == 0 || s.op.over || s.o.Now() >= s.op.until {
			return errOver
		}
		for _, a := range s.op.asked {
			if who, err := a.Signer(sig); err == nil && strings.EqualFold(who, r.Swap.To) {
				s.op.over, s.op.action = true, a
				s.op.signed <- sig
				return nil
			}
		}
		return fmt.Errorf("that signature is not from the wallet of %s; choose that account in the wallet", short(r.Swap.To))
	}()
	if err != nil {
		return View{}, err
	}
	return s.View(), nil
}

// Cancel ends a withdrawal that nothing has been signed for.
func (s *Service) Cancel(id int64) (View, error) {
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.op == nil || s.op.id != id || s.op.over {
			return errors.New("it can no longer be cancelled")
		}
		s.op.over = true
		close(s.op.stop)
		return nil
	}()
	if err != nil {
		return View{}, err
	}
	return s.View(), nil
}

// leastIn is the least XMR that a deposit for a call may be now.
func (s *Service) leastIn(held Holdings) float64 {
	least := max(float64(leastXMR)/1e8, s.o.BridgeTakes())
	if held.Worth > 0 {
		least = max(least, math.Ceil(leastDeposit/held.Worth*1e4)/1e4)
	}
	return least
}

// InRequest is what a person types to send Monero for a call.
type InRequest struct {
	Amount  string `json:"amount"`
	Address string `json:"address"` // of their own wallet, for a refund
}

// In makes an order that turns Monero into HXMR on the live account. As Order does, it
// asks Wagyu once.
func (s *Service) In(ctx context.Context, q InRequest) (View, error) {
	live := s.o.Live()
	if live == "" {
		return View{}, errNotLive
	}
	most := s.o.Call()
	if most <= 0 {
		return View{}, errors.New("no call stands now, so the bot asks for no Monero")
	}
	n, err := xmrAmount(q.Amount)
	if err != nil {
		return View{}, err
	}
	if xmrFloat(n.String()) > most+1e-9 {
		return View{}, fmt.Errorf("the call asks for %s XMR at most", strconv.FormatFloat(most, 'f', -1, 64))
	}
	if least := s.leastIn(s.o.Holds()); xmrFloat(n.String()) < least-1e-9 {
		return View{}, fmt.Errorf("send at least %s XMR: a deposit must be worth $%d or more, and no less than Wagyu takes now",
			strconv.FormatFloat(least, 'f', -1, 64), leastDeposit)
	}
	back, err := monero(q.Address)
	if err != nil {
		return View{}, err
	}
	done, err := s.begin()
	if err != nil {
		return View{}, err
	}
	defer done()
	s.work.Lock()
	defer s.work.Unlock()
	now := s.o.Now()
	r := record{Dir: wagyu.Deposit, State: asking, Made: now, Since: now, Coin: xmrCoin, Monero: back, Swap: wagyu.Swap{To: live, Amount: n.String()}}
	if err := s.add(ctx, &r); err != nil {
		return View{}, err
	}
	ctx = context.WithoutCancel(ctx)
	// The call was read before the order was on the disk, and the bot may have left the
	// account since. From here on whoever leaves it sees the order coming.
	if err := s.o.Stands(ctx, live, xmrFloat(r.Swap.Amount)); err != nil {
		r.Problem = sentence(err.Error())
		r.enter(cancelled, s.o.Now())
		s.keep(ctx, r)
		return View{}, err
	}
	within, cancel := context.WithTimeout(ctx, createWithin)
	made, err := s.o.Wagyu.CreateBridge(within, wagyu.Bridge{Asset: wagyu.XMR, Direction: wagyu.Deposit, To: live, Refund: back})
	cancel()
	now = s.o.Now()
	var refusal *wagyu.Error
	switch {
	case errors.As(err, &refusal) && refusal.Refused():
		r.Problem = sentence(plainly(err).Error())
		r.enter(refused, now)
	case err != nil || !made.Valid() || !moneroAddress(made.DepositAddress):
		r.enter(lost, now)
	default:
		r.OrderID, r.Session, r.Address = made.OrderID, made.Session, made.DepositAddress
		r.Expires = min(made.Ends().UnixMilli(), now+lifetime.Milliseconds())
		r.enter(checking, now)
	}
	s.keep(ctx, r)
	s.check(ctx, r.ID) // reads it back before anybody sees its address
	return s.View(), nil
}

func moneroAddress(a string) bool {
	_, err := moneroKind(a)
	return err == nil
}

// sentence writes an error as a sentence.
func sentence(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + strings.TrimSuffix(s[1:], ".") + "."
}

// bridgeDiffers says what about an order of the bridge is not what was asked for, or "".
func (r *record) bridgeDiffers(o *wagyu.Order, now int64) string {
	first := r.Read == nil // nothing has confirmed the address yet
	switch {
	case o.Asset != wagyu.XMR:
		return "the coin"
	case o.Direction != r.Dir:
		return "the direction"
	}
	if r.Dir == wagyu.Deposit {
		funding := first || o.State.Kind == awaitingDeposit
		switch {
		case !strings.EqualFold(o.ToAddress, r.Swap.To) || o.Destination != "" && !strings.EqualFold(o.Destination, r.Swap.To):
			return "the account that gets the HXMR"
		case o.RefundAddress != "" && o.RefundAddress != r.Monero:
			return "the address for a refund"
		case o.DepositAddress != "" && o.DepositAddress != r.Address || funding && o.DepositAddress == "":
			return "the address to send to"
		}
		for _, p := range o.Payees {
			if !strings.EqualFold(p.Address, r.Swap.To) {
				return "who is paid"
			}
		}
	} else {
		switch {
		case o.ToAddress != r.Monero || o.Destination != "" && o.Destination != r.Monero:
			return "the Monero address"
		case r.Address != "" && o.SendTo != "" && !strings.EqualFold(o.SendTo, r.Address):
			return "the address for the HXMR"
		}
		for _, p := range o.Payees {
			if p.Address != r.Monero {
				return "who is paid"
			}
		}
	}
	if ends := o.Ends(); first && !ends.After(time.UnixMilli(now)) {
		return "the deadline"
	}
	return ""
}
