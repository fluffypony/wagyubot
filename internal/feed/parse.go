// Package feed turns public market data into engine events. Every source hands
// over raw messages, and one parser reads them, so a recording replays through
// exactly the code that runs live.
package feed

import (
	"compress/flate"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
)

// Raw is one message as it arrived. The field names keep recordings small.
type Raw struct {
	T    int64           `json:"r"` // arrival, Unix ms
	Src  string          `json:"s"`
	Data json.RawMessage `json:"d"`
	Wire int             `json:"-"` // which connection of the live account it came from
}

// Parser converts raw messages. It keeps the books that diffs apply to and the
// two halves of Wagyu's status.
type Parser struct {
	books  map[string]*core.Book
	status core.StatusEvent
}

// NewParser returns an empty parser.
func NewParser() *Parser { return &Parser{books: map[string]*core.Book{}} }

type wireLevel struct{ Px, Sz hl.Num }

type wireBook struct {
	Coin   string
	Time   int64
	Levels [2][]wireLevel
}

type wireDiff struct {
	C string `json:"c"`
	T int64  `json:"t"`
	L [2][]struct {
		P hl.Num `json:"p"`
		S hl.Num `json:"s"`
	} `json:"l"`
	R [2][]int `json:"r"`
}

// Parse returns the events in a message. Unknown sources give no events.
func (p *Parser) Parse(r Raw) ([]core.Event, error) {
	one := func(e core.Event, err error) ([]core.Event, error) {
		if err != nil || e == nil {
			return nil, err
		}
		return []core.Event{e}, nil
	}
	switch r.Src {
	case "tick":
		return []core.Event{core.TickEvent{}}, nil
	case "link":
		var e core.LinkEvent
		err := json.Unmarshal(r.Data, &e)
		if err == nil && !e.Up && e.Feed == "hyperliquid" {
			clear(p.books) // diffs are useless after a gap
		}
		return one(e, err)
	case "hl.l2":
		return one(p.l2(r.Data))
	case "hl.l2Book", "hl.fast":
		var b wireBook
		if err := json.Unmarshal(r.Data, &b); err != nil {
			return nil, err
		}
		if r.Src == "hl.fast" && p.books[b.Coin] != nil {
			return nil, nil // five levels add nothing to a full book
		}
		return one(core.BookEvent{Coin: b.Coin, Book: b.book()}, nil)
	case "hl.bbo":
		return one(parseBBO(r.Data))
	case "hl.trades":
		return parseTrades(r.Data)
	case "hl.activeAssetCtx":
		var m struct {
			Coin string
			Ctx  struct{ Funding, OraclePx, MarkPx, OpenInterest, DayNtlVlm hl.Num }
		}
		err := json.Unmarshal(r.Data, &m)
		return one(core.CtxEvent{Coin: m.Coin, Funding: m.Ctx.Funding.F(), Oracle: m.Ctx.OraclePx.F(),
			Mark: m.Ctx.MarkPx.F(), OpenInterest: m.Ctx.OpenInterest.F(), Vol: m.Ctx.DayNtlVlm.F()}, err)
	case "hl.activeSpotAssetCtx":
		var m struct {
			Coin string
			Ctx  struct{ MarkPx, DayNtlVlm hl.Num }
		}
		err := json.Unmarshal(r.Data, &m)
		return one(core.CtxEvent{Coin: m.Coin, Mark: m.Ctx.MarkPx.F(), Vol: m.Ctx.DayNtlVlm.F()}, err)
	case "x.kraken", "x.binancef", "x.bybitf":
		return one(parseQuote(r.Src, r.Data))
	case "hl.candles":
		return one(parseCandles(r.Data))
	case "hl.userNonFundingLedgerUpdates":
		return parseLedger(r.Data)
	case "hl.signers":
		var e core.SignersEvent
		err := json.Unmarshal(r.Data, &e)
		return one(e, err)
	case "hl.orderUpdates":
		return parseOrders(r.Data)
	case "hl.userFills":
		return parseFills(r.Data)
	case "hl.userFundings":
		return parseFundings(r.Data)
	case "own.power":
		var e core.PowerEvent
		err := json.Unmarshal(r.Data, &e)
		return one(e, err)
	case "own.hedge":
		return []core.Event{core.HedgeEvent{}}, nil
	case "own.sending":
		var e core.SendingEvent
		err := json.Unmarshal(r.Data, &e)
		return one(e, err)
	case "own.moved":
		return []core.Event{core.MovedEvent{}}, nil
	case "own.answer":
		var e core.AnswerEvent
		err := json.Unmarshal(r.Data, &e)
		return one(e, err)
	case "own.account":
		var e core.AccountEvent
		err := json.Unmarshal(r.Data, &e)
		return one(e, err)
	case "w.terms":
		return one(parseTerms(r.Data))
	case "w.status":
		problem, err := parseStatus(r.Data)
		if err != nil {
			return nil, err
		}
		p.status.Problem = problem
		return []core.Event{p.status}, nil
	case "w.notice":
		var m struct{ Notice any }
		if err := json.Unmarshal(r.Data, &m); err != nil {
			return nil, err
		}
		p.status.Notice = core.Plain(flatten(m.Notice), maxNotice)
		return []core.Event{p.status}, nil
	}
	return nil, nil
}

func (b wireBook) book() core.Book {
	out := core.Book{Time: b.Time}
	for i, side := range []*[]core.Level{&out.Bids, &out.Asks} {
		*side = make([]core.Level, len(b.Levels[i]))
		for j, l := range b.Levels[i] {
			(*side)[j] = core.Level{Px: l.Px.F(), Sz: l.Sz.F()}
		}
	}
	return out
}

// l2 applies a snapshot or a diff. A diff first removes levels by their index in
// the previous book, then adds or replaces levels by price.
func (p *Parser) l2(data []byte) (core.Event, error) {
	var m struct {
		S *wireBook `json:"s"`
		U *wireDiff `json:"u"`
		C string    `json:"c"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.S != nil {
		b := m.S.book()
		p.books[m.S.Coin] = &b
		return core.BookEvent{Coin: m.S.Coin, Book: b}, nil
	}
	if m.C != "" {
		raw, err := io.ReadAll(io.LimitReader(flate.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(m.C))), 1<<20))
		if err != nil {
			return nil, fmt.Errorf("l2: %w", err)
		}
		m.U = new(wireDiff)
		if err := json.Unmarshal(raw, m.U); err != nil {
			return nil, err
		}
	}
	if m.U == nil {
		return nil, fmt.Errorf("l2: unknown message %.80s", data)
	}
	prev := p.books[m.U.C]
	if prev == nil {
		return nil, nil // a diff from before our snapshot
	}
	next := core.Book{Time: m.U.T}
	for i, old := range [2][]core.Level{prev.Bids, prev.Asks} {
		side := make([]core.Level, 0, len(old)+len(m.U.L[i]))
		for j, l := range old {
			if !slices.Contains(m.U.R[i], j) {
				side = append(side, l)
			}
		}
		for _, l := range m.U.L[i] {
			lv := core.Level{Px: l.P.F(), Sz: l.S.F()}
			if at := slices.IndexFunc(side, func(x core.Level) bool { return core.SamePx(x.Px, lv.Px) }); at >= 0 {
				side[at] = lv
			} else {
				side = append(side, lv)
			}
		}
		slices.SortFunc(side, func(a, b core.Level) int {
			if (a.Px < b.Px) == (i == 1) {
				return -1
			}
			return 1
		})
		if i == 0 {
			next.Bids = side
		} else {
			next.Asks = side
		}
	}
	p.books[m.U.C] = &next
	return core.BookEvent{Coin: m.U.C, Book: next}, nil
}

func parseBBO(data []byte) (core.Event, error) {
	var m struct {
		Coin string
		Time int64
		Bbo  [2]*wireLevel
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	e := core.TopEvent{Coin: m.Coin, Time: m.Time}
	if m.Bbo[0] != nil {
		e.Bid = core.Level{Px: m.Bbo[0].Px.F(), Sz: m.Bbo[0].Sz.F()}
	}
	if m.Bbo[1] != nil {
		e.Ask = core.Level{Px: m.Bbo[1].Px.F(), Sz: m.Bbo[1].Sz.F()}
	}
	return e, nil
}

func parseTrades(data []byte) ([]core.Event, error) {
	var ts []struct {
		Coin, Side string
		Px, Sz     hl.Num
		Time, Tid  int64
		Users      [2]string
	}
	if err := json.Unmarshal(data, &ts); err != nil {
		return nil, err
	}
	out := make([]core.Event, len(ts))
	for i, t := range ts {
		e := core.TradeEvent{Coin: t.Coin, Time: t.Time, Side: core.Buy, Px: t.Px.F(), Sz: t.Sz.F(), ID: t.Tid, Buyer: t.Users[0], Seller: t.Users[1]}
		if t.Side == "A" {
			e.Side = core.Sell
		}
		out[i] = e
	}
	return out, nil
}

// parseQuote reads the best bid and ask of Monero on other venues.
func parseQuote(src string, data []byte) (core.Event, error) {
	e := core.QuoteEvent{Venue: strings.TrimPrefix(src, "x.")}
	switch src {
	case "x.kraken":
		var m struct {
			Channel string
			Data    []struct{ Bid, Ask float64 }
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, err
		}
		if m.Channel != "ticker" || len(m.Data) == 0 {
			return nil, nil
		}
		e.Bid, e.Ask = m.Data[0].Bid, m.Data[0].Ask
	case "x.binancef":
		var m struct {
			Stream string
			Data   struct {
				Bid hl.Num `json:"b"`
				Ask hl.Num `json:"a"`
			}
		}
		if !strings.Contains(string(data[:min(len(data), 80)]), "bookTicker") {
			return nil, nil
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, err
		}
		e.Bid, e.Ask = m.Data.Bid.F(), m.Data.Ask.F()
	case "x.bybitf":
		if !strings.Contains(string(data[:min(len(data), 80)]), "orderbook.1") {
			return nil, nil
		}
		var m struct {
			Data struct {
				B [][2]hl.Num `json:"b"`
				A [][2]hl.Num `json:"a"`
			}
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, err
		}
		if len(m.Data.B) == 0 || len(m.Data.A) == 0 {
			return nil, nil
		}
		e.Bid, e.Ask = m.Data.B[0][0].F(), m.Data.A[0][0].F()
	}
	if e.Bid <= 0 || e.Ask < e.Bid {
		return nil, nil
	}
	return e, nil
}

func parseTerms(data []byte) (core.Event, error) {
	var m struct {
		Fees     struct{ DepositFeeRate, WithdrawalFeeRate float64 }
		Minimums struct{ XMR float64 }
		Assets   []struct {
			Key               string
			Deposit, Withdraw bool
		}
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	e := core.BridgeEvent{DepositFee: m.Fees.DepositFeeRate, WithdrawFee: m.Fees.WithdrawalFeeRate, MinXMR: m.Minimums.XMR}
	for _, a := range m.Assets {
		if a.Key == "xmr" {
			e.CanDeposit, e.CanWithdraw = a.Deposit, a.Withdraw
		}
	}
	return e, nil
}

func parseCandles(data []byte) (core.Event, error) {
	var m struct {
		Coin    string
		Candles []hl.Candle
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	e := core.CandlesEvent{Coin: m.Coin}
	for _, c := range m.Candles {
		e.Candles = append(e.Candles, core.Candle{Time: c.T, Close: c.C.F(), Volume: c.V.F()})
	}
	return e, nil
}

// parseLedger keeps the HXMR that left the watched account.
func parseLedger(data []byte) ([]core.Event, error) {
	var m struct {
		User    string
		Updates []struct {
			Time  int64
			Hash  string
			Delta struct {
				Type, User, Destination, Token string
				Amount                         hl.Num
			}
		} `json:"nonFundingLedgerUpdates"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	var out []core.Event
	for _, u := range m.Updates {
		d := u.Delta
		if d.Token != "HXMR" || !strings.EqualFold(d.User, m.User) || strings.EqualFold(d.Destination, m.User) {
			continue
		}
		out = append(out, core.IssuerEvent{Time: u.Time, From: strings.ToLower(d.User), To: strings.ToLower(d.Destination), HXMR: d.Amount.F(), Hash: u.Hash})
	}
	return out, nil
}

func parseOrders(data []byte) ([]core.Event, error) {
	var us []struct {
		Order struct {
			Cloid string
			Oid   int64
			Sz    hl.Num
		}
		Status string
	}
	if err := json.Unmarshal(data, &us); err != nil {
		return nil, err
	}
	out := make([]core.Event, len(us))
	for i, u := range us {
		out[i] = core.OrderEvent{Cloid: u.Order.Cloid, Oid: u.Order.Oid, Status: u.Status, Left: u.Order.Sz.F()}
	}
	return out, nil
}

// parseFills skips the history that comes first; the live account asks for what it
// missed on its own.
func parseFills(data []byte) ([]core.Event, error) {
	var m struct {
		IsSnapshot bool
		User       string
		Fills      []hl.Fill
	}
	if err := json.Unmarshal(data, &m); err != nil || m.IsSnapshot {
		return nil, err
	}
	out := make([]core.Event, 0, len(m.Fills))
	for _, f := range m.Fills {
		if f.Coin == core.HXMR || f.Coin == core.XMR {
			out = append(out, core.FillEvent{Fill: Fill(f, m.User)})
		}
	}
	return out, nil
}

func parseFundings(data []byte) ([]core.Event, error) {
	var m struct {
		IsSnapshot bool
		Fundings   []hl.UserFunding
	}
	if err := json.Unmarshal(data, &m); err != nil || m.IsSnapshot {
		return nil, err
	}
	var out []core.Event
	for _, f := range m.Fundings {
		if f.Coin == core.XMR {
			out = append(out, core.FundingEvent{Time: f.Time, USD: f.USDC.F()})
		}
	}
	return out, nil
}

// Fill converts an execution of a user as the exchange reports it.
func Fill(f hl.Fill, user string) core.Fill {
	out := core.Fill{Time: f.Time, Coin: f.Coin, Side: core.Buy, Px: f.Px.F(), Sz: f.Sz.F(), Maker: !f.Crossed, FeeUSD: f.Fee.F(), Cloid: f.Cloid, Oid: f.Oid, ID: f.Tid}
	if f.Side == "A" {
		out.Side = core.Sell
	}
	out.Forced = f.Liquidation != nil && strings.EqualFold(f.Liquidation.LiquidatedUser, user) || strings.Contains(f.Dir, "Deleverag")
	if f.FeeToken != "USDC" { // charged or paid back in HXMR
		out.FeeBase = f.Fee.F()
		out.FeeUSD = f.Fee.F() * f.Px.F()
	}
	return out
}

// What Wagyu's pages say goes into alarms, the status and the journal, which an AI agent
// reads. It is cleaned and cut here, where it comes in.
const (
	maxPart   = 60
	maxNotice = 300
)

// parseStatus names the parts of Wagyu that matter to us and do not work.
func parseStatus(data []byte) (string, error) {
	var m struct {
		Components []struct{ ID, Name, Status string }
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return "", err
	}
	var bad []string
	for _, c := range m.Components {
		if (c.ID == "bridge" || c.ID == "swaps") && c.Status != "operational" {
			bad = append(bad, core.Plain(c.Name, maxPart)+": "+core.Plain(strings.ReplaceAll(c.Status, "_", " "), maxPart))
		}
	}
	return strings.Join(bad, ", "), nil
}

// flatten joins the text in a JSON value of unknown shape.
func flatten(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []any:
		var parts []string
		for _, x := range v {
			if t := flatten(x); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, " ")
	case map[string]any:
		var parts []string
		for _, k := range []string{"title", "message", "body", "text", "description"} {
			if t := flatten(v[k]); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, ": ")
	}
	return ""
}
