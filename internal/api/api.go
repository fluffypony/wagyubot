// Package api serves the bot on this computer: the dashboard for the person, and
// JSON for the command line and the AI agent.
//
// Who calls decides what they may do. A person's token, or the browser session that
// it opens, may do everything. The agent's token can read, and can hold the bot back.
//
// The port is open to every user of the computer, both ways: anyone may call, and
// while the bot is down anyone may listen. So a caller shows a token or a session,
// and a client first has the server show that it knows the token (see Proof).
package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/store"
)

// Files with the two tokens, in the bot's directory.
const (
	PersonToken = "token"
	AgentToken  = "agent-token"
)

// Port is where the bot listens. It is the number of the HXMR market at Hyperliquid.
const Port = 11193

// Server is the local web server.
type Server struct {
	bot    *bot.Bot
	mux    *http.ServeMux
	port   int
	person string
	agent  string

	// Both are kept in memory only, so that they end when the bot does: what another
	// program catches on the port while the bot is down is worth nothing afterwards.
	mu       sync.Mutex
	codes    map[string]time.Time // one-time logins and when they end
	sessions map[string]time.Time // signed-in browsers and when they end
}

// New returns a server for a bot whose files are in dir. site is the dashboard.
func New(b *bot.Bot, dir string, port int, site fs.FS) (*Server, error) {
	s := &Server{bot: b, mux: http.NewServeMux(), port: port, codes: map[string]time.Time{}, sessions: map[string]time.Time{}}
	var err error
	if s.person, err = token(filepath.Join(dir, PersonToken)); err != nil {
		return nil, err
	}
	if s.agent, err = token(filepath.Join(dir, AgentToken)); err != nil {
		return nil, err
	}
	s.routes(site)
	return s, nil
}

// token reads a secret, or makes one.
func token(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil && len(b) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	t := secret()
	return t, os.WriteFile(path, []byte(t), 0o600)
}

func secret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Serve answers requests until the context ends.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		<-ctx.Done()
		stop, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		_ = srv.Shutdown(stop)
	}()
	if err := srv.Serve(sameUser(l)); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ServeHTTP keeps other websites out: a page from elsewhere can make the browser send
// requests to this address, but not with our Host, our Origin and a session.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	host := r.Host
	port := strconv.Itoa(s.port)
	if host != "127.0.0.1:"+port && host != "localhost:"+port {
		fail(w, http.StatusMisdirectedRequest, "This is the wrong address. Open http://127.0.0.1:"+port)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+host {
		fail(w, http.StatusForbidden, "Requests from other websites are not allowed.")
		return
	}
	if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		fail(w, http.StatusUnsupportedMediaType, "Send JSON.")
		return
	}
	s.mux.ServeHTTP(w, r)
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// who says who is calling: engine.You, engine.Agent or "".
func (s *Server) who(r *http.Request) string {
	t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case !ok:
		return ""
	case same(t, s.person):
		return engine.You
	case same(t, s.agent):
		return engine.Agent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.sessions[t]) {
		return engine.You
	}
	return ""
}

// issue makes a new secret that lasts for a while, and forgets those that are over.
func (s *Server) issue(into map[string]time.Time, life time.Duration) string {
	id := secret()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for old, end := range into {
		if now.After(end) {
			delete(into, old)
		}
	}
	// By the clock on the wall: the other one stands while the computer sleeps.
	into[id] = now.Round(0).Add(life)
	return id
}

// Hello is the answer of /api/hello.
type Hello struct {
	Person string `json:"person"`
	Agent  string `json:"agent"`
}

// Proof is what the program that listens on a port says to a nonce. It shows that it
// knows the token without telling it. The port is part of it, so that a program on
// another port cannot fetch the proof from the bot and pass it on.
func Proof(token string, port int, nonce string) string {
	m := hmac.New(sha256.New, []byte(token))
	fmt.Fprintf(m, "hello %d %s", port, nonce)
	return hex.EncodeToString(m.Sum(nil))
}

// hello proves to a client that this is its bot, before the client sends its token.
func (s *Server) hello(w http.ResponseWriter, r *http.Request) {
	nonce := r.URL.Query().Get("nonce")
	if _, err := hex.DecodeString(nonce); err != nil || len(nonce) < 32 || len(nonce) > 128 {
		fail(w, http.StatusBadRequest, "The nonce must be 32 to 128 hex characters.")
		return
	}
	reply(w, http.StatusOK, Hello{Person: Proof(s.person, s.port, nonce), Agent: Proof(s.agent, s.port, nonce)})
}

// handler answers a request with a value for JSON, or an error.
type handler func(who string, r *http.Request) (any, error)

// denied is an error for the wrong caller.
type denied string

func (d denied) Error() string { return string(d) }

func fail(w http.ResponseWriter, code int, text string) {
	reply(w, code, map[string]string{"error": text})
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("a client went away", "err", err)
	}
}

func (s *Server) handle(pattern string, person bool, h handler) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		who := s.who(r)
		switch {
		case who == "":
			fail(w, http.StatusUnauthorized, "Run `wagyubot` in a terminal to open the dashboard.")
			return
		case person && who != engine.You:
			fail(w, http.StatusForbidden, "Only a person can do this, on the dashboard or in a terminal.")
			return
		}
		if who == engine.Agent {
			s.bot.Seen(r.Context(), r.Header.Get("X-Agent"))
		}
		v, err := h(who, r)
		var c *bot.Confirm
		switch {
		case errors.As(err, &c):
			reply(w, http.StatusConflict, map[string]string{"error": err.Error(), "confirm": c.What})
		case errors.Is(err, bot.ErrStarting):
			fail(w, http.StatusServiceUnavailable, err.Error())
		case err != nil:
			fail(w, http.StatusBadRequest, err.Error())
		case v == nil:
			reply(w, http.StatusOK, s.bot.State())
		default:
			reply(w, http.StatusOK, v)
		}
	})
}

// read decodes the body of a request.
func read[T any](r *http.Request) (v T, err error) {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if err = d.Decode(&v); err != nil {
		err = errors.New("the request is not right: " + err.Error())
	}
	return v, err
}

func number(r *http.Request, name string, def, low, high int64) int64 {
	n, err := strconv.ParseInt(r.URL.Query().Get(name), 10, 64)
	if err != nil {
		return def
	}
	return min(max(n, low), high)
}

// Requests. An endpoint that changes something answers with the new state unless it
// has something better to say.
type (
	setRequest struct {
		engine.Controls
		Confirm bool `json:"confirm"`
	}
	stopRequest struct {
		Sell bool `json:"sell"`
	}
	holdRequest struct {
		Kind    string `json:"kind"`
		Minutes int    `json:"minutes"`
		Why     string `json:"why"`
	}
	releaseRequest struct {
		ID int64 `json:"id"`
	}
	judgeRequest struct {
		ID      string `json:"id"`
		Verdict string `json:"verdict"`
		Note    string `json:"note"`
	}
	forecastRequest struct {
		Expect string `json:"expect"`
		Why    string `json:"why"`
		News   string `json:"news"`
	}
	reportRequest struct {
		Text   string `json:"text"`
		Urgent bool   `json:"urgent"`
	}
	accountRequest struct {
		Address string `json:"address"`
		ChainID uint64 `json:"chainId"`
		Key     string `json:"key"`
	}
	signatureRequest struct {
		Signature string `json:"signature"`
	}
	liveRequest struct {
		Budget float64 `json:"budget"`
	}
	paperRequest struct {
		Confirm bool `json:"confirm"`
	}
	agentRequest struct {
		Harness string `json:"harness"`
	}
	sessionRequest struct {
		Code string `json:"code"`
	}
)

// Wait is the answer of /api/wait.
type Wait struct {
	Entries []store.Entry `json:"entries"` // oldest first; empty when nothing happened
	Latest  int64         `json:"latest"`  // ask for what comes after this next time
	State   *bot.State    `json:"state"`
}

var ranges = map[string]time.Duration{"day": 24 * time.Hour, "week": 7 * 24 * time.Hour, "month": 30 * 24 * time.Hour, "all": 20 * 365 * 24 * time.Hour}

func (s *Server) routes(site fs.FS) {
	b := s.bot
	s.handle("GET /api/state", false, func(string, *http.Request) (any, error) { return b.State(), nil })
	s.handle("GET /api/fills", false, func(_ string, r *http.Request) (any, error) {
		return b.Store().Fills(r.Context(), int(number(r, "n", 50, 1, 500)))
	})
	s.handle("GET /api/journal", false, func(_ string, r *http.Request) (any, error) {
		return b.Store().Journal(r.Context(), number(r, "after", 0, 0, 1<<62), store.Level(number(r, "level", 0, 0, 2)), int(number(r, "n", 100, 1, 500)))
	})
	s.handle("GET /api/news", false, func(_ string, r *http.Request) (any, error) {
		st := b.State()
		since := st.Time - number(r, "hours", 48, 1, 24*90)*time.Hour.Milliseconds()
		return b.Store().News(r.Context(), since, st.Time, st.Market.XMR, int(number(r, "weight", 0, 0, 3)), int(number(r, "n", 100, 1, 300)))
	})
	s.handle("GET /api/prices", false, func(_ string, r *http.Request) (any, error) {
		now := b.State().Time
		return b.Store().Prices(r.Context(), now-number(r, "hours", 48, 1, 24*90)*time.Hour.Milliseconds(), now, 600)
	})
	s.handle("GET /api/history", false, func(_ string, r *http.Request) (any, error) {
		span, ok := ranges[r.URL.Query().Get("range")]
		if !ok {
			span = ranges["day"]
		}
		st := b.State()
		since := max(st.Time-span.Milliseconds(), st.Since-60_000)
		return b.Store().Points(r.Context(), st.Mode, since, st.Time, 600)
	})
	s.handle("GET /api/wait", false, func(_ string, r *http.Request) (any, error) {
		return s.wait(r.Context(), number(r, "after", b.State().Latest, 0, 1<<62), store.Level(number(r, "level", 1, 0, 2)), time.Duration(number(r, "seconds", 50, 0, 3600))*time.Second)
	})
	s.mux.HandleFunc("GET /api/stream", s.stream)

	s.handle("POST /api/hold", false, func(who string, r *http.Request) (any, error) {
		q, err := read[holdRequest](r)
		if err != nil {
			return nil, err
		}
		return b.Hold(r.Context(), who, q.Kind, q.Minutes, q.Why)
	})
	s.handle("POST /api/release", false, func(who string, r *http.Request) (any, error) {
		q, err := read[releaseRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.Release(r.Context(), who, q.ID)
	})
	s.handle("POST /api/judge", false, func(who string, r *http.Request) (any, error) {
		q, err := read[judgeRequest](r)
		if err != nil {
			return nil, err
		}
		res, err := b.Judge(r.Context(), who, q.ID, q.Verdict, q.Note)
		return map[string]string{"result": res}, err
	})
	s.handle("POST /api/forecast", false, func(who string, r *http.Request) (any, error) {
		q, err := read[forecastRequest](r)
		if err != nil {
			return nil, err
		}
		return b.Forecast(r.Context(), who, q.Expect, q.Why, q.News)
	})
	s.handle("POST /api/report", false, func(who string, r *http.Request) (any, error) {
		q, err := read[reportRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.Report(r.Context(), who, q.Text, q.Urgent)
	})

	// From here on only a person.
	s.handle("POST /api/set", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[setRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.Set(r.Context(), q.Controls, q.Confirm)
	})
	s.handle("POST /api/stop", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[stopRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.Stop(r.Context(), q.Sell)
	})
	s.handle("POST /api/agent", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[agentRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.SetHarness(r.Context(), q.Harness)
	})
	s.handle("POST /api/start", true, func(_ string, r *http.Request) (any, error) { return nil, b.Start(r.Context()) })
	s.handle("POST /api/clear", true, func(_ string, r *http.Request) (any, error) { return nil, b.Clear(r.Context()) })
	s.handle("POST /api/sleepless", true, func(_ string, r *http.Request) (any, error) { return nil, b.NeverSleeps(r.Context()) })
	s.handle("POST /api/live/check", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[accountRequest](r)
		if err != nil {
			return nil, err
		}
		return b.CheckAccount(r.Context(), q.Address)
	})
	s.handle("POST /api/live/approval", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[accountRequest](r)
		if err != nil {
			return nil, err
		}
		return b.Approval(r.Context(), q.Address, q.ChainID)
	})
	s.handle("POST /api/live/approve", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[signatureRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.Approve(r.Context(), q.Signature)
	})
	s.handle("POST /api/live/key", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[accountRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.UseKey(r.Context(), q.Address, q.Key)
	})
	s.handle("POST /api/live/start", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[liveRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.GoLive(r.Context(), q.Budget)
	})
	s.handle("POST /api/live/paper", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[paperRequest](r)
		if err != nil {
			return nil, err
		}
		return nil, b.GoPaper(r.Context(), q.Confirm)
	})
	s.handle("POST /api/login", true, func(string, *http.Request) (any, error) {
		code := s.issue(s.codes, codeLife)
		// The part after # stays in the browser: it reaches no server and no log.
		return map[string]string{"url": "http://127.0.0.1:" + strconv.Itoa(s.port) + "/#code=" + code}, nil
	})

	// Open to all: neither says anything to who has no code, or no token to compare.
	s.mux.HandleFunc("GET /api/hello", s.hello)
	s.drainRoutes()
	s.mux.HandleFunc("POST /api/session", s.session)
	s.mux.Handle("GET /", s.pages(site))
}

const (
	codeLife    = time.Minute
	sessionLife = 30 * 24 * time.Hour
)

// session turns a one-time code into a session of the browser.
func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	q, err := read[sessionRequest](r)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	end := s.codes[q.Code]
	delete(s.codes, q.Code)
	s.mu.Unlock()
	if !time.Now().Before(end) {
		fail(w, http.StatusUnauthorized, "This link was used already or is too old. Run `wagyubot` in a terminal for a new one.")
		return
	}
	reply(w, http.StatusOK, map[string]string{"session": s.issue(s.sessions, sessionLife)})
}

// pages serves the dashboard. The files hold nothing secret, so they need no login;
// the page itself asks for one when the API refuses.
func (s *Server) pages(site fs.FS) http.Handler {
	files := http.FileServerFS(site)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			fail(w, http.StatusNotFound, "There is no "+url.PathEscape(r.URL.Path))
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}

// stream sends every new state as a server-sent event.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	if s.who(r) != engine.You {
		fail(w, http.StatusUnauthorized, "Run `wagyubot` in a terminal to open the dashboard.")
		return
	}
	out := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	news, stop := s.bot.Watch()
	defer stop()
	for {
		b, err := json.Marshal(s.bot.State())
		if err != nil {
			return
		}
		_ = out.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := w.Write([]byte("data: " + string(b) + "\n\n")); err != nil {
			return
		}
		if out.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-news:
		}
	}
}

// waitMost is how many entries one answer holds.
const waitMost = 50

// wait returns as soon as the journal has something new of a level, or when time is up.
func (s *Server) wait(ctx context.Context, after int64, least store.Level, long time.Duration) (*Wait, error) {
	news, stop := s.bot.Watch()
	defer stop()
	end := time.After(long)
	seen := after
	for {
		if latest := s.bot.State().Latest; latest > seen {
			seen = latest
			found, err := s.bot.Store().After(ctx, after, least, waitMost)
			if err != nil {
				return nil, err
			}
			if n := len(found); n > 0 {
				if n == waitMost {
					latest = found[n-1].ID // the next call goes on from here
				}
				return &Wait{Entries: found, Latest: latest, State: s.bot.State()}, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-end:
			return &Wait{Entries: []store.Entry{}, Latest: max(after, s.bot.State().Latest), State: s.bot.State()}, nil
		case <-news:
		}
	}
}
