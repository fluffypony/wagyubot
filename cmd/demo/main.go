// Demo serves the dashboard from disk with a scripted bot behind it, so that every
// screen can be tried without a real one. It is a developer's tool and is not part
// of a release.
//
//	go run ./cmd/demo                     then open http://127.0.0.1:11900/scenes
//	http://127.0.0.1:11900/?scene=live    starts that scene again from its beginning
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/engine"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:11900", "where to listen")
	def := flag.String("scene", "good", "the scene for a browser that chose none")
	site := flag.String("site", "internal/web/site", "the dashboard's folder")
	every := flag.Duration("trade", 15*time.Second, "how often a trading scene makes a trade")
	flag.Parse()
	if _, err := os.Stat(filepath.Join(*site, "index.html")); err != nil {
		log.Fatalf("no dashboard in %s; run this from the repository's root, or use -site", *site)
	}
	if !known(*def) {
		log.Fatalf("there is no scene %q", *def)
	}
	dir, err := os.MkdirTemp("", "wagyubot-demo-")
	if err != nil {
		log.Fatal(err)
	}
	d := &demo{def: *def, every: *every, dir: dir, scenes: map[string]*world{}}
	log.Printf("scenes: http://%s/scenes", *addr)
	log.Fatal(http.ListenAndServe(*addr, d.handler(*site)))
}

// demo holds one world per scene, so that what a user does there stays until the
// scene is opened again.
type demo struct {
	def   string
	every time.Duration
	dir   string // for the databases of the drain

	mu     sync.Mutex
	scenes map[string]*world
	opened int
}

const sceneCookie = "scene"

func (d *demo) name(r *http.Request) string {
	if c, err := r.Cookie(sceneCookie); err == nil && known(c.Value) {
		return c.Value
	}
	return d.def
}

// with runs f on the world of the request's scene.
func (d *demo) with(r *http.Request, f func(w *world)) {
	name := d.name(r)
	d.mu.Lock()
	defer d.mu.Unlock() // also when f panics to drop the connection
	w := d.scenes[name]
	if w == nil {
		w = newWorld(name, time.Now(), d.every)
		d.opened++
		var err error
		if w.swaps, err = openSwaps(w, filepath.Join(d.dir, fmt.Sprintf("%s-%d.db", name, d.opened))); err == nil {
			err = w.swaps.seed(name)
		}
		if err != nil {
			log.Fatalf("the drain of the scene %q: %v", name, err)
		}
		d.scenes[name] = w
	}
	w.tick(time.Now())
	f(w)
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func number(r *http.Request, name string, def int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil {
		return def
	}
	return n
}

// request is every field that the dashboard posts; each command reads its own.
type request struct {
	engine.Controls
	Confirm   bool   `json:"confirm"`
	Sell      bool   `json:"sell"`
	ID        int64  `json:"id"`
	Harness   string `json:"harness"`
	Address   string `json:"address"`
	ChainID   uint64 `json:"chainId"`
	Key       string `json:"key"`
	Signature string `json:"signature"`
	Chain     int64  `json:"chain"`
	Amount    string `json:"amount"`
	SeenAt    string `json:"seenAccount"`
	SeenOut   string `json:"seenOut"`
}

func (d *demo) handler(site string) http.Handler {
	mux := http.NewServeMux()

	get := func(path string, f func(w *world, r *http.Request) any) {
		mux.HandleFunc("GET "+path, func(rw http.ResponseWriter, r *http.Request) {
			var v any
			locked := false
			d.with(r, func(w *world) {
				if w.gone() {
					panic(http.ErrAbortHandler)
				}
				if locked = w.scene == "locked"; !locked {
					// Encoded under the lock: the world goes on changing.
					raw, _ := json.Marshal(f(w, r))
					v = json.RawMessage(raw)
				}
			})
			if locked {
				reply(rw, http.StatusUnauthorized, map[string]string{"error": "Run `wagyubot` in a terminal to open the dashboard."})
				return
			}
			reply(rw, http.StatusOK, v)
		})
	}
	get("/api/state", func(w *world, _ *http.Request) any { return w.state(time.Now()) })
	get("/api/fills", func(w *world, r *http.Request) any { return w.newestFills(number(r, "n", 50)) })
	get("/api/journal", func(w *world, r *http.Request) any {
		return w.entries(int64(number(r, "after", 0)), number(r, "level", 0), number(r, "n", 100))
	})
	get("/api/news", func(w *world, r *http.Request) any {
		return w.newsSince(number(r, "hours", 48), number(r, "weight", 0), number(r, "n", 100))
	})
	get("/api/drain", func(w *world, _ *http.Request) any { return w.swaps.View() })
	get("/api/prices", func(w *world, r *http.Request) any { return w.prices(number(r, "hours", 48)) })
	get("/api/history", func(w *world, r *http.Request) any { return w.points(r.URL.Query().Get("range")) })

	mux.HandleFunc("GET /api/stream", d.stream)

	post := func(path string, f func(w *world, q request) (any, error)) {
		mux.HandleFunc("POST "+path, func(rw http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				reply(rw, http.StatusUnsupportedMediaType, map[string]string{"error": "Send JSON."})
				return
			}
			var q request
			_ = json.NewDecoder(http.MaxBytesReader(rw, r.Body, 64<<10)).Decode(&q)
			var v json.RawMessage
			var err error
			d.with(r, func(w *world) {
				if w.gone() {
					panic(http.ErrAbortHandler)
				}
				var out any
				if out, err = f(w, q); err != nil {
					return
				}
				if out == nil {
					out = w.state(time.Now())
				}
				v, err = json.Marshal(out)
			})
			var c *bot.Confirm
			switch {
			case errors.As(err, &c):
				reply(rw, http.StatusConflict, map[string]string{"error": err.Error(), "confirm": c.What})
			case err != nil:
				reply(rw, http.StatusBadRequest, map[string]string{"error": err.Error()})
			default:
				reply(rw, http.StatusOK, v)
			}
		})
	}
	post("/api/set", func(w *world, q request) (any, error) { return nil, w.set(q.Controls, q.Confirm) })
	post("/api/stop", func(w *world, q request) (any, error) { w.stop(q.Sell); return nil, nil })
	post("/api/start", func(w *world, _ request) (any, error) { w.start(); return nil, nil })
	post("/api/clear", func(w *world, _ request) (any, error) { w.clear(); return nil, nil })
	post("/api/sleepless", func(w *world, _ request) (any, error) { w.sleepless(); return nil, nil })
	post("/api/release", func(w *world, q request) (any, error) { return nil, w.release(q.ID) })
	post("/api/agent", func(w *world, q request) (any, error) { return nil, w.setHarness(q.Harness) })
	post("/api/live/check", func(w *world, q request) (any, error) {
		w.swaps.Choose(q.Address) // as in the bot, a proof of another account ends here
		c, err := w.check(q.Address)
		if err == nil {
			w.swaps.Holds(c.Address, c.USDC+c.HXMRUSD)
		}
		return c, err
	})
	post("/api/live/approval", func(w *world, q request) (any, error) { return w.approval(q.Address, q.ChainID) })
	post("/api/live/approve", func(w *world, q request) (any, error) { return nil, w.approve(q.Signature) })
	post("/api/live/key", func(w *world, q request) (any, error) { return nil, w.useKey(q.Address, q.Key) })
	post("/api/live/start", func(w *world, q request) (any, error) { return nil, w.goLive(q.Budget) })
	post("/api/live/paper", func(w *world, q request) (any, error) { return nil, w.goPaper(q.Confirm) })

	asked := func(q request) drain.Request {
		return drain.Request{Chain: q.Chain, Address: q.Address, Amount: q.Amount, SeenAccount: q.SeenAt, SeenOut: q.SeenOut}
	}
	post("/api/drain/challenge", func(w *world, _ request) (any, error) { return w.swaps.challenge() })
	post("/api/drain/prove", func(w *world, q request) (any, error) { return w.swaps.prove(q.Signature) })
	post("/api/drain/coin", func(w *world, q request) (any, error) {
		return w.swaps.Coin(context.Background(), q.Chain, q.Address)
	})
	post("/api/drain/quote", func(w *world, q request) (any, error) { return w.swaps.Quote(context.Background(), asked(q)) })
	post("/api/drain/order", func(w *world, q request) (any, error) { return w.swaps.Order(context.Background(), asked(q)) })
	post("/api/drain/out/quote", func(w *world, q request) (any, error) {
		return w.swaps.QuoteOut(context.Background(), drain.OutRequest{Amount: q.Amount, Address: q.Address, SeenAccount: q.SeenAt, SeenOut: q.SeenOut})
	})
	post("/api/drain/out", func(w *world, q request) (any, error) {
		return w.swaps.Out(context.Background(), drain.OutRequest{Amount: q.Amount, Address: q.Address, SeenAccount: q.SeenAt, SeenOut: q.SeenOut})
	})
	post("/api/drain/out/message", func(w *world, q request) (any, error) { return w.swaps.message(q.ID, q.ChainID) })
	post("/api/drain/out/sign", func(w *world, q request) (any, error) { return w.swaps.sign(q.ID, q.Signature) })
	post("/api/drain/out/cancel", func(w *world, q request) (any, error) { return w.swaps.Cancel(q.ID) })
	post("/api/drain/in", func(w *world, q request) (any, error) {
		return w.swaps.In(context.Background(), drain.InRequest{Amount: q.Amount, Address: q.Address})
	})
	post("/api/drain/refund", func(w *world, q request) (any, error) {
		return w.swaps.Refund(context.Background(), q.ID, q.Address)
	})

	mux.HandleFunc("GET /scenes", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(rw, "<!doctype html><meta charset=utf-8><meta name=viewport content='width=device-width'><title>Scenes</title><ul>")
		for _, s := range scenes {
			fmt.Fprintf(rw, `<li><a href="/?scene=%s">%s</a>: %s</li>`, s.name, s.name, html.EscapeString(s.what))
		}
	})

	files := http.FileServer(http.Dir(site))
	mux.HandleFunc("GET /", func(rw http.ResponseWriter, r *http.Request) {
		if s := r.URL.Query().Get("scene"); known(s) {
			d.mu.Lock()
			if w := d.scenes[s]; w != nil {
				w.swaps.close()
			}
			delete(d.scenes, s)
			d.mu.Unlock()
			http.SetCookie(rw, &http.Cookie{Name: sceneCookie, Value: s, Path: "/", SameSite: http.SameSiteStrictMode})
		}
		rw.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(rw, r)
	})

	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		// The same rules as the real server, so that the page cannot come to depend on
		// something that will be refused there.
		h := rw.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		mux.ServeHTTP(rw, r)
	})
}

func (d *demo) stream(rw http.ResponseWriter, r *http.Request) {
	locked := false
	d.with(r, func(w *world) { locked = w.scene == "locked" })
	if locked {
		reply(rw, http.StatusUnauthorized, map[string]string{"error": "Run `wagyubot` in a terminal to open the dashboard."})
		return
	}
	out := http.NewResponseController(rw)
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.Header().Set("Cache-Control", "no-store")
	start := time.Now()
	for {
		var raw []byte
		lost := false
		d.with(r, func(w *world) {
			lost = w.gone()
			raw, _ = json.Marshal(w.state(time.Now()))
		})
		if lost {
			if time.Since(start) < time.Second {
				panic(http.ErrAbortHandler)
			}
			return
		}
		if _, err := fmt.Fprintf(rw, "data: %s\n\n", raw); err != nil || out.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(time.Second):
		}
	}
}
