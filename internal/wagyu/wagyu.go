// Package wagyu is a client for Wagyu's public API: what a swap costs, what the catalogue
// holds, and the orders. It needs no key. The engine does not know it.
//
// Amounts are decimal strings in the smallest unit of a coin, from end to end. A common
// meme coin needs more than 64 bits for an ordinary amount.
package wagyu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/outside"
)

// URL is where the API is.
const URL = "https://api.wagyu.xyz"

// Chains, by the numbers that Wagyu gives them.
const (
	Ethereum    int64 = 1
	BNB         int64 = 56
	HyperEVM    int64 = 999
	Hyperliquid int64 = 1337
	Robinhood   int64 = 4663
	Arc         int64 = 5042
	Base        int64 = 8453
	Arbitrum    int64 = 42161
	Solana      int64 = 1151111081099710
)

// USDC is USDC in the spot wallet of a Hyperliquid account, with USDCDecimals places.
const (
	USDC         = "0x6d1e7cde53ba9467b783cb7c530ce05400000000"
	USDCDecimals = 8
)

// Swap is what a quote and an order are asked with. An order has these six fields and no
// other: nothing that splits, delays, gambles, deletes or says where the user came from.
type Swap struct {
	FromChain int64  `json:"fromChainId"`
	ToChain   int64  `json:"toChainId"`
	FromToken string `json:"fromToken"`
	ToToken   string `json:"toToken"`
	Amount    string `json:"fromAmount"`
	To        string `json:"toAddress"`
}

// Token is a coin in Wagyu's catalogue. Its name and symbol are whatever its maker chose.
type Token struct {
	Address  string `json:"address"`
	ChainID  int64  `json:"chainId"`
	Symbol   string `json:"symbol"`
	Name     string `json:"name"`
	Decimals int    `json:"decimals"`
}

// Quote is an estimate that nobody guarantees. The values in dollars are missing when
// Wagyu has no price for a coin.
type Quote struct {
	ToAmount      string      `json:"toAmount"`
	FromAmountUSD string      `json:"fromAmountUsd"`
	MinDepositUSD json.Number `json:"minDepositUsd"`
}

// Route is how long swaps on one route have taken. Median is 0 when too few were made.
type Route struct {
	FromChain int64   `json:"fromChainId"`
	FromToken string  `json:"fromToken"`
	ToChain   int64   `json:"toChainId"`
	ToToken   string  `json:"toToken"`
	Median    float64 `json:"medianSeconds"`
}

// Created is the answer to a new order. Session owns the order: whoever has it can read
// and change it, so it is kept like a key.
type Created struct {
	OrderID        string `json:"orderId"`
	Session        string `json:"sessionId"`
	DepositAddress string `json:"depositAddress"`
	ExpiresAt      string `json:"expiresAt"`
	// SendTo is where the HXMR of a withdrawal goes. It may come a moment later.
	SendTo string `json:"xmr1DepositAddress,omitempty"`
}

// Order is what Wagyu says about an order. The session is left out on purpose, so that it
// cannot travel on with the rest.
type Order struct {
	OrderID   string `json:"orderId"`
	ToAddress string `json:"toAddress"`
	Payees    []struct {
		Address string `json:"address"`
	} `json:"payees,omitempty"`
	DepositAddress string `json:"depositAddress"`
	FromChain      int64  `json:"fromChainId"`
	DepositChain   int64  `json:"depositChainId"`
	ToChain        int64  `json:"toChainId"`
	FromToken      string `json:"fromToken"`
	DepositToken   string `json:"depositToken"`
	ToToken        string `json:"toToken"`
	FromAmount     string `json:"fromAmount,omitempty"`
	DepositAmount  string `json:"depositAmount"`
	Decimals       int    `json:"depositTokenDecimals"`
	ToDecimals     int    `json:"toTokenDecimals"`
	ExpiresAt      string `json:"expiresAt"`
	State          State  `json:"customerState"`

	DepositSeen   bool        `json:"depositObserved,omitempty"`
	Arrived       string      `json:"observedDepositAmount,omitempty"`
	Confirmations json.Number `json:"confirmations,omitempty"`
	Required      json.Number `json:"requiredConfirmations,omitempty"`
	Output        string      `json:"actualOutput,omitempty"`
	// Delivered is set when the order paid in another coin of the same value.
	Delivered *struct {
		Symbol   string `json:"symbol"`
		Decimals int    `json:"decimals"`
	} `json:"deliveredToken,omitempty"`
	Recovery *struct {
		ChainID int64 `json:"chainId"`
	} `json:"refundRecovery,omitempty"`
	Refund *struct {
		ToAddress string `json:"toAddress"`
	} `json:"refund,omitempty"`
	Coinflip     bool `json:"coinflipRequested,omitempty"`
	CoinflipLost bool `json:"coinflipLost,omitempty"`

	// Of an order of the bridge. A withdrawal is paid to ToAddress and Destination, and
	// waits for HXMR at SendTo, which Wagyu gives under an older name of the token.
	Status        string `json:"status,omitempty"` // says when a person at Wagyu has to look
	Asset         string `json:"asset,omitempty"`
	Direction     string `json:"direction,omitempty"`
	Destination   string `json:"destination,omitempty"`
	SendTo        string `json:"xmr1DepositAddress,omitempty"`
	RefundAddress string `json:"refundAddress,omitempty"`
	TxID          string `json:"txid,omitempty"`
	TxOut         string `json:"txOut,omitempty"`
	Settlement    *struct {
		Output *struct {
			Amount   string `json:"amountAtomic"`
			Decimals int    `json:"decimals"`
		} `json:"output"`
	} `json:"bridgeSettlement,omitempty"`
}

// Ends is when the deposit must have arrived, or the zero time when the answer does not say.
func (o *Order) Ends() time.Time { return parseTime(o.ExpiresAt) }

// Ends is the same for a new order.
func (c *Created) Ends() time.Time { return parseTime(c.ExpiresAt) }

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// State is what the person who made the order must be shown, and whether to act.
type State struct {
	Kind   string `json:"kind"`
	Stage  string `json:"stage,omitempty"`
	Action string `json:"action,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Minimum is what an order that is paused under its minimum needs in all.
	Minimum string `json:"minimumDepositAmount,omitempty"`
	Notice  *struct {
		Kind    string `json:"kind"`
		Minimum string `json:"minimumDepositAmount,omitempty"`
	} `json:"notice,omitempty"`
}

// Error is an answer of Wagyu that says no.
type Error struct {
	Status  int
	Code    string // "" when the answer was not Wagyu's own
	Message string // Wagyu's words: text from outside
	Retry   time.Duration
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Wagyu answered with HTTP %d", e.Status)
	}
	return "Wagyu says: " + e.Message
}

// Refused says that Wagyu turned a request down before doing anything. After any other
// failure of a new order, nobody knows whether it exists.
func (e *Error) Refused() bool {
	return e.Status >= 400 && e.Status < 500 && e.Code != "" && e.Code != "request_failed"
}

// Client talks to the API.
type Client struct {
	url  string
	http *http.Client
}

// New returns a client for the real API.
func New() *Client {
	return At(URL, outside.Client(15*time.Second, "api.wagyu.xyz"))
}

// At returns a client for another address, which is how tests reach a false Wagyu.
func At(url string, c *http.Client) *Client {
	own := *c
	// The API sends nobody elsewhere. A new order that followed would be sent again.
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{url: url, http: &own}
}

// Forms of what goes into an address of a request or a header.
var (
	orderID = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,128}$`)
	session = regexp.MustCompile(`^[0-9a-f-]{16,64}$`)
	atomic  = regexp.MustCompile(`^[0-9]{1,78}$`)
)

// Valid says whether a new order is one that can be followed.
func (c *Created) Valid() bool {
	return orderID.MatchString(c.OrderID) && session.MatchString(c.Session) && !c.Ends().IsZero()
}

// Tokens searches the coins that can be sent from a chain. Wagyu matches a symbol, a name
// or an address, so a caller that means an address compares it.
func (c *Client) Tokens(ctx context.Context, chain int64, query string) ([]Token, error) {
	var r struct {
		Tokens []Token `json:"tokens"`
	}
	q := url.Values{"direction": {"from"}, "chainId": {strconv.FormatInt(chain, 10)}, "q": {query}, "limit": {"20"}}
	err := c.call(ctx, http.MethodGet, "/v2/swaps/assets/tokens?"+q.Encode(), "", nil, &r)
	return r.Tokens, err
}

// Quote asks what a swap would bring.
func (c *Client) Quote(ctx context.Context, s Swap) (*Quote, error) {
	var q Quote
	if err := c.call(ctx, http.MethodPost, "/v2/swaps/quote", "", s, &q); err != nil {
		return nil, err
	}
	if !atomic.MatchString(q.ToAmount) {
		return nil, errors.New("Wagyu sent a quote without an amount")
	}
	return &q, nil
}

// Routes says how long swaps have taken lately.
func (c *Client) Routes(ctx context.Context) ([]Route, error) {
	var r struct {
		Routes []Route `json:"routes"`
	}
	err := c.call(ctx, http.MethodGet, "/v2/swaps/route-stats", "", nil, &r)
	return r.Routes, err
}

// Create makes an order. There is no key that makes a second request harmless, so this
// asks once, and whoever calls it must not ask again by itself.
func (c *Client) Create(ctx context.Context, s Swap) (*Created, error) {
	var out Created
	if err := c.call(ctx, http.MethodPost, "/v2/swaps", "", s, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Limits on what an order says. An answer beyond them is not kept: its figures and words
// are shown, written to the disk and worked out again with every state of the bot.
const (
	maxDecimals = 36
	maxWord     = 128
)

// readable says that the amounts of an order are whole numbers of an ordinary length, and
// that its decimals are few and its words short.
func (o *Order) readable() bool {
	amounts := []string{o.FromAmount, o.DepositAmount, o.Arrived, o.Output, o.State.Minimum}
	words := []string{o.ToAddress, o.DepositAddress, o.FromToken, o.DepositToken, o.ToToken, o.ExpiresAt,
		o.State.Kind, o.State.Stage, o.State.Action, o.State.Reason, string(o.Confirmations), string(o.Required)}
	decimals := []int{o.Decimals, o.ToDecimals}
	if n := o.State.Notice; n != nil {
		amounts, words = append(amounts, n.Minimum), append(words, n.Kind)
	}
	if d := o.Delivered; d != nil {
		words, decimals = append(words, d.Symbol), append(decimals, d.Decimals)
	}
	if r := o.Refund; r != nil {
		words = append(words, r.ToAddress)
	}
	words = append(words, o.Status, o.Asset, o.Direction, o.Destination, o.SendTo, o.RefundAddress, o.TxID, o.TxOut)
	if x := o.Settlement; x != nil && x.Output != nil {
		amounts, decimals = append(amounts, x.Output.Amount), append(decimals, x.Output.Decimals)
	}
	return !slices.ContainsFunc(amounts, func(a string) bool { return a != "" && !atomic.MatchString(a) }) &&
		!slices.ContainsFunc(words, func(w string) bool { return len(w) > maxWord }) &&
		!slices.ContainsFunc(decimals, func(d int) bool { return d < 0 || d > maxDecimals })
}

// Order reads an order with the session that owns it.
func (c *Client) Order(ctx context.Context, id, owner string) (*Order, error) {
	return c.order(ctx, "/v2/swaps/", id, owner)
}

func (c *Client) order(ctx context.Context, path, id, owner string) (*Order, error) {
	if !orderID.MatchString(id) || !session.MatchString(owner) {
		return nil, errors.New("this is no order of Wagyu")
	}
	var o Order
	if err := c.call(ctx, http.MethodGet, path+url.PathEscape(id), owner, nil, &o); err != nil {
		return nil, err
	}
	if o.OrderID != id || o.State.Kind == "" {
		return nil, errors.New("Wagyu answered about something else")
	}
	if !o.readable() {
		return nil, errors.New("Wagyu sent an order that the bot cannot read")
	}
	return &o, nil
}

// Refund gives an order the address for its refund, once.
func (c *Client) Refund(ctx context.Context, id, owner, address string) error {
	if !orderID.MatchString(id) || !session.MatchString(owner) {
		return errors.New("this is no order of Wagyu")
	}
	var out struct{}
	return c.call(ctx, http.MethodPut, "/v2/orders/"+url.PathEscape(id)+"/refund-address", owner, map[string]string{"refundAddress": address}, &out)
}

// most is how much of an answer is read. The longest that the bot asks for is the list of
// routes, under 100 kB.
const most = 1 << 20

func (c *Client) call(ctx context.Context, method, path, owner string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", feed.UserAgent)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if owner != "" {
		req.Header.Set("X-Session-ID", owner)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Wagyu does not answer: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, most+1))
	if err != nil {
		return fmt.Errorf("Wagyu does not answer: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		var e struct{ Code, Error string }
		_ = json.Unmarshal(b, &e)
		// The session must not come back to us in words that somebody may write down.
		if owner != "" {
			e.Error = strings.ReplaceAll(e.Error, owner, "…")
		}
		wait, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		return &Error{Status: res.StatusCode, Code: e.Code, Message: e.Error, Retry: time.Duration(wait) * time.Second}
	}
	if len(b) > most || json.Unmarshal(b, out) != nil {
		return errors.New("Wagyu sent an answer that the bot cannot read")
	}
	return nil
}
