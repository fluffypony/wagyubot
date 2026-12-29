//go:build !js

package feed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/fluffypony/wagyubot/internal/core"
)

// The socket must announce a lost link, reconnect and subscribe again.
func TestSocketReconnects(t *testing.T) {
	var mu sync.Mutex
	hellos := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		mu.Lock()
		hellos++
		mu.Unlock()
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"channel":"bbo","data":{"coin":"XMR","time":1,"bbo":[null,null]}}`))
		c.CloseNow()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var got []string
	s := socket{name: "hyperliquid", url: "ws" + srv.URL[4:], hello: []any{sub("type", "bbo", "coin", "XMR")}, quiet: 5 * time.Second, split: Split}
	s.run(ctx, func(r Raw) {
		got = append(got, r.Src+string(r.Data)[:12])
		if len(got) == 6 {
			cancel()
		}
	})
	mu.Lock()
	defer mu.Unlock()
	if hellos != 2 || len(got) != 6 || got[0][:4] != "link" || got[1][:6] != "hl.bbo" || got[2][:4] != "link" {
		t.Fatalf("hellos %d, got %q", hellos, got)
	}
}

// A silent connection is a dead connection.
func TestSocketWatchdog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := websocket.Accept(w, r, nil); err == nil {
			_, _, _ = c.Read(r.Context())
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	s := socket{url: "ws" + srv.URL[4:], hello: []any{1}, quiet: 200 * time.Millisecond, split: Split}
	start := time.Now()
	if err := s.session(context.Background(), func(Raw) {}); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("watchdog did not fire: %v after %v", err, time.Since(start))
	}
}

func TestLiveFeeds(t *testing.T) {
	if os.Getenv("WAGYUBOT_NET_TESTS") == "" {
		t.Skip("set WAGYUBOT_NET_TESTS=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	raw := make(chan Raw, 4096)
	sink := func(r Raw) { raw <- r }
	go Hyperliquid(ctx, "wss://api.hyperliquid.xyz/ws", "", nil, sink)
	Venues(ctx, sink)
	go Poll(ctx, "w.terms", "https://api.wagyu.xyz/v2/bridges/terms", 5*time.Second, sink)
	p, seen := NewParser(), map[string]int{}
	for {
		select {
		case <-ctx.Done():
			t.Log(seen)
			for _, k := range []string{"book" + core.HXMR, "book" + core.XMR, "top" + core.XMR, "trade" + core.HXMR, "ctx" + core.XMR, "quote kraken", "bridge", "link hyperliquid"} {
				if seen[k] == 0 {
					t.Errorf("no %s", k)
				}
			}
			return
		case r := <-raw:
			evs, err := p.Parse(r)
			if err != nil {
				t.Errorf("%s: %v", r.Src, err)
			}
			for _, e := range evs {
				switch e := e.(type) {
				case core.BookEvent:
					if !e.Book.Ok() {
						t.Errorf("bad book %+v", e)
					}
					seen["book"+e.Coin]++
				case core.TopEvent:
					seen["top"+e.Coin]++
				case core.TradeEvent:
					seen["trade"+e.Coin]++
				case core.CtxEvent:
					seen["ctx"+e.Coin]++
				case core.QuoteEvent:
					seen["quote "+e.Venue]++
				case core.BridgeEvent:
					seen["bridge"]++
				case core.LinkEvent:
					seen["link "+e.Feed]++
				}
			}
		}
	}
}
