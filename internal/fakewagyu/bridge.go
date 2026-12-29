package fakewagyu

import (
	"encoding/json"
	"math/big"
	"net/http"
	"strconv"
	"time"

	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// The bridge of the false Wagyu: a withdrawal costs 2%, a deposit nothing, and the least
// is 0.005 XMR.

// DepositTo is the Monero address that a deposit of the false bridge goes to.
const DepositTo = "888tNkZrPN6JsEgekjMnABU4TBzc2Dt29EPAvkRxbANsAnjyPbb3iQ1YBRk1UXcdRsiKc9dhwMVgN5S9cQUiyoogDavup3H"

const bridgeMinimum = 5_000_000_000

func (s *Server) bridgeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v2/bridges/quote", s.handle(Quote, s.bridgeQuote))
	mux.HandleFunc("POST /v2/bridges", s.handle(Create, s.bridge))
	mux.HandleFunc("GET /v2/bridges/{id}", s.handle(Read, s.read))
}

// Net is what arrives of a withdrawal of an amount.
func Net(amount string) (net, fee string) {
	a, _ := new(big.Int).SetString(amount, 10)
	f := new(big.Int).Div(new(big.Int).Mul(a, big.NewInt(2)), big.NewInt(100))
	return new(big.Int).Sub(a, f).String(), f.String()
}

func (s *Server) bridgeQuote(r *http.Request, _ []byte) (any, *Fault) {
	q := r.URL.Query()
	amount, ok := new(big.Int).SetString(q.Get("amount"), 10)
	if !ok || amount.Sign() <= 0 || q.Get("asset") != wagyu.XMR {
		return nil, invalid("Invalid request.")
	}
	out := map[string]any{"asset": wagyu.XMR, "direction": q.Get("direction"), "grossAtomic": amount.String(),
		"minimumAtomic": strconv.Itoa(bridgeMinimum), "available": !s.paused, "belowMinimum": false}
	if amount.Cmp(big.NewInt(bridgeMinimum)) < 0 {
		out["belowMinimum"], out["netAtomic"], out["feeAtomic"] = true, nil, nil
		return out, nil
	}
	net, fee := amount.String(), "0"
	if q.Get("direction") == wagyu.Withdraw {
		net, fee = Net(amount.String())
	}
	out["netAtomic"], out["feeAtomic"] = net, fee
	return out, nil
}

// Pause switches the bridge off, as Wagyu does for a while now and then.
func (s *Server) Pause(yes bool) { s.mu.Lock(); s.paused = yes; s.mu.Unlock() }

func (s *Server) bridge(_ *http.Request, body []byte) (any, *Fault) {
	s.bodies = append(s.bodies, string(body))
	var q wagyu.Bridge
	if json.Unmarshal(body, &q) != nil || q.Asset != wagyu.XMR || q.To == "" {
		return nil, invalid("Invalid request.")
	}
	if s.paused {
		return nil, &Fault{Status: 409, Code: "paused", Message: "The bridge is paused."}
	}
	o := &order{session: random(16), Order: wagyu.Order{
		OrderID: "brg_" + random(8), Asset: wagyu.XMR, Direction: q.Direction, ToAddress: q.To, Destination: q.To, RefundAddress: q.Refund,
		ExpiresAt: s.now().Add(time.Hour).UTC().Format(time.RFC3339Nano), State: wagyu.State{Kind: "awaiting_deposit"},
	}}
	answer := map[string]any{"orderId": o.OrderID, "sessionId": o.session, "expiresAt": o.ExpiresAt, "customerState": o.State,
		"destination": q.To, "direction": q.Direction, "asset": wagyu.XMR}
	switch q.Direction {
	case wagyu.Deposit:
		o.Status, o.DepositAddress = "awaiting_deposit", DepositTo
		answer["depositAddress"] = o.DepositAddress
	case wagyu.Withdraw:
		o.Status, o.SendTo = "awaiting_hxmr", address(wagyu.Hyperliquid)
		answer["xmr1DepositAddress"] = o.SendTo
	default:
		return nil, invalid("Invalid request.")
	}
	answer["status"] = o.Status
	if s.change != nil {
		s.change(&o.Order)
	}
	if s.answer != nil {
		s.answer(answer)
	}
	s.orders = append(s.orders, o)
	return answer, nil
}
