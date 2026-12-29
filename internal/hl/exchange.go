//go:build !js

package hl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// Order is a limit order to place or the new form of an order to modify.
type Order struct {
	Market     Market
	Buy        bool
	Px, Sz     float64
	Tif        string
	ReduceOnly bool
	Cloid      string
}

func (o Order) wire() orderWire {
	return orderWire{Asset: o.Market.Asset, Buy: o.Buy, Px: wire(o.Px), Sz: wire(o.Sz),
		ReduceOnly: o.ReduceOnly, Type: orderTypeWire{limitWire{o.Tif}}, Cloid: o.Cloid}
}

// OrderResult is the exchange's answer for one order. Err is set when it was rejected.
type OrderResult struct {
	Oid    int64
	Filled float64 // size filled at once
	AvgPx  float64
	Err    error
}

// Exchange sends signed trading actions for one account.
type Exchange struct {
	c     *Client
	key   *Key
	nonce atomic.Uint64
	// TTL makes the exchange reject an order that arrives later than this. A cancel
	// is welcome at any time.
	TTL time.Duration
}

// NewExchange signs with an API wallet key. The account is implied by the key's approval.
func NewExchange(c *Client, key *Key) *Exchange {
	return &Exchange{c: c, key: key, TTL: 15 * time.Second}
}

// Agent is the address of the API wallet.
func (x *Exchange) Agent() string { return x.key.Address() }

func (x *Exchange) nextNonce() uint64 {
	for {
		last := x.nonce.Load()
		next := max(uint64(x.c.Now().UnixMilli()), last+1)
		if x.nonce.CompareAndSwap(last, next) {
			return next
		}
	}
}

// Signed is a ready-to-send action.
type Signed struct {
	Action       any       `json:"action"`
	Nonce        uint64    `json:"nonce"`
	Signature    Signature `json:"signature"`
	VaultAddress *string   `json:"vaultAddress"`
	ExpiresAfter *uint64   `json:"expiresAfter,omitempty"`
}

func (x *Exchange) sign(action any, nonce, expires uint64) (Signed, error) {
	sig, err := x.key.SignL1(action, nonce, expires, x.c.Mainnet())
	s := Signed{Action: action, Nonce: nonce, Signature: sig}
	if expires != 0 {
		s.ExpiresAfter = &expires
	}
	return s, err
}

// send returns the raw per-item statuses of an action. An action with a life is
// ignored by the exchange when it arrives later than that.
func (x *Exchange) send(ctx context.Context, action any, life time.Duration) ([]json.RawMessage, error) {
	var expires uint64
	if life > 0 {
		expires = uint64(x.c.Now().Add(life).UnixMilli())
	}
	signed, err := x.sign(action, x.nextNonce(), expires)
	if err != nil {
		return nil, err
	}
	return x.c.Send(ctx, signed)
}

// Refused is the exchange's clear no to a whole action: none of it was executed.
type Refused struct{ Why string }

func (r *Refused) Error() string { return "hyperliquid: " + r.Why }

// Send posts a signed action.
func (c *Client) Send(ctx context.Context, signed any) ([]json.RawMessage, error) {
	var out struct {
		Status   string
		Response json.RawMessage
	}
	if err := c.post(ctx, "/exchange", signed, &out); err != nil {
		return nil, err
	}
	if out.Status != "ok" {
		var msg string
		if json.Unmarshal(out.Response, &msg) != nil {
			msg = string(out.Response)
		}
		return nil, &Refused{msg}
	}
	var r struct {
		Data struct{ Statuses []json.RawMessage }
	}
	_ = json.Unmarshal(out.Response, &r) // actions without statuses answer {"type":"default"}
	return r.Data.Statuses, nil
}

func orderResults(n int, raw []json.RawMessage) ([]OrderResult, error) {
	// A batch that fails validation as a whole returns one error for all orders.
	if len(raw) == 1 && n > 1 {
		var all struct{ Error string }
		if json.Unmarshal(raw[0], &all) == nil && all.Error != "" {
			for len(raw) < n {
				raw = append(raw, raw[0])
			}
		}
	}
	if len(raw) != n {
		return nil, fmt.Errorf("hyperliquid: %d results for %d orders", len(raw), n)
	}
	out := make([]OrderResult, n)
	for i, r := range raw {
		var s struct {
			Error   string
			Resting *struct{ Oid int64 }
			Filled  *struct {
				TotalSz, AvgPx Num
				Oid            int64
			}
		}
		if err := json.Unmarshal(r, &s); err != nil {
			var word string // "waitingForFill" and similar
			if json.Unmarshal(r, &word) != nil {
				return nil, err
			}
			continue
		}
		switch {
		case s.Error != "":
			out[i].Err = errors.New(s.Error)
		case s.Resting != nil:
			out[i].Oid = s.Resting.Oid
		case s.Filled != nil:
			out[i] = OrderResult{Oid: s.Filled.Oid, Filled: s.Filled.TotalSz.F(), AvgPx: s.Filled.AvgPx.F()}
		}
	}
	return out, nil
}

// Place sends new orders as one batch.
func (x *Exchange) Place(ctx context.Context, orders []Order) ([]OrderResult, error) {
	a := orderAction{Type: "order", Grouping: "na"}
	for _, o := range orders {
		a.Orders = append(a.Orders, o.wire())
	}
	raw, err := x.send(ctx, a, x.TTL)
	if err != nil {
		return nil, err
	}
	return orderResults(len(orders), raw)
}

// Modify replaces resting post-only orders, matched by client order ID, as one batch.
// If the old order is already gone, the exchange does not place the new one, so a
// fill that crosses a modify on the wire cannot double the position.
func (x *Exchange) Modify(ctx context.Context, orders []Order) ([]OrderResult, error) {
	a := modifyAction{Type: "batchModify"}
	for _, o := range orders {
		a.Modifies = append(a.Modifies, modifyWire{Oid: o.Cloid, Order: o.wire()})
	}
	raw, err := x.send(ctx, a, x.TTL)
	if err != nil {
		return nil, err
	}
	return orderResults(len(orders), raw)
}

// CancelRef names one order.
type CancelRef struct {
	Asset int
	Cloid string
}

// Cancel cancels by client order ID. It returns one error per order, nil for success.
func (x *Exchange) Cancel(ctx context.Context, refs []CancelRef) ([]error, error) {
	a := cancelAction{Type: "cancelByCloid", Fast: true}
	for _, r := range refs {
		a.Cancels = append(a.Cancels, cancelWire(r))
	}
	raw, err := x.send(ctx, a, 0)
	if err != nil {
		return nil, err
	}
	res, err := orderResults(len(refs), raw)
	out := make([]error, len(res))
	for i, r := range res {
		out[i] = r.Err
	}
	return out, err
}

// ScheduleCancel asks the exchange to cancel everything at a time; the zero time
// removes the schedule. The exchange only accepts it from high-volume accounts.
func (x *Exchange) ScheduleCancel(ctx context.Context, at time.Time) error {
	a := scheduleCancelAction{Type: "scheduleCancel"}
	if !at.IsZero() {
		a.Time = uint64(at.UnixMilli())
	}
	_, err := x.send(ctx, a, x.TTL)
	return err
}

// SetLeverage sets cross leverage for a perp.
func (x *Exchange) SetLeverage(ctx context.Context, m Market, lev int) error {
	_, err := x.send(ctx, updateLeverageAction{Type: "updateLeverage", Asset: m.Asset, Cross: true, Leverage: lev}, x.TTL)
	return err
}

// UseUnifiedAccount lets spot and perps share one USDC balance.
func (x *Exchange) UseUnifiedAccount(ctx context.Context) error {
	_, err := x.send(ctx, abstractionAction{Type: "agentSetAbstraction", Abstraction: "u"}, x.TTL)
	return err
}

// Approve submits a wallet's approval of an API key.
func (c *Client) Approve(ctx context.Context, a ApproveAgent, sig Signature) error {
	_, err := c.Send(ctx, struct {
		Action    ApproveAgent `json:"action"`
		Nonce     uint64       `json:"nonce"`
		Signature Signature    `json:"signature"`
	}{a, a.Nonce, sig})
	return err
}
