// Package fakehl is a small Hyperliquid for tests: REST and WebSocket, real
// signature checks, two order books and trading accounts. It can lose answers,
// refuse requests and cut connections, because the real one sometimes does.
package fakehl

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
)

// Chaos says how unreliable the exchange is. The zero value is perfect.
type Chaos struct {
	Lose   float64       // chance that an action is executed and its answer gets lost
	Refuse float64       // chance of HTTP 429 with nothing executed
	Break  float64       // chance of HTTP 500 with nothing executed
	Delay  time.Duration // longest delay before and after an action
	Cut    float64       // chance per step that all WebSockets are cut
	Halt   bool          // every new or changed order is refused; cancels work
}

// Order is a resting order.
type Order struct {
	Oid    int64
	Cloid  string
	Coin   string
	Side   core.Side
	Px, Sz float64
	Orig   float64
	Reduce bool
}

// Account is one user.
type Account struct {
	USDC, HXMR, Perp, Entry float64
	Mode                    string
	Agents                  map[string]bool
	Orders                  []*Order
	Leverage                int
	Switch                  int64 // when the dead man's switch cancels everything, 0 when not set

	fills    []map[string]any
	fundings []map[string]any
	sent     []map[string]any // transfers to other accounts
	used     int64
	volume   float64
}

// Exchange is the simulated server.
type Exchange struct {
	*httptest.Server
	Spot, Perp hl.Market

	mu     sync.Mutex
	chaos  Chaos
	r      *rand.Rand
	users  map[string]*Account
	mid    map[string]float64
	half   map[string]float64 // half spread as a fraction
	nonces map[string][]uint64
	ahead  time.Duration
	still  bool
	prem   float64              // where HXMR usually trades above Monero, as a fraction
	gone   map[string]core.Side // the side of a book in which nobody else rests
	last   int64
	id     int64
	subs   map[*client]bool
	// Actions counts what was executed, by type.
	Actions map[string]int
	// MaxHXMR is the largest value in USD that a user ever held.
	MaxHXMR float64
}

type client struct {
	c    *websocket.Conn
	out  chan []byte
	subs map[string]bool // "type:coin" or "type:user"
	stop context.CancelFunc
}

// Fees of every account.
var Fees = core.BaseFees

// New starts a server.
func New(seed uint64) *Exchange {
	e := &Exchange{
		Spot:  hl.Market{Coin: core.HXMR, Asset: 11193, Token: 1339, SzDecimals: 5, Spot: true, Name: "HXMR/USDC"},
		Perp:  hl.Market{Coin: core.XMR, Asset: 224, SzDecimals: 3, MaxLev: 5, Name: "XMR perp"},
		r:     rand.New(rand.NewPCG(seed, 1)),
		users: map[string]*Account{}, mid: map[string]float64{core.HXMR: 350, core.XMR: 350}, half: map[string]float64{core.HXMR: 0.0006, core.XMR: 0.0001},
		nonces: map[string][]uint64{}, gone: map[string]core.Side{}, subs: map[*client]bool{}, Actions: map[string]int{}, id: 1000,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /info", e.info)
	mux.HandleFunc("POST /exchange", e.exchange)
	mux.HandleFunc("/ws", e.ws)
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		now := e.clock()
		e.mu.Unlock()
		w.Header().Set("Date", now.UTC().Format(http.TimeFormat))
		mux.ServeHTTP(w, r)
	}))
	return e
}

// WS is the WebSocket address.
func (e *Exchange) WS() string { return "ws" + strings.TrimPrefix(e.URL, "http") + "/ws" }

// SetChaos changes how unreliable the exchange is.
func (e *Exchange) SetChaos(c Chaos) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.chaos = c
}

// SetClock sets the exchange's clock ahead of this computer's, or behind it.
func (e *Exchange) SetClock(ahead time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ahead, e.last = ahead, 0
}

// SetStill makes everybody else stop trading, so that no order fills.
func (e *Exchange) SetStill(yes bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.still = yes
}

// SetPremium moves HXMR to trade this far above Monero, as a fraction, and keeps it
// there.
func (e *Exchange) SetPremium(p float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.prem, e.mid[core.HXMR] = p, e.mid[core.XMR]*(1+p)
}

// SetGone takes everybody else out of one side of a book, or brings them back with 0.
func (e *Exchange) SetGone(coin string, s core.Side) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gone[coin] = s
}

// AddUser opens an account with an approved API wallet.
func (e *Exchange) AddUser(addr, agent string, usdc float64) *Account {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := &Account{USDC: usdc, Mode: "unifiedAccount", Agents: map[string]bool{strings.ToLower(agent): true}}
	e.users[strings.ToLower(addr)] = a
	return a
}

// See gives a consistent view of an account.
func (e *Exchange) See(addr string, look func(*Account)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	look(e.users[strings.ToLower(addr)])
}

// Hand trades for a user as a person does on the website: the order has no ID of the bot.
func (e *Exchange) Hand(addr, coin string, s core.Side, px, sz float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	addr = strings.ToLower(addr)
	e.fill(addr, e.users[addr], &Order{Oid: e.next(), Coin: coin, Side: s, Px: px, Sz: sz, Orig: sz}, px, sz, true)
}

// Hit lets a stranger take the best HXMR order that a user has on one side.
func (e *Exchange) Hit(addr string, s core.Side) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	addr = strings.ToLower(addr)
	var best *Order
	for _, o := range e.users[addr].Orders {
		if o.Coin == core.HXMR && o.Side == s && (best == nil || s.F()*(o.Px-best.Px) > 0) {
			best = o
		}
	}
	if best == nil {
		return false
	}
	e.fill(addr, e.users[addr], best, best.Px, best.Sz, false)
	return true
}

// Mid returns the current price of a market.
func (e *Exchange) Mid(coin string) float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.mid[coin]
}

func (e *Exchange) now() int64 {
	e.last = max(e.last+1, e.clock().UnixMilli())
	return e.last
}

func (e *Exchange) clock() time.Time { return time.Now().Add(e.ahead) }

func (e *Exchange) next() int64 { e.id++; return e.id }

func (e *Exchange) market(asset int) hl.Market {
	if asset == e.Spot.Asset {
		return e.Spot
	}
	return e.Perp
}

// levels is what other people rest in a book.
func (e *Exchange) levels(coin string, s core.Side) []core.Level {
	m := e.Spot
	if coin == core.XMR {
		m = e.Perp
	}
	var out []core.Level
	if e.gone[coin] == s {
		return out
	}
	for i := range 8 {
		d := e.half[coin] * math.Pow(1.6, float64(i))
		out = append(out, core.Level{Px: m.RoundPx(e.mid[coin]*(1-s.F()*d), s == core.Buy), Sz: 2 + float64(i)})
	}
	return out
}

// Step moves the market once: prices wander, takers trade, everybody hears of it.
func (e *Exchange) Step() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.r.Float64() < e.chaos.Cut {
		for c := range e.subs {
			c.stop()
		}
	}
	if !e.still {
		move := 1 + e.r.NormFloat64()*2e-4
		e.mid[core.XMR] *= move
		prem := e.mid[core.HXMR]/(e.mid[core.XMR]/move) - 1
		prem = e.prem + (prem-e.prem)*0.97 + e.r.NormFloat64()*3e-4
		e.mid[core.HXMR] = e.mid[core.XMR] * (1 + prem)
		e.cross()
	}
	for _, coin := range []string{core.HXMR, core.XMR} {
		if !e.still && e.r.IntN(3) == 0 {
			side := core.Side(1 - 2*e.r.IntN(2))
			reach := e.half[coin] * (1 + e.r.ExpFloat64()*4)
			e.take(coin, side, e.r.ExpFloat64()*1.5, e.mid[coin]*(1+side.F()*reach))
		}
		e.push("l2:"+coin, "l2", map[string]any{"s": map[string]any{"coin": coin, "time": e.now(), "levels": [2]any{e.wire(coin, core.Buy), e.wire(coin, core.Sell)}}})
	}
	if e.r.IntN(20) == 0 {
		e.push("activeAssetCtx:"+core.XMR, "activeAssetCtx", map[string]any{"coin": core.XMR, "ctx": map[string]any{"funding": "0.0000125", "oraclePx": num(e.mid[core.XMR]), "markPx": num(e.mid[core.XMR]), "openInterest": "1", "dayNtlVlm": "2"}})
	}
}

// Fund pays one hour of funding to everybody.
func (e *Exchange) Fund(rate float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for addr, a := range e.users {
		if a.Perp == 0 {
			continue
		}
		pay := round(-a.Perp*e.mid[core.XMR]*rate, 6)
		a.USDC += pay
		f := map[string]any{"time": e.now(), "coin": core.XMR, "usdc": num(pay), "szi": num(a.Perp), "fundingRate": num(rate)}
		a.fundings = append(a.fundings, f)
		e.push("userFundings:"+addr, "userFundings", map[string]any{"user": addr, "fundings": []any{f}})
	}
}

// wire shows one side of a book with everybody's orders in it.
func (e *Exchange) wire(coin string, s core.Side) []map[string]any {
	sizes := map[float64]float64{}
	for _, l := range e.levels(coin, s) {
		sizes[l.Px] += l.Sz
	}
	for _, a := range e.users {
		for _, o := range a.Orders {
			if o.Coin == coin && o.Side == s {
				sizes[o.Px] += o.Sz
			}
		}
	}
	px := make([]float64, 0, len(sizes))
	for p := range sizes {
		px = append(px, p)
	}
	slices.SortFunc(px, func(a, b float64) int { return int(-s.F()) * cmp(a, b) })
	out := make([]map[string]any, len(px))
	for i, p := range px {
		out[i] = map[string]any{"px": num(p), "sz": num(round(sizes[p], 5)), "n": 1}
	}
	return out
}

func cmp(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// cross fills resting orders that the market has moved through.
func (e *Exchange) cross() {
	for addr, a := range e.users {
		for _, o := range slices.Clone(a.Orders) {
			best := e.levels(o.Coin, -o.Side)[0].Px
			if o.Side.F()*(o.Px-best) >= 0 {
				e.fill(addr, a, o, o.Px, o.Sz, false)
			}
		}
	}
}

// take lets a stranger trade up to a size and a limit price. Our users' orders
// stand in line by price, in front of others at the same price.
func (e *Exchange) take(coin string, s core.Side, sz, limit float64) {
	for sz > 1e-6 {
		var who string
		var hit *Order
		for addr, a := range e.users {
			for _, o := range a.Orders {
				if o.Coin == coin && o.Side == -s && s.F()*(o.Px-limit) <= 0 && (hit == nil || s.F()*(o.Px-hit.Px) < 0) {
					who, hit = addr, o
				}
			}
		}
		foreign := e.levels(coin, -s)
		i := slices.IndexFunc(foreign, func(l core.Level) bool { return s.F()*(l.Px-limit) <= 0 })
		if hit == nil && i < 0 {
			return
		}
		if hit == nil || i >= 0 && s.F()*(foreign[i].Px-hit.Px) < 0 && e.r.IntN(2) == 0 {
			q := math.Min(sz, foreign[i].Sz)
			e.trade(coin, s, foreign[i].Px, round(q, 3), e.next())
			sz -= foreign[i].Sz
			if hit == nil {
				return
			}
			continue
		}
		dec := map[string]int{core.HXMR: 5, core.XMR: 3}[coin]
		q := round(math.Min(sz, hit.Sz), dec)
		if q <= 0 {
			return
		}
		e.fill(who, e.users[who], hit, hit.Px, q, false)
		sz -= q
	}
}

func (e *Exchange) trade(coin string, s core.Side, px, sz float64, tid int64) {
	e.push("trades:"+coin, "trades", []any{map[string]any{"coin": coin, "side": letter(s), "px": num(px), "sz": num(sz), "time": e.now(), "tid": tid, "users": [2]string{"0xa", "0xb"}}})
}

// fill executes part of an order, with the exchange's own bookkeeping.
func (e *Exchange) fill(addr string, a *Account, o *Order, px, sz float64, taker bool) {
	rate := map[bool]map[string]float64{false: {core.HXMR: Fees.SpotMaker, core.XMR: Fees.PerpMaker}, true: {core.HXMR: Fees.SpotTaker, core.XMR: Fees.PerpTaker}}[taker][o.Coin]
	fee, token := round(rate*px*sz, 6), "USDC"
	switch o.Coin {
	case core.HXMR:
		if o.Side == core.Buy {
			fee, token = round(rate*sz, 8), "HXMR"
			a.HXMR += sz - fee
			a.USDC -= px * sz
		} else {
			a.HXMR -= sz
			a.USDC += px*sz - fee
		}
	case core.XMR:
		q := o.Side.F() * sz
		if a.Perp*q < 0 { // closing
			c := math.Min(math.Abs(a.Perp), sz)
			a.USDC += c * (px - a.Entry) * sign(a.Perp)
			if sz > math.Abs(a.Perp)+1e-12 {
				a.Entry = px
			}
		} else {
			a.Entry = (a.Entry*math.Abs(a.Perp) + px*sz) / (math.Abs(a.Perp) + sz)
		}
		a.Perp = round(a.Perp+q, 3)
		if a.Perp == 0 {
			a.Entry = 0
		}
		a.USDC -= fee
	}
	o.Sz = round(o.Sz-sz, 5)
	a.volume += px * sz
	e.MaxHXMR = math.Max(e.MaxHXMR, a.HXMR*e.mid[core.HXMR])
	tid := e.next()
	f := map[string]any{"coin": o.Coin, "px": num(px), "sz": num(sz), "side": letter(o.Side), "time": e.now(), "oid": o.Oid, "crossed": taker, "fee": num(fee), "tid": tid, "feeToken": token, "cloid": o.Cloid}
	a.fills = append(a.fills, f)
	e.trade(o.Coin, map[bool]core.Side{true: o.Side, false: -o.Side}[taker], px, sz, tid)
	e.push("userFills:"+addr, "userFills", map[string]any{"user": addr, "fills": []any{f}})
	if o.Sz <= 0 {
		e.remove(a, o)
		e.update(addr, o, "filled")
	}
}

func sign(x float64) float64 {
	if x < 0 {
		return -1
	}
	return 1
}

func (e *Exchange) remove(a *Account, o *Order) {
	a.Orders = slices.DeleteFunc(a.Orders, func(x *Order) bool { return x == o })
}

func (e *Exchange) update(addr string, o *Order, status string) {
	e.push("orderUpdates:"+addr, "orderUpdates", []any{map[string]any{"order": map[string]any{"coin": o.Coin, "side": letter(o.Side), "limitPx": num(o.Px), "sz": num(o.Sz), "oid": o.Oid, "cloid": o.Cloid, "origSz": num(o.Orig)}, "status": status, "statusTimestamp": e.now()}})
}

func letter(s core.Side) string {
	if s == core.Buy {
		return "B"
	}
	return "A"
}

func num(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }

func round(x float64, dec int) float64 {
	k := math.Pow10(dec)
	return math.Round(x*k) / k
}

func (e *Exchange) info(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Type, User, Coin string
		StartTime        int64
		Req              struct {
			Coin               string
			StartTime, EndTime int64
		}
	}
	if json.NewDecoder(r.Body).Decode(&q) != nil {
		http.Error(w, "bad request", http.StatusUnprocessableEntity)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.r.Float64() < e.chaos.Break {
		http.Error(w, "broken", http.StatusBadGateway)
		return
	}
	a := e.users[strings.ToLower(q.User)]
	if a == nil {
		a = &Account{Mode: "default"}
	}
	upnl := a.Perp * (e.mid[core.XMR] - a.Entry)
	if a.Perp == 0 {
		upnl = 0
	}
	since := func(rows []map[string]any) []map[string]any {
		out := []map[string]any{}
		for _, f := range rows {
			if f["time"].(int64) >= q.StartTime {
				out = append(out, f)
			}
		}
		return out
	}
	var out any
	switch q.Type {
	case "spotMeta":
		out = map[string]any{"tokens": []any{map[string]any{"name": "USDC", "index": 0, "tokenId": "0x6d1e7cde53ba9467b783cb7c530ce054"}, map[string]any{"name": "HXMR", "szDecimals": 5, "index": 1339, "tokenId": core.HXMRToken}},
			"universe": []any{map[string]any{"name": core.HXMR, "tokens": []int{1339, 0}, "index": 1193}}}
	case "meta":
		u := make([]any, 225)
		for i := range u {
			u[i] = map[string]any{"name": "X" + strconv.Itoa(i), "szDecimals": 2, "maxLeverage": 3}
		}
		u[224] = map[string]any{"name": "XMR", "szDecimals": 3, "maxLeverage": 5}
		out = map[string]any{"universe": u}
	case "spotClearinghouseState":
		out = map[string]any{"balances": []any{map[string]any{"coin": "USDC", "token": 0, "total": num(round(a.USDC+upnl, 8)), "hold": "0"}, map[string]any{"coin": "HXMR", "token": 1339, "total": num(round(a.HXMR, 10)), "hold": num(a.offered())}}}
	case "clearinghouseState":
		pos := []any{}
		if a.Perp != 0 {
			pos = append(pos, map[string]any{"type": "oneWay", "position": map[string]any{"coin": "XMR", "szi": num(a.Perp), "entryPx": num(a.Entry), "unrealizedPnl": num(upnl), "liquidationPx": nil, "leverage": map[string]any{"type": "cross", "value": 5}}})
		}
		out = map[string]any{"marginSummary": map[string]any{"accountValue": "0"}, "crossMaintenanceMarginUsed": "0", "withdrawable": "0", "assetPositions": pos, "time": e.now()}
	case "userFees":
		out = map[string]any{"userCrossRate": num(Fees.PerpTaker), "userAddRate": num(Fees.PerpMaker), "userSpotCrossRate": num(Fees.SpotTaker), "userSpotAddRate": num(Fees.SpotMaker), "activeReferralDiscount": "0"}
	case "userRateLimit":
		out = map[string]any{"cumVlm": num(a.volume), "nRequestsUsed": a.used, "nRequestsCap": 10000 + int64(a.volume)}
	case "openOrders":
		rows := []any{}
		for _, o := range a.Orders {
			rows = append(rows, map[string]any{"coin": o.Coin, "side": letter(o.Side), "limitPx": num(o.Px), "sz": num(o.Sz), "oid": o.Oid, "cloid": o.Cloid, "timestamp": e.last})
		}
		out = rows
	case "userFillsByTime":
		out = since(a.fills)
	case "userNonFundingLedgerUpdates":
		rows := []any{}
		for _, f := range since(a.sent) {
			rows = append(rows, map[string]any{"time": f["time"], "hash": "0x0", "delta": f})
		}
		out = rows
	case "userFunding":
		rows := []any{}
		for _, f := range since(a.fundings) {
			rows = append(rows, map[string]any{"time": f["time"], "hash": "0x0", "delta": f})
		}
		out = rows
	case "userAbstraction":
		out = a.Mode
	case "userRole":
		who := strings.ToLower(q.User)
		out = map[string]any{"role": map[bool]string{true: "user", false: "missing"}[e.users[who] != nil]}
		for owner, u := range e.users {
			if u.Agents[who] {
				out = map[string]any{"role": "agent", "data": map[string]any{"user": owner}}
			}
		}
	case "extraAgents":
		rows := []any{}
		for x := range a.Agents {
			rows = append(rows, map[string]any{"name": "WagyuBot", "address": x, "validUntil": e.clock().Add(1000 * time.Hour).UnixMilli()})
		}
		out = rows
	case "candleSnapshot":
		rows := []any{}
		end := e.clock().UnixMilli() / 60_000 * 60_000
		for t := max(q.Req.StartTime/60_000*60_000, end-300*60_000); t < end; t += 60_000 {
			px := e.mid[q.Req.Coin]
			if q.Req.Coin == core.HXMR {
				px *= 1 + math.Sin(float64(t)/1e6)*8e-4
			}
			rows = append(rows, map[string]any{"t": t, "T": t + 59_999, "o": num(px), "h": num(px), "l": num(px), "c": num(px), "v": "1"})
		}
		out = rows
	case "fundingHistory":
		rows := []any{}
		for t := (max(q.StartTime, e.clock().UnixMilli()-86_400_000)/3_600_000 + 1) * 3_600_000; t < e.clock().UnixMilli(); t += 3_600_000 {
			rows = append(rows, map[string]any{"coin": q.Coin, "fundingRate": "0.0000125", "premium": "0", "time": t + 20})
		}
		out = rows
	case "exchangeStatus":
		out = map[string]any{"time": e.now(), "specialStatuses": nil}
	default:
		http.Error(w, "unknown type "+q.Type, http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (e *Exchange) exchange(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Action       json.RawMessage
		Nonce        uint64
		Signature    hl.Signature
		ExpiresAfter uint64
	}
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	e.mu.Lock()
	c, before, after := e.chaos, e.r.Float64(), e.r.Float64()
	refuse, broken, lose := e.r.Float64() < c.Refuse, e.r.Float64() < c.Break, e.r.Float64() < c.Lose
	e.mu.Unlock()
	time.Sleep(time.Duration(before * float64(c.Delay)))
	switch {
	case refuse:
		http.Error(w, "null", http.StatusTooManyRequests)
		return
	case broken:
		http.Error(w, "broken", http.StatusBadGateway)
		return
	}
	statuses, err := e.act(q.Action, q.Nonce, q.ExpiresAfter, q.Signature)
	time.Sleep(time.Duration(after * float64(c.Delay)))
	if lose {
		if h, ok := w.(http.Hijacker); ok {
			if conn, _, e := h.Hijack(); e == nil {
				conn.Close()
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "err", "response": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "response": map[string]any{"type": "x", "data": map[string]any{"statuses": statuses}}})
}

type orderWire struct {
	A int
	B bool
	P hl.Num
	S hl.Num
	R bool
	T struct{ Limit struct{ Tif string } }
	C string
}

func (e *Exchange) act(raw json.RawMessage, nonce, expires uint64, sig hl.Signature) ([]any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var a struct {
		Type     string
		Orders   []orderWire
		Modifies []struct {
			Oid   string
			Order orderWire
		}
		Cancels []struct {
			Asset int
			Cloid string
		}
		Leverage    int
		Abstraction string
		Time        int64
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	if a.Type == "approveAgent" {
		var ap hl.ApproveAgent
		if err := json.Unmarshal(raw, &ap); err != nil {
			return nil, err
		}
		who, err := ap.Signer(sig)
		if err != nil {
			return nil, err
		}
		u := e.users[who]
		if u == nil {
			return nil, fmt.Errorf("Must deposit before performing actions. User: %s", who)
		}
		u.Agents[strings.ToLower(ap.AgentAddress)] = true
		return nil, nil
	}
	if a.Type == "spotSend" {
		return nil, e.spotSend(raw, nonce, sig)
	}
	now := uint64(e.clock().UnixMilli())
	if expires != 0 && now > expires {
		return nil, fmt.Errorf("Action expired")
	}
	agent, err := hl.SignerL1(raw, nonce, expires, sig, true)
	if err != nil {
		return nil, err
	}
	var addr string
	var u *Account
	for x, y := range e.users {
		if y.Agents[agent] {
			addr, u = x, y
		}
	}
	if u == nil {
		return nil, fmt.Errorf("User or API Wallet %s does not exist.", agent)
	}
	if nonce < now-2*86_400_000 || nonce > now+86_400_000 {
		return nil, fmt.Errorf("Invalid nonce: %d", nonce)
	}
	used := e.nonces[agent]
	if slices.Contains(used, nonce) || len(used) == 100 && nonce < slices.Min(used) {
		return nil, fmt.Errorf("Invalid nonce: duplicate nonce %d", nonce)
	}
	if used = append(used, nonce); len(used) > 100 {
		used = slices.Delete(used, slices.Index(used, slices.Min(used)), slices.Index(used, slices.Min(used))+1)
	}
	e.nonces[agent] = used
	e.Actions[a.Type]++
	bad := func(s string) any { return map[string]any{"error": s} }
	var out []any
	switch a.Type {
	case "order":
		for _, o := range a.Orders {
			u.used++
			out = append(out, e.place(addr, u, o))
		}
	case "batchModify":
		for _, m := range a.Modifies {
			u.used++
			old := find(u, m.Oid)
			if old == nil {
				out = append(out, bad("Cannot modify canceled or filled order"))
				continue
			}
			e.remove(u, old)
			res := e.place(addr, u, m.Order)
			if x, no := res.(map[string]any)["error"]; no && e.r.IntN(2) == 0 {
				u.Orders = append(u.Orders, old) // we do not know if the real one keeps it, so do either
				_ = x
			} else {
				e.update(addr, old, "canceled")
			}
			out = append(out, res)
		}
	case "cancelByCloid":
		for _, c := range a.Cancels {
			u.used++
			o := find(u, c.Cloid)
			if o == nil || e.marketOf(o.Coin).Asset != c.Asset {
				out = append(out, bad("Order was never placed, already canceled, or filled. asset="+strconv.Itoa(c.Asset)))
				continue
			}
			e.remove(u, o)
			e.update(addr, o, "canceled")
			out = append(out, "success")
		}
	case "scheduleCancel":
		u.Switch = a.Time
	case "updateLeverage":
		u.Leverage = a.Leverage
	case "agentSetAbstraction":
		u.Mode = map[string]string{"i": "disabled", "u": "unifiedAccount", "p": "portfolioMargin"}[a.Abstraction]
	default:
		return nil, fmt.Errorf("unknown action %s", a.Type)
	}
	return out, nil
}

// offered is the HXMR that rests in offers and so cannot be sent.
func (a *Account) offered() (n float64) {
	for _, o := range a.Orders {
		if o.Coin == core.HXMR && o.Side == core.Sell {
			n += o.Sz
		}
	}
	return round(n, 10)
}

// spotSend moves HXMR to another address, when the wallet of the account itself signed
// that. A first send to an address costs 1 USDC, as at the real exchange.
func (e *Exchange) spotSend(raw json.RawMessage, nonce uint64, sig hl.Signature) error {
	var t hl.SpotSend
	if err := json.Unmarshal(raw, &t); err != nil {
		return err
	}
	who, err := t.Signer(sig)
	if err != nil {
		return err
	}
	u := e.users[who]
	if u == nil {
		return fmt.Errorf("Must deposit before performing actions. User: %s", who)
	}
	amount, err := strconv.ParseFloat(t.Amount, 64)
	switch {
	case err != nil || t.Time != nonce || t.Token != "HXMR:"+core.HXMRToken || amount <= 0:
		return fmt.Errorf("Invalid spot send")
	case slices.Contains(e.nonces[who], nonce):
		return fmt.Errorf("Invalid nonce: duplicate nonce %d", nonce)
	case amount > u.HXMR-u.offered()+1e-9:
		return fmt.Errorf("Insufficient balance for token transfer")
	}
	e.nonces[who] = append(e.nonces[who], nonce)
	e.Actions[t.Type]++
	to := strings.ToLower(t.Destination)
	fee := 0.0
	if e.users[to] == nil {
		e.users[to] = &Account{Mode: "default"}
		fee = 1
	}
	u.HXMR, u.USDC = round(u.HXMR-amount, 10), u.USDC-fee
	e.users[to].HXMR = round(e.users[to].HXMR+amount, 10)
	u.sent = append(u.sent, map[string]any{"time": e.now(), "type": "spotTransfer", "token": "HXMR", "amount": t.Amount, "user": who, "destination": to, "fee": num(fee)})
	return nil
}

func (e *Exchange) marketOf(coin string) hl.Market {
	if coin == core.HXMR {
		return e.Spot
	}
	return e.Perp
}

func find(a *Account, cloid string) *Order {
	for _, o := range a.Orders {
		if o.Cloid == cloid {
			return o
		}
	}
	return nil
}

func (e *Exchange) place(addr string, a *Account, w orderWire) any {
	m := e.market(w.A)
	bad := func(s string, v ...any) any {
		return map[string]any{"error": fmt.Sprintf(s, v...) + " asset=" + strconv.Itoa(w.A)}
	}
	o := &Order{Oid: e.next(), Cloid: w.C, Coin: m.Coin, Side: core.Sell, Px: w.P.F(), Sz: w.S.F(), Orig: w.S.F(), Reduce: w.R}
	if w.B {
		o.Side = core.Buy
	}
	switch {
	case e.chaos.Halt:
		return bad("Trading is halted.")
	case o.Cloid != "" && find(a, o.Cloid) != nil:
		return bad("Duplicate client order ID.")
	case !core.SamePx(m.RoundPx(o.Px, true), o.Px):
		return bad("Price must be divisible by tick size.")
	case !core.SamePx(m.RoundSz(o.Sz), o.Sz) || o.Sz <= 0:
		return bad("Order has invalid size.")
	case o.Px*o.Sz < 9.99 && !(o.Reduce && core.SamePx(o.Sz, math.Abs(a.Perp))): // what closes a position exactly may be smaller
		return bad("Order must have minimum value of $10.")
	}
	if o.Reduce {
		if a.Perp*o.Side.F() >= 0 {
			return bad("Reduce only order would increase position.")
		}
		o.Sz = math.Min(o.Sz, math.Abs(a.Perp))
	}
	if m.Spot {
		coins, usd := a.HXMR, a.USDC
		for _, x := range a.Orders {
			if x.Coin == m.Coin && x.Side == core.Sell {
				coins -= x.Sz
			} else if x.Coin == m.Coin {
				usd -= x.Sz * x.Px
			}
		}
		if o.Side == core.Sell && o.Sz > coins+1e-9 || o.Side == core.Buy && o.Sz*o.Px > usd {
			return bad("Insufficient spot balance")
		}
	}
	other := e.levels(m.Coin, -o.Side)
	crosses := len(other) > 0 && o.Side.F()*(o.Px-other[0].Px) >= 0
	if w.T.Limit.Tif == "Alo" {
		if crosses {
			return bad("Post only order would have immediately matched, bbo was %s@%s.", num(e.levels(m.Coin, core.Buy)[0].Px), num(e.levels(m.Coin, core.Sell)[0].Px))
		}
		a.Orders = append(a.Orders, o)
		e.update(addr, o, "open")
		return map[string]any{"resting": map[string]any{"oid": o.Oid, "cloid": o.Cloid}}
	}
	var got, cost float64
	for _, l := range other {
		if o.Side.F()*(o.Px-l.Px) < 0 || o.Sz <= 0 {
			break
		}
		q := math.Min(l.Sz, o.Sz)
		e.fill(addr, a, o, l.Px, round(q, m.SzDecimals), true)
		got, cost = got+q, cost+q*l.Px
	}
	if got == 0 {
		return bad("Order could not immediately match against any resting orders.")
	}
	return map[string]any{"filled": map[string]any{"totalSz": num(round(got, 5)), "avgPx": num(cost / got), "oid": o.Oid, "cloid": o.Cloid}}
}

func (e *Exchange) ws(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	c := &client{c: conn, out: make(chan []byte, 1000), subs: map[string]bool{}, stop: stop}
	e.mu.Lock()
	e.subs[c] = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.subs, c)
		e.mu.Unlock()
		stop()
		conn.CloseNow()
	}()
	go func() {
		for {
			select {
			case <-ctx.Done():
				conn.CloseNow()
				return
			case b := <-c.out:
				if conn.Write(ctx, websocket.MessageText, b) != nil {
					return
				}
			}
		}
	}()
	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var m struct {
			Method       string
			Subscription struct{ Type, Coin, C, User string }
		}
		_ = json.Unmarshal(b, &m)
		if m.Method == "ping" {
			c.out <- []byte(`{"channel":"pong"}`)
			continue
		}
		s := m.Subscription
		key := s.Type + ":" + s.Coin + s.C + strings.ToLower(s.User)
		e.mu.Lock()
		c.subs[key] = true
		if s.Type == "userFills" || s.Type == "userFundings" { // history comes first
			rows := []map[string]any{}
			name := "fills"
			if a := e.users[strings.ToLower(s.User)]; a != nil {
				rows = append(rows, a.fills...)
				if s.Type == "userFundings" {
					name, rows = "fundings", a.fundings
				}
			}
			e.send(c, s.Type, map[string]any{"isSnapshot": true, "user": s.User, name: rows})
		}
		e.mu.Unlock()
	}
}

func (e *Exchange) push(key, channel string, data any) {
	for c := range e.subs {
		if c.subs[key] {
			e.send(c, channel, data)
		}
	}
}

func (e *Exchange) send(c *client, channel string, data any) {
	b, _ := json.Marshal(map[string]any{"channel": channel, "data": data})
	select {
	case c.out <- b:
	default:
		c.stop() // too slow, like the real one
	}
}
