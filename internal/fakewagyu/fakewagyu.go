// Package fakewagyu is a Wagyu that moves no money, for the tests and the demo. It answers
// the routes that the bot asks, with the same forms and refusals, and lets a test lose an
// answer, change what an order says or take it through its states.
package fakewagyu

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Coin is a coin of the catalogue, with what one of it costs; 0 means that nobody knows.
type Coin struct {
	wagyu.Token
	Price float64
}

// Fault is how a request fails. With Drop the request is carried out and the answer is
// lost on the way back.
type Fault struct {
	Status  int
	Code    string
	Message string
	Retry   int
	Drop    bool
}

// The names of requests, for faults and counts.
const (
	Tokens = "tokens"
	Quote  = "quote"
	Routes = "routes"
	Create = "create"
	Read   = "read"
	Refund = "refund"
)

type order struct {
	wagyu.Order
	session string
}

// Server is the false Wagyu.
type Server struct {
	URL string
	srv *httptest.Server

	mu     sync.Mutex
	now    func() time.Time
	coins  []Coin
	routes []wagyu.Route
	orders []*order
	faults map[string]Fault
	counts map[string]int
	bodies []string
	agents []string
	change func(*wagyu.Order) // what a new order says instead of what was asked
	answer func(map[string]any)
	before func(string) // runs at the start of a request
	back   []string     // the refund addresses that were given
	paused bool         // the bridge is switched off
}

// New starts a false Wagyu with a small catalogue.
func New(coins ...Coin) *Server {
	s := &Server{now: time.Now, coins: append(slices.Clone(Catalogue), coins...), faults: map[string]Fault{}, counts: map[string]int{},
		routes: []wagyu.Route{{FromChain: wagyu.Ethereum, FromToken: "0x6982508145454ce325ddbe47a25d4ec3d2311933", ToChain: wagyu.Hyperliquid, ToToken: wagyu.USDC, Median: 94.7}}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/swaps/assets/tokens", s.handle(Tokens, s.tokens))
	mux.HandleFunc("POST /v2/swaps/quote", s.handle(Quote, s.quote))
	mux.HandleFunc("GET /v2/swaps/route-stats", s.handle(Routes, func(*http.Request, []byte) (any, *Fault) { return map[string]any{"routes": s.routes}, nil }))
	mux.HandleFunc("POST /v2/swaps", s.handle(Create, s.create))
	mux.HandleFunc("GET /v2/swaps/{id}", s.handle(Read, s.read))
	s.bridgeRoutes(mux)
	mux.HandleFunc("PUT /v2/orders/{id}/refund-address", s.handle(Refund, s.refund))
	s.srv = httptest.NewServer(mux)
	s.URL = s.srv.URL
	return s
}

// Add puts coins in the catalogue, but none that it has already.
func (s *Server) Add(coins ...Coin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range coins {
		if s.find(c.ChainID, c.Address) == nil {
			s.coins = append(s.coins, c)
		}
	}
}

// Price sets what one coin of the catalogue costs, as a market moves.
func (s *Server) Price(chain int64, address string, price float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.find(chain, address).Price = price
}

// Client returns a client that asks this server.
func (s *Server) Client() *wagyu.Client { return wagyu.At(s.URL, s.srv.Client()) }

// Close ends it.
func (s *Server) Close() { s.srv.Close() }

// Clock sets the time by which orders end.
func (s *Server) Clock(now func() time.Time) { s.mu.Lock(); s.now = now; s.mu.Unlock() }

// Fail makes a kind of request fail until Mend.
func (s *Server) Fail(what string, f Fault) { s.mu.Lock(); s.faults[what] = f; s.mu.Unlock() }

// Mend ends a fault.
func (s *Server) Mend(what string) { s.mu.Lock(); delete(s.faults, what); s.mu.Unlock() }

// Change makes new orders say something else than what was asked.
func (s *Server) Change(f func(*wagyu.Order)) { s.mu.Lock(); s.change = f; s.mu.Unlock() }

// Answer changes what the answer to a new order says.
func (s *Server) Answer(f func(map[string]any)) { s.mu.Lock(); s.answer = f; s.mu.Unlock() }

// Before runs f at the start of every request of a kind.
func (s *Server) Before(f func(what string)) { s.mu.Lock(); s.before = f; s.mu.Unlock() }

// Count says how often a kind of request came.
func (s *Server) Count(what string) int { s.mu.Lock(); defer s.mu.Unlock(); return s.counts[what] }

// Bodies are the bodies of the new orders, byte for byte.
func (s *Server) Bodies() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.bodies) }

// Agents are the User-Agents that asked.
func (s *Server) Agents() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.agents) }

// Returns are the addresses that refunds were sent to.
func (s *Server) Returns() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.back) }

// Sessions are the secrets that own the orders, in the order of their making.
func (s *Server) Sessions() (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.orders {
		out = append(out, o.session)
	}
	return out
}

// See changes the newest order, as the world would.
func (s *Server) See(change func(*wagyu.Order)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.orders[len(s.orders)-1].Order)
}

// Newest is a copy of the newest order, or nil.
func (s *Server) Newest() *wagyu.Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.orders) == 0 {
		return nil
	}
	o := s.orders[len(s.orders)-1].Order
	return &o
}

type handler func(r *http.Request, body []byte) (any, *Fault)

func (s *Server) handle(what string, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		before := s.before
		s.mu.Unlock()
		if before != nil {
			before(what)
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		s.mu.Lock()
		defer s.mu.Unlock()
		s.counts[what]++
		s.agents = append(s.agents, r.UserAgent())
		f, failing := s.faults[what]
		var out any
		var refused *Fault
		if failing && !f.Drop {
			refused = &f
		} else {
			out, refused = h(r, body)
		}
		if failing && f.Drop {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		if refused != nil {
			if refused.Retry > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(refused.Retry))
			}
			w.WriteHeader(refused.Status)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": refused.Code, "error": refused.Message})
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

func invalid(text string) *Fault {
	return &Fault{Status: 400, Code: "invalid_request", Message: text}
}

// same compares two addresses of a chain.
func same(chain int64, a, b string) bool {
	if chain == wagyu.Solana {
		return a == b
	}
	return strings.EqualFold(a, b)
}

func (s *Server) find(chain int64, address string) *Coin {
	for i := range s.coins {
		if c := &s.coins[i]; c.ChainID == chain && same(chain, c.Address, address) {
			return c
		}
	}
	return nil
}

func (s *Server) tokens(r *http.Request, _ []byte) (any, *Fault) {
	chain, _ := strconv.ParseInt(r.URL.Query().Get("chainId"), 10, 64)
	q := strings.ToLower(r.URL.Query().Get("q"))
	out := []wagyu.Token{}
	for _, c := range s.coins {
		if c.ChainID == chain && (strings.ToLower(c.Address) == q || strings.ToLower(c.Symbol) == q || strings.Contains(strings.ToLower(c.Name), q)) {
			out = append(out, c.Token)
		}
	}
	return map[string]any{"tokens": out, "total": len(out)}, nil
}

func (s *Server) swap(body []byte) (wagyu.Swap, *Coin, *big.Int, *Fault) {
	var q wagyu.Swap
	if json.Unmarshal(body, &q) != nil {
		return q, nil, nil, invalid("Invalid request.")
	}
	amount, ok := new(big.Int).SetString(q.Amount, 10)
	if !ok || amount.Sign() <= 0 {
		return q, nil, nil, invalid("invalid body/fromAmount: Expected a positive atomic integer amount.")
	}
	c := s.find(q.FromChain, q.FromToken)
	if c == nil {
		return q, nil, nil, invalid("unknown token on chain " + strconv.FormatInt(q.FromChain, 10))
	}
	return q, c, amount, nil
}

// worth is what an amount of a coin is worth in dollars.
func worth(c *Coin, amount *big.Int) float64 {
	whole, _ := new(big.Rat).SetFrac(amount, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(c.Decimals)), nil)).Float64()
	return whole * c.Price
}

// out is what arrives for an amount: a little less than it is worth, less a fixed part.
func out(c *Coin, usd float64) float64 {
	fixed := 2.3
	if strings.HasPrefix(c.Symbol, "USD") && c.ChainID != wagyu.Solana {
		fixed = 0.19
	}
	return math.Round((usd*0.998-fixed)*100) / 100
}

func (s *Server) quote(_ *http.Request, body []byte) (any, *Fault) {
	_, c, amount, f := s.swap(body)
	if f != nil {
		return nil, f
	}
	usd := worth(c, amount)
	noRoute := &Fault{Status: 400, Code: "no_route", Message: "No route is currently available."}
	if c.Price == 0 { // Wagyu quotes what it has no price for, but says nothing in dollars
		return map[string]any{"toAmount": "770000000", "fromAmountUsd": nil, "toAmountUsd": "7.70", "minDepositUsd": 20}, nil
	}
	got := out(c, usd)
	if got <= 0 {
		return nil, noRoute
	}
	return map[string]any{"toAmount": strconv.FormatInt(int64(math.Round(got*1e8)), 10), "fromAmountUsd": fmt.Sprintf("%.2f", usd),
		"toAmountUsd": fmt.Sprintf("%.2f", got), "minDepositUsd": 20}, nil
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// address makes a deposit address of a chain.
func address(chain int64) string {
	if chain == wagyu.Solana {
		// Base58 has no 0, so the hex digits are moved out of its way.
		return "D" + strings.NewReplacer("0", "z").Replace(random(21))
	}
	return "0x" + random(20)
}

func (s *Server) create(_ *http.Request, body []byte) (any, *Fault) {
	s.bodies = append(s.bodies, string(body))
	q, c, _, f := s.swap(body)
	if f != nil {
		return nil, f
	}
	o := &order{session: random(16), Order: wagyu.Order{
		OrderID: "ord_" + random(8), ToAddress: q.To, DepositAddress: address(q.FromChain),
		FromChain: q.FromChain, DepositChain: q.FromChain, ToChain: q.ToChain, FromToken: q.FromToken, DepositToken: q.FromToken,
		ToToken: q.ToToken, FromAmount: q.Amount, DepositAmount: q.Amount, Decimals: c.Decimals, ToDecimals: wagyu.USDCDecimals,
		ExpiresAt: s.now().Add(time.Hour).UTC().Format(time.RFC3339Nano), State: wagyu.State{Kind: "awaiting_deposit"},
	}}
	answer := map[string]any{"orderId": o.OrderID, "sessionId": o.session, "depositAddress": o.DepositAddress, "expiresAt": o.ExpiresAt,
		"depositAmount": o.DepositAmount, "customerState": o.State, "status": "awaiting_deposit", "toAddress": o.ToAddress}
	if s.change != nil {
		s.change(&o.Order)
	}
	if s.answer != nil {
		s.answer(answer)
	}
	s.orders = append(s.orders, o)
	return answer, nil
}

func (s *Server) owned(r *http.Request) (*order, *Fault) {
	for _, o := range s.orders {
		if o.OrderID == r.PathValue("id") && o.session == r.Header.Get("X-Session-ID") {
			return o, nil
		}
	}
	return nil, &Fault{Status: 404, Code: "not_found", Message: "Not found."}
}

func (s *Server) read(r *http.Request, _ []byte) (any, *Fault) {
	o, f := s.owned(r)
	if f != nil {
		return nil, f
	}
	// The real read carries the session too.
	b, _ := json.Marshal(o.Order)
	var all map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber() // a figure goes out as it was put in, however long
	_ = d.Decode(&all)
	all["sessionId"], all["product"], all["errorMessage"] = o.session, "swap", nil
	if o.Direction != "" {
		all["product"] = "bridge"
	}
	return all, nil
}

func (s *Server) refund(r *http.Request, body []byte) (any, *Fault) {
	o, f := s.owned(r)
	if f != nil {
		return nil, f
	}
	var q struct {
		Address string `json:"refundAddress"`
	}
	if json.Unmarshal(body, &q) != nil || q.Address == "" {
		return nil, invalid("Invalid request.")
	}
	if o.State.Kind != "action_required" || o.State.Action != "refund_address" {
		return nil, &Fault{Status: 409, Code: "conflict", Message: "This order does not ask for a refund address."}
	}
	s.back = append(s.back, q.Address)
	o.State = wagyu.State{Kind: "paused", Reason: "preparing_refund"}
	return map[string]any{"ok": true, "refundAddress": q.Address}, nil
}

// Catalogue is a few real coins with their real addresses, and prices that are made up.
var Catalogue = []Coin{
	{wagyu.Token{ChainID: wagyu.Ethereum, Address: "0x6982508145454Ce325dDbE47a25d4ec3d2311933", Symbol: "PEPE", Name: "Pepe", Decimals: 18}, 0.00000375},
	{wagyu.Token{ChainID: wagyu.Ethereum, Address: "0x95aD61b0a150d79219dCF64E1E6Cc01f0B64C4cE", Symbol: "SHIB", Name: "Shiba Inu", Decimals: 18}, 0.0000031},
	{wagyu.Token{ChainID: wagyu.Ethereum, Address: "0x0000000000000000000000000000000000000000", Symbol: "ETH", Name: "Ether", Decimals: 18}, 1557.59},
	{wagyu.Token{ChainID: wagyu.Ethereum, Address: "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48", Symbol: "USDC", Name: "USD Coin", Decimals: 6}, 0.9996},
	{wagyu.Token{ChainID: wagyu.Solana, Address: "DezXAZ8z7PnrnRJjz3wXBoRgixCa6xjnB7YaB1pPB263", Symbol: "Bonk", Name: "Bonk", Decimals: 5}, 0.0000019},
	{wagyu.Token{ChainID: wagyu.Solana, Address: "11111111111111111111111111111111", Symbol: "SOL", Name: "Solana", Decimals: 9}, 71.2},
}
