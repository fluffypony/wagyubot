package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
)

// Sink receives raw messages. It must not block for long.
type Sink func(Raw)

func now() int64 { return time.Now().UnixMilli() }

func link(name string, up bool) Raw {
	d, _ := json.Marshal(core.LinkEvent{Feed: name, Up: up})
	return Raw{T: now(), Src: "link", Data: d}
}

// socket keeps one WebSocket feed alive.
type socket struct {
	name  string
	url   string
	hello []any         // sent after each connect
	ping  any           // sent every 20 s, if set
	quiet time.Duration // reconnect after this much silence
	split func([]byte) (src string, data json.RawMessage)
}

func (s socket) run(ctx context.Context, out Sink) {
	wait := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.session(ctx, out)
		if ctx.Err() != nil {
			return
		}
		out(link(s.name, false))
		if time.Since(start) > time.Minute {
			wait = time.Second
		}
		slog.Warn("feed lost", "feed", s.name, "err", err, "retry", wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait + rand.N(wait)):
		}
		wait = min(wait*2, time.Minute)
	}
}

func (s socket) session(ctx context.Context, out Sink) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dial, done := context.WithTimeout(ctx, 15*time.Second)
	defer done()
	c, _, err := websocket.Dial(dial, s.url, nil)
	if err != nil {
		return err
	}
	defer c.CloseNow()
	c.SetReadLimit(16 << 20)
	send := func(v any) error {
		b, _ := json.Marshal(v)
		w, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		return c.Write(w, websocket.MessageText, b)
	}
	for _, h := range s.hello {
		if err := send(h); err != nil {
			return err
		}
	}
	if s.ping != nil {
		go func() {
			t := time.NewTicker(20 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if send(s.ping) != nil {
						cancel()
						return
					}
				}
			}
		}()
	}
	up := false
	for {
		r, stop := context.WithTimeout(ctx, s.quiet)
		_, msg, err := c.Read(r)
		stop()
		if err != nil {
			return err
		}
		if !up {
			up = true
			out(link(s.name, true))
		}
		if src, data := s.split(msg); src != "" {
			out(Raw{T: now(), Src: src, Data: data})
		}
	}
}

func splitHL(msg []byte) (string, json.RawMessage) {
	var m struct {
		Channel string
		Data    json.RawMessage
	}
	if json.Unmarshal(msg, &m) != nil {
		return "", nil
	}
	switch m.Channel {
	case "pong", "subscriptionResponse":
		return "", nil
	case "error":
		slog.Error("hyperliquid feed error", "msg", string(m.Data))
		return "", nil
	}
	return "hl." + m.Channel, m.Data
}

func whole(src string) func([]byte) (string, json.RawMessage) {
	return func(b []byte) (string, json.RawMessage) { return src, b }
}

func sub(kv ...string) any {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return map[string]any{"method": "subscribe", "subscription": m}
}

// Hyperliquid streams both books, trades and funding, the transfers of the watched
// accounts and, when user is set, that account's own orders, fills and funding.
func Hyperliquid(ctx context.Context, wsURL, user string, watched []string, out Sink) {
	s := socket{name: "hyperliquid", url: wsURL, ping: map[string]string{"method": "ping"}, quiet: 15 * time.Second, split: splitHL}
	for _, c := range []string{core.HXMR, core.XMR} {
		s.hello = append(s.hello, sub("type", "l2", "c", c), sub("type", "bbo", "coin", c), sub("type", "trades", "coin", c), sub("type", "activeAssetCtx", "coin", c))
	}
	for _, a := range watched {
		s.hello = append(s.hello, sub("type", "userNonFundingLedgerUpdates", "user", a))
	}
	if user != "" {
		s.hello = append(s.hello, sub("type", "orderUpdates", "user", user), sub("type", "userFills", "user", user), sub("type", "userFundings", "user", user))
	}
	s.run(ctx, out)
}

// Venues streams the Monero price from other exchanges. Any of them may be
// blocked where the user lives; the bot works without them.
func Venues(ctx context.Context, out Sink) {
	for _, s := range []socket{
		{name: "kraken", url: "wss://ws.kraken.com/v2", quiet: time.Minute, split: whole("x.kraken"), ping: map[string]string{"method": "ping"},
			hello: []any{map[string]any{"method": "subscribe", "params": map[string]any{"channel": "ticker", "symbol": []string{"XMR/USD"}, "event_trigger": "bbo"}}}},
		{name: "binancef", url: "wss://fstream.binance.com/stream?streams=xmrusdt@bookTicker", quiet: time.Minute, split: whole("x.binancef")},
		{name: "bybitf", url: "wss://stream.bybit.com/v5/public/linear", quiet: time.Minute, split: whole("x.bybitf"), ping: map[string]string{"op": "ping"},
			hello: []any{map[string]any{"op": "subscribe", "args": []string{"orderbook.1.XMRUSDT"}}}},
	} {
		go s.run(ctx, out)
	}
}

// Wagyu watches the bridge, the status page and the notice on the site.
func Wagyu(ctx context.Context, out Sink) {
	go Poll(ctx, "w.terms", "https://api.wagyu.xyz/v2/bridges/terms", 2*time.Minute, out)
	go Poll(ctx, "w.status", "https://status.wagyu.xyz/api/v2/summary.json", 2*time.Minute, out)
	go Poll(ctx, "w.notice", "https://api.wagyu.xyz/v2/notice", 5*time.Minute, out)
}

// Signers watches who controls the accounts that hold Wagyu's reserve.
func Signers(ctx context.Context, c *hl.Client, accounts []string, out Sink) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		for _, a := range accounts {
			n, who, err := c.Signers(ctx, a)
			if err != nil {
				slog.Warn("cannot read the signers", "account", a, "err", err)
				continue
			}
			d, _ := json.Marshal(core.SignersEvent{Account: a, Threshold: n, Signers: who})
			out(Raw{T: now(), Src: "hl.signers", Data: d})
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// History sends two days of candles, from which the market model learns the usual
// premium and how fast it moves.
func History(ctx context.Context, c *hl.Client, out Sink) error {
	end := now()
	for _, coin := range []string{core.HXMR, core.XMR} {
		candles, err := c.Candles(ctx, coin, "1m", end-48*3_600_000, end)
		if err != nil {
			return err
		}
		d, err := json.Marshal(map[string]any{"coin": coin, "candles": candles})
		if err != nil {
			return err
		}
		out(Raw{T: now(), Src: "hl.candles", Data: d})
	}
	return nil
}

// Poll fetches a JSON document at an interval and forwards it when it changed or
// a minute passed. It honours ETag.
func Poll(ctx context.Context, src, url string, every time.Duration, out Sink) {
	var etag string
	var last json.RawMessage
	client := &http.Client{Timeout: 10 * time.Second}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		data, tag, err := fetch(ctx, client, url, etag)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn("poll failed", "src", src, "err", err)
			}
		case data != nil:
			etag, last = tag, data
			fallthrough
		default:
			if last != nil {
				out(Raw{T: now(), Src: src, Data: last}) // also when unchanged: it proves the source is alive
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// UserAgent names the program, never the person who runs it.
const UserAgent = "wagyubot (+https://wagyubot.com)"

func fetch(ctx context.Context, c *http.Client, url, etag string) (json.RawMessage, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", UserAgent)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b[:min(len(b), 120)])))
	}
	if !json.Valid(b) {
		return nil, "", fmt.Errorf("not JSON: %.80s", b)
	}
	return b, resp.Header.Get("ETag"), nil
}
