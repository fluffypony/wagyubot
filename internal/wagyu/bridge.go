package wagyu

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// The bridge turns Monero into HXMR on Hyperliquid and back. Amounts are XMR atomic
// units, of 12 decimals, in both directions.

// The directions of the bridge: a deposit brings Monero in and a withdrawal takes it out.
const (
	Deposit  = "deposit"
	Withdraw = "withdraw"
)

// XMR is the only asset of the bridge, and XMRDecimals is its places.
const (
	XMR         = "xmr"
	XMRDecimals = 12
)

// Bridge is what an order of the bridge is made with. It has these fields and no other.
// To is the account of Hyperliquid that gets the HXMR of a deposit, or the Monero address
// that a withdrawal pays. Refund is the Monero address that a deposit goes back to, and a
// withdrawal has none.
type Bridge struct {
	Asset     string `json:"asset"`
	Direction string `json:"direction"`
	To        string `json:"toAddress"`
	Refund    string `json:"refundAddress,omitempty"`
}

// BridgeQuote is what the bridge would take and give. Net and Fee are "" below the
// minimum.
type BridgeQuote struct {
	Net       string `json:"netAtomic"`
	Fee       string `json:"feeAtomic"`
	Minimum   string `json:"minimumAtomic"`
	Below     bool   `json:"belowMinimum"`
	Available *bool  `json:"available"`
}

// BridgeQuote asks what an amount would bring. sender is the account that sends the HXMR
// of a withdrawal, whose fee may differ.
func (c *Client) BridgeQuote(ctx context.Context, direction, amount, sender string) (*BridgeQuote, error) {
	q := url.Values{"asset": {XMR}, "direction": {direction}, "amount": {amount}}
	if sender != "" {
		q.Set("senderAddress", sender)
	}
	var out BridgeQuote
	if err := c.call(ctx, http.MethodGet, "/v2/bridges/quote?"+q.Encode(), "", nil, &out); err != nil {
		return nil, err
	}
	if !out.Below && (!atomic.MatchString(out.Net) || !atomic.MatchString(out.Fee)) || !atomic.MatchString(out.Minimum) {
		return nil, errors.New("Wagyu sent a quote without an amount")
	}
	return &out, nil
}

// CreateBridge makes an order of the bridge. As with Create, it asks once, and whoever
// calls it must not ask again by itself.
func (c *Client) CreateBridge(ctx context.Context, b Bridge) (*Created, error) {
	var out Created
	if err := c.call(ctx, http.MethodPost, "/v2/bridges", "", b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BridgeOrder reads an order of the bridge with the session that owns it.
func (c *Client) BridgeOrder(ctx context.Context, id, owner string) (*Order, error) {
	return c.order(ctx, "/v2/bridges/", id, owner)
}
