// Package market turns the event stream into the few numbers the strategy needs:
// the Monero price, how far Wagyu's market trades from it, where that gap usually
// sits, how fast things move, and whether the data can be trusted right now.
package market

import (
	"math"
	"slices"

	"github.com/fluffypony/wagyubot/internal/core"
)

const (
	// fastHalf smooths the premium enough that one small order cannot move it.
	fastHalf = 60_000
	// slowHalf is the memory of the usual premium.
	slowHalf = 6 * 3_600_000
	// probeUSD is the order size used to measure the real middle of the HXMR book.
	probeUSD = 300
	// StaleAfter is how long the exchange may be silent before we stop trusting its
	// books. It sends something about each market every second.
	StaleAfter = 5_000
	// quietAfter is the same for one book. Nobody changes the HXMR book for a minute
	// now and then, and it is still the book.
	quietAfter = 120_000

	step   = 5_000 // sampling interval for the price history
	minute = 60_000 / step
	keep   = 60 * minute
)

type quote struct {
	mid   float64
	at    int64
	ratio float64 // usual perp price divided by this venue's price
	seen  int64   // first quote, to know when ratio means something
}

// Market is the current picture. It never reads the clock: Now is the arrival time
// of the last event.
type Market struct {
	Now        int64
	Spot, Perp core.Book // HXMR/USDC and the XMR perp
	Ctx        core.CtxEvent
	SpotVolume float64 // HXMR/USDC volume over 24 h, USD
	Bridge     *core.BridgeEvent
	BridgeAt   int64 // when those terms were last read
	Status     core.StatusEvent

	Fast float64 // premium of HXMR over the perp, bps, last minute or so
	Slow float64 // where the premium usually sits, bps

	price          float64
	spotAt, perpAt int64 // arrival of the last book update
	heardAt        int64 // arrival of anything about our two markets
	fastAt         int64
	seeded         bool
	spotCandles    []core.Candle
	perpCandles    []core.Candle
	venues         map[string]*quote
	hist           []float64 // perp price every 5 s, newest last
	histAt         int64
	variance       float64 // of 5 s returns, bps²
	varN           int
	premAt         int64
	premLast       float64
	premVar        float64 // of one-minute changes of the premium, bps²
	premN          int
}

// New returns an empty market.
func New() *Market { return &Market{venues: map[string]*quote{}} }

// Apply takes one event that arrived at a local time.
func (m *Market) Apply(now int64, ev core.Event) {
	m.Now = max(m.Now, now)
	switch e := ev.(type) {
	case core.BookEvent:
		m.heardAt = now
		switch e.Coin {
		case core.HXMR:
			m.Spot, m.spotAt = e.Book, now
		case core.XMR:
			m.Perp, m.perpAt = e.Book, now
			if e.Book.Ok() {
				m.price = e.Book.Mid()
			}
		}
		m.update()
	case core.TradeEvent:
		m.heardAt = now
	case core.CtxEvent:
		m.heardAt = now
		if e.Coin == core.XMR {
			m.Ctx = e
		} else {
			m.SpotVolume = e.Vol
		}
	case core.CandlesEvent:
		if e.Coin == core.HXMR {
			m.spotCandles = e.Candles
		} else {
			m.perpCandles = e.Candles
		}
		m.seed()
	case core.QuoteEvent:
		m.quote(e)
	case core.BridgeEvent:
		m.Bridge, m.BridgeAt = &e, now
	case core.StatusEvent:
		m.Status = e
	case core.LinkEvent:
		if e.Feed == "hyperliquid" && !e.Up {
			m.spotAt, m.perpAt = 0, 0
		}
	case core.PowerEvent:
		if !e.Sleeping {
			m.spotAt, m.perpAt = 0, 0 // the books are from before the sleep
		}
	case core.TickEvent:
		m.sample()
	}
}

// Price is the Monero price we measure everything against: the last one that we saw, or
// 0 before the first. Problem says when nobody should trade on it.
func (m *Market) Price() float64 { return m.price }

// Worth is what one HXMR brings in this market now.
func (m *Market) Worth() float64 { return m.Price() * (1 + m.Fast/1e4) }

// Fair is what one HXMR should cost: Monero and the premium that HXMR usually has.
// Our orders stand on both sides of it.
func (m *Market) Fair() float64 { return m.Price() * (1 + m.Slow/1e4) }

// OneSided is the Problem of a book that has only one side. There is no fair price
// then, but a hedge or a sale can still trade with the side that is there.
const OneSided = "an order book has only one side"

// Problem says why the data cannot be used, or "".
func (m *Market) Problem() string {
	switch {
	// Without a price nothing can be judged, also when the first perp book has one side.
	case m.spotAt == 0 || m.perpAt == 0 || m.price == 0:
		return "waiting for market data"
	case !m.fresh():
		return "market data is stale"
	case !m.Spot.Ok() || !m.Perp.Ok():
		return OneSided
	case m.fastAt == 0 || !m.seeded || m.premN < 10:
		return "learning how the premium moves"
	}
	return ""
}

// fresh reports whether the books are still the exchange's.
func (m *Market) fresh() bool {
	return m.Now-m.heardAt <= StaleAfter && m.Now-min(m.spotAt, m.perpAt) <= quietAfter
}

func (m *Market) update() {
	if !m.Perp.Ok() || !m.Spot.Ok() {
		return
	}
	p := m.premium()
	switch {
	case m.fastAt == 0:
		m.Fast = p
		if !m.seeded {
			m.Slow = p
		}
	default:
		dt := float64(m.Now - m.fastAt)
		m.Slow += (m.Fast - m.Slow) * (1 - math.Exp2(-dt/slowHalf))
		m.Fast += (p - m.Fast) * (1 - math.Exp2(-dt/fastHalf))
	}
	m.fastAt = m.Now
}

// premium compares the middle of the HXMR book, for an order of ordinary size,
// with the perp.
func (m *Market) premium() float64 {
	size := probeUSD / m.Price()
	buy, _ := m.Spot.Take(core.Buy, size, 0)
	sell, _ := m.Spot.Take(core.Sell, size, 0)
	return core.Bps((buy+sell)/2/m.Price() - 1)
}

// seed learns the usual premium from candles, so that a fresh start does not have
// to wait for hours.
func (m *Market) seed() {
	if m.seeded || len(m.spotCandles) == 0 || len(m.perpCandles) == 0 {
		return
	}
	perp := make(map[int64]float64, len(m.perpCandles))
	for _, c := range m.perpCandles {
		perp[c.Time] = c.Close
	}
	var slow, fast, variance float64
	var last int64
	for _, c := range m.spotCandles {
		p := perp[c.Time]
		if p == 0 || c.Volume == 0 {
			continue
		}
		b := core.Bps(c.Close/p - 1)
		if last == 0 {
			slow, fast = b, b
		} else {
			minutes := float64(c.Time-last) / 60_000
			slow += (b - slow) * (1 - math.Exp2(-minutes*60_000/slowHalf))
			next := fast + (b-fast)/2
			variance += ((next-fast)*(next-fast)/minutes - variance) * (1 - math.Exp2(-minutes/swingHalf))
			fast = next
		}
		last = c.Time
	}
	if last == 0 {
		return
	}
	m.Slow, m.seeded = slow, true
	if m.premN < candleWorth && variance > 0 {
		m.premVar, m.premN = variance*candleSwing*candleSwing, candleWorth
	}
}

const (
	// candleSwing corrects a swing that was measured on one-minute candles. They close
	// at a buyer's or a seller's price, and that jump looks like movement. Over the 29
	// days before release the real swing was 0.7 times as large, give or take a quarter.
	candleSwing = 0.7
	// candleWorth is how many minutes of real measurements such a guess is worth.
	candleWorth = 60
)

// Seed sets the usual premium directly, for tests and tapes.
func (m *Market) Seed(slow float64) { m.Slow, m.seeded = slow, true }

// Memory is what the market model learned, for a restart.
type Memory struct {
	At       int64   `json:"at"`
	Slow     float64 `json:"slow"`
	Variance float64 `json:"variance"`
	Samples  int     `json:"samples"`
}

// Memory returns what the model knows now.
func (m *Market) Memory() Memory {
	return Memory{At: m.Now, Slow: m.Slow, Variance: m.premVar, Samples: m.premN}
}

// Recall takes over an earlier memory. The caller decides whether it is still fresh.
func (m *Market) Recall(x Memory) {
	m.Slow, m.seeded, m.premVar, m.premN = x.Slow, true, x.Variance, x.Samples
}

// swingHalf is the memory of how fast the premium moves, in minutes.
const swingHalf = 180

func (m *Market) samplePremium() {
	if m.fastAt == 0 || m.Now-m.premAt < 60_000 {
		return
	}
	if m.premAt != 0 && m.Now-m.premAt < 180_000 {
		d := m.Fast - m.premLast
		m.premN++
		w := math.Max(1/float64(m.premN), 1-math.Exp2(-1.0/swingHalf))
		m.premVar += (d*d - m.premVar) * w
	}
	m.premAt, m.premLast = m.Now, m.Fast
}

// Swing is how much the premium usually moves in a minute, in bps, or 0 when not
// known yet.
func (m *Market) Swing() float64 {
	if m.premN < 10 {
		return 0
	}
	return math.Sqrt(m.premVar)
}

func (m *Market) sample() {
	m.samplePremium()
	p := m.Perp.Mid()
	if p == 0 || m.Now-m.histAt < step {
		return
	}
	gap := m.histAt != 0 && m.Now-m.histAt > 3*step
	m.histAt = m.Now
	if gap {
		m.hist = m.hist[:0]
	}
	if n := len(m.hist); n > 0 {
		r := core.Bps(math.Log(p / m.hist[n-1]))
		m.varN++
		w := math.Max(1/float64(m.varN), 1-math.Exp2(-1.0/float64(10*minute))) // half-life 10 minutes
		m.variance += (r*r - m.variance) * w
	}
	m.hist = append(m.hist, p)
	if len(m.hist) > keep {
		m.hist = slices.Delete(m.hist, 0, len(m.hist)-keep)
	}
}

// Vol is the usual one-minute move of Monero in bps, or 0 when not known yet.
func (m *Market) Vol() float64 {
	if m.varN < 2*minute {
		return 0
	}
	return math.Sqrt(m.variance * minute)
}

// Move is the change of the Monero price over the last n minutes in bps.
func (m *Market) Move(n int) float64 {
	i := len(m.hist) - 1 - n*minute
	if i < 0 || m.Price() == 0 {
		return 0
	}
	return core.Bps(m.Price()/m.hist[i] - 1)
}

func (m *Market) quote(e core.QuoteEvent) {
	mid := (e.Bid + e.Ask) / 2
	q := m.venues[e.Venue]
	if q == nil {
		q = &quote{seen: m.Now}
		m.venues[e.Venue] = q
	}
	if p := m.Perp.Mid(); p > 0 && m.fresh() {
		r := p / mid
		if q.ratio == 0 {
			q.ratio = r
		} else {
			// Dollars and USDT differ a little, and that drifts: half-life 10 minutes. A
			// large gap must not become normal so soon.
			half := 600_000.0
			if math.Abs(r/q.ratio-1) > 0.005 {
				half = 6 * 3_600_000
			}
			q.ratio += (r - q.ratio) * (1 - math.Exp2(-float64(m.Now-q.at)/half))
		}
	}
	q.mid, q.at = mid, m.Now
}

// Gap is how far the perp is from where other exchanges trade Monero, in bps, and
// how many of them have a fresh price.
func (m *Market) Gap() (bps float64, venues int) {
	var gaps []float64
	for _, q := range m.venues {
		if m.Now-q.at <= 15_000 && q.ratio > 0 && m.Now-q.seen > 60_000 {
			gaps = append(gaps, core.Bps(m.Price()/(q.mid*q.ratio)-1))
		}
	}
	if len(gaps) == 0 {
		return 0, 0
	}
	slices.Sort(gaps)
	return gaps[len(gaps)/2], len(gaps)
}

// Spread is the HXMR spread in bps.
func (m *Market) Spread() float64 {
	if !m.Spot.Ok() {
		return 0
	}
	return core.Bps((m.Spot.Ask() - m.Spot.Bid()) / m.Spot.Mid())
}
