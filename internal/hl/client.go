package hl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Endpoints of the two Hyperliquid networks.
const (
	MainnetURL = "https://api.hyperliquid.xyz"
	TestnetURL = "https://api.hyperliquid-testnet.xyz"
)

// Num is a number that the API sends as a JSON string.
type Num float64

func (n *Num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" || s == "" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	*n = Num(f)
	return err
}

// F returns the plain float.
func (n Num) F() float64 { return float64(n) }

// Client talks to the REST API.
type Client struct {
	URL  string
	HTTP *http.Client

	began atomic.Pointer[time.Time] // on this computer's clock; Rebase sets it
	ahead atomic.Int64              // how far the exchange's clock is ahead of ours, ms
}

// Now is the time on the exchange's clock, as far as we can tell. The exchange judges
// our orders by its own clock, and computers are sometimes minutes off.
func (c *Client) Now() time.Time {
	return c.here().Add(time.Duration(c.ahead.Load()) * time.Millisecond)
}

// here is this computer's time. It looks at the clock only once and then counts what
// passes, so it goes on evenly when somebody sets the clock. It stands still while the
// computer sleeps, so Rebase looks again.
func (c *Client) here() time.Time {
	began := *c.began.Load()
	return began.Add(time.Since(began))
}

// Rebase looks at this computer's clock again, after it has slept.
func (c *Client) Rebase() {
	now := time.Now()
	c.began.Store(&now)
}

// learnClock reads the Date header, which has full seconds only. Small differences
// from what we know are delay and rounding, and are ignored, so that our clock does
// not jump about.
func (c *Client) learnClock(date string, sent time.Time) {
	at, err := http.ParseTime(date)
	if err != nil {
		return
	}
	middle := sent.Add(c.here().Sub(sent) / 2)
	off := at.Add(500*time.Millisecond).UnixMilli() - middle.UnixMilli()
	if d := off - c.ahead.Load(); d < -2000 || d > 2000 {
		c.ahead.Store(off)
	}
}

// AskTime asks the exchange something small, only to learn what time it is there.
func (c *Client) AskTime(ctx context.Context) error {
	var status any
	return c.info(ctx, &status, "exchangeStatus")
}

// NewClient returns a client for a base URL such as MainnetURL.
func NewClient(url string) *Client {
	c := &Client{URL: url, HTTP: &http.Client{Timeout: 10 * time.Second}}
	c.Rebase()
	return c
}

// Mainnet reports whether signatures must target mainnet.
func (c *Client) Mainnet() bool { return c.URL != TestnetURL }

// ErrRateLimited is returned for HTTP 429.
var ErrRateLimited = errors.New("hyperliquid: rate limited")

func (c *Client) post(ctx context.Context, path string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	sent := c.here()
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	c.learnClock(resp.Header.Get("Date"), sent)
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hyperliquid: HTTP %d: %.200s", resp.StatusCode, data)
	}
	return json.Unmarshal(data, out)
}

func (c *Client) info(ctx context.Context, out any, kind string, kv ...any) error {
	body := map[string]any{"type": kind}
	for i := 0; i+1 < len(kv); i += 2 {
		body[kv[i].(string)] = kv[i+1]
	}
	if err := c.post(ctx, "/info", body, out); err != nil {
		return fmt.Errorf("%s: %w", kind, err)
	}
	return nil
}

// SpotMarket finds the BASE/USDC spot book for a token ID, so that a copycat
// token with the same name can never be traded by mistake.
func (c *Client) SpotMarket(ctx context.Context, tokenID string) (Market, error) {
	var meta struct {
		Tokens []struct {
			Name       string
			SzDecimals int
			Index      int
			TokenID    string `json:"tokenId"`
		}
		Universe []struct {
			Name   string
			Tokens [2]int
			Index  int
		}
	}
	if err := c.info(ctx, &meta, "spotMeta"); err != nil {
		return Market{}, err
	}
	for _, t := range meta.Tokens {
		if !strings.EqualFold(t.TokenID, tokenID) {
			continue
		}
		for _, u := range meta.Universe {
			if u.Tokens == [2]int{t.Index, 0} {
				return Market{Coin: u.Name, Asset: 10000 + u.Index, Token: t.Index, SzDecimals: t.SzDecimals, Spot: true, Name: t.Name + "/USDC"}, nil
			}
		}
	}
	return Market{}, fmt.Errorf("no USDC market for token %s", tokenID)
}

// PerpMarket finds a perp by name.
func (c *Client) PerpMarket(ctx context.Context, coin string) (Market, error) {
	var meta struct {
		Universe []struct {
			Name        string
			SzDecimals  int
			MaxLeverage int
			IsDelisted  bool
		}
	}
	if err := c.info(ctx, &meta, "meta"); err != nil {
		return Market{}, err
	}
	for i, u := range meta.Universe {
		if u.Name == coin {
			if u.IsDelisted {
				return Market{}, fmt.Errorf("%s perp is delisted", coin)
			}
			return Market{Coin: coin, Asset: i, SzDecimals: u.SzDecimals, Name: coin + " perp", MaxLev: u.MaxLeverage}, nil
		}
	}
	return Market{}, fmt.Errorf("no perp named %s", coin)
}

// Fees are the account's current rates as fractions (0.0004 = 4 bps). Negative maker rates are rebates.
type Fees struct {
	PerpTaker     Num `json:"userCrossRate"`
	PerpMaker     Num `json:"userAddRate"`
	SpotTaker     Num `json:"userSpotCrossRate"`
	SpotMaker     Num `json:"userSpotAddRate"`
	ReferralShare Num `json:"activeReferralDiscount"`
}

// UserFees returns the account's fee rates with any referral discount applied.
func (c *Client) UserFees(ctx context.Context, user string) (Fees, error) {
	var f Fees
	if err := c.info(ctx, &f, "userFees", "user", user); err != nil {
		return f, err
	}
	for _, r := range []*Num{&f.PerpTaker, &f.PerpMaker, &f.SpotTaker, &f.SpotMaker} {
		if *r > 0 {
			*r *= 1 - f.ReferralShare
		}
	}
	return f, nil
}

// RateLimit is the account's action quota: 10,000 plus 1 per USDC traded.
type RateLimit struct {
	Volume Num   `json:"cumVlm"`
	Used   int64 `json:"nRequestsUsed"`
	Cap    int64 `json:"nRequestsCap"`
}

// UserRateLimit returns the account's action quota.
func (c *Client) UserRateLimit(ctx context.Context, user string) (r RateLimit, err error) {
	err = c.info(ctx, &r, "userRateLimit", "user", user)
	return
}

// SpotBalance is one token balance.
type SpotBalance struct {
	Coin  string
	Token int
	Total Num
	Hold  Num
	// EntryNtl is what the balance cost in USD; 0 for what was given away.
	EntryNtl Num
}

// SpotBalances returns all token balances. In unified mode the USDC balance is also
// the perp collateral, and its total includes the open profit of all perps.
func (c *Client) SpotBalances(ctx context.Context, user string) ([]SpotBalance, error) {
	var s struct{ Balances []SpotBalance }
	err := c.info(ctx, &s, "spotClearinghouseState", "user", user)
	return s.Balances, err
}

// PerpPosition is one open perp position.
type PerpPosition struct {
	Coin          string
	Size          Num  `json:"szi"`
	EntryPx       Num  `json:"entryPx"`
	LiquidationPx *Num `json:"liquidationPx"`
	Unrealized    Num  `json:"unrealizedPnl"`
	Leverage      struct {
		Type  string
		Value int
	}
}

// PerpState is the perp side of the account.
type PerpState struct {
	Time         int64
	AccountValue float64
	Withdrawable float64
	MaintMargin  float64
	Positions    []PerpPosition
}

// PerpState returns positions and margin. In unified mode AccountValue is not meaningful.
func (c *Client) PerpState(ctx context.Context, user string) (PerpState, error) {
	var s struct {
		MarginSummary              struct{ AccountValue Num }
		CrossMaintenanceMarginUsed Num
		Withdrawable               Num
		AssetPositions             []struct{ Position PerpPosition }
		Time                       int64
	}
	if err := c.info(ctx, &s, "clearinghouseState", "user", user); err != nil {
		return PerpState{}, err
	}
	out := PerpState{Time: s.Time, AccountValue: s.MarginSummary.AccountValue.F(), Withdrawable: s.Withdrawable.F(), MaintMargin: s.CrossMaintenanceMarginUsed.F()}
	for _, p := range s.AssetPositions {
		out.Positions = append(out.Positions, p.Position)
	}
	return out, nil
}

// OpenOrder is a resting order.
type OpenOrder struct {
	Coin    string
	Side    string // "B" or "A"
	LimitPx Num
	Sz      Num
	Oid     int64
	Cloid   string
	Time    int64 `json:"timestamp"`
}

// OpenOrders returns all resting orders.
func (c *Client) OpenOrders(ctx context.Context, user string) (o []OpenOrder, err error) {
	err = c.info(ctx, &o, "openOrders", "user", user)
	return
}

// Fill is one execution. A positive fee on a spot buy is charged in the base
// token; on a sell it is charged in USDC. Rebates are paid the other way round.
type Fill struct {
	Coin     string
	Px       Num
	Sz       Num
	Side     string // "B" or "A"
	Time     int64
	Oid      int64
	Tid      int64
	Cloid    string
	Crossed  bool
	Fee      Num
	FeeToken string
	Hash     string
	Dir      string // "Buy", "Close Short", "Auto-Deleveraging" and others
	// Liquidation is there when somebody was liquidated with this trade.
	Liquidation *struct{ LiquidatedUser string }
}

// FillsSince returns all fills from a time in Unix ms, oldest first. The exchange
// remembers the last 10,000 and hands out 2,000 at a time.
func (c *Client) FillsSince(ctx context.Context, user string, ms int64) ([]Fill, error) {
	var out []Fill
	for {
		var f []Fill
		if err := c.info(ctx, &f, "userFillsByTime", "user", user, "startTime", ms); err != nil {
			return nil, err
		}
		out = append(out, f...)
		if len(f) < 2000 || f[len(f)-1].Time <= ms {
			return out, nil
		}
		ms = f[len(f)-1].Time // the last block may be cut, so it comes twice; readers drop doubles
	}
}

// UserFunding is one funding payment to the account; negative means it paid.
type UserFunding struct {
	Time int64
	Coin string
	USDC Num
}

// FundingSince returns the account's funding payments from a time in Unix ms.
func (c *Client) FundingSince(ctx context.Context, user string, ms int64) ([]UserFunding, error) {
	var rows []struct {
		Time  int64
		Delta UserFunding
	}
	err := c.info(ctx, &rows, "userFunding", "user", user, "startTime", ms)
	out := make([]UserFunding, len(rows))
	for i, r := range rows {
		out[i] = r.Delta
		out[i].Time = r.Time
	}
	return out, err
}

// Role says what an address is: "user", "agent", "vault", "subAccount" or "missing".
// For an agent, which is an API wallet, it also says whose.
func (c *Client) Role(ctx context.Context, addr string) (role, owner string, err error) {
	var r struct {
		Role string
		Data struct{ User string }
	}
	err = c.info(ctx, &r, "userRole", "user", addr)
	return r.Role, strings.ToLower(r.Data.User), err
}

// Signers says which keys control a multisig account and how many must agree. An
// ordinary account has threshold 0.
func (c *Client) Signers(ctx context.Context, addr string) (threshold int, signers []string, err error) {
	var r struct {
		AuthorizedUsers []string
		Threshold       int
	}
	err = c.info(ctx, &r, "userToMultiSigSigners", "user", addr)
	return r.Threshold, r.AuthorizedUsers, err
}

// AccountMode is "unifiedAccount", "portfolioMargin", "disabled" (standard) or "default".
func (c *Client) AccountMode(ctx context.Context, user string) (mode string, err error) {
	err = c.info(ctx, &mode, "userAbstraction", "user", user)
	return
}

// Agent is an approved API wallet.
type Agent struct {
	Name       string
	Address    string
	ValidUntil int64
}

// Agents lists the account's named API wallets.
func (c *Client) Agents(ctx context.Context, user string) (a []Agent, err error) {
	err = c.info(ctx, &a, "extraAgents", "user", user)
	return
}

// Level is one price level.
type Level struct{ Px, Sz Num }

// Book is an order book snapshot, best prices first.
type Book struct {
	Coin   string
	Time   int64
	Levels [2][]Level // bids, asks
}

// L2Book returns up to 20 levels per side.
func (c *Client) L2Book(ctx context.Context, coin string) (b Book, err error) {
	err = c.info(ctx, &b, "l2Book", "coin", coin)
	return
}

// Funding is one hourly funding rate.
type Funding struct {
	Time int64
	Rate Num `json:"fundingRate"`
}

// FundingHistory returns hourly funding since a time in Unix ms.
func (c *Client) FundingHistory(ctx context.Context, coin string, ms int64) (f []Funding, err error) {
	err = c.info(ctx, &f, "fundingHistory", "coin", coin, "startTime", ms)
	return
}

// Candle is one OHLCV bar.
type Candle struct {
	T int64 `json:"t"`
	// End must be declared, or Go would read "T" into the field above.
	End int64 `json:"T"`
	O   Num   `json:"o"`
	H   Num   `json:"h"`
	L   Num   `json:"l"`
	C   Num   `json:"c"`
	V   Num   `json:"v"`
}

// Candles returns bars of an interval such as "1m" since a time in Unix ms.
func (c *Client) Candles(ctx context.Context, coin, interval string, from, to int64) (out []Candle, err error) {
	err = c.info(ctx, &out, "candleSnapshot", "req", map[string]any{"coin": coin, "interval": interval, "startTime": from, "endTime": to})
	return
}
