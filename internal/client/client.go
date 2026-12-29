// Package client talks to the bot that runs on this computer.
//
// Any user of the computer can listen on the bot's port while the bot is down. So on
// every connection the server first proves that it knows the token, and only then
// does the token, or a key, go that way.
package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/api"
	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/store"
)

// Client is a connection to the running bot.
type Client struct {
	dir   string
	port  int
	token string
	// proof picks, from the server's answer to a hello, the one for our token.
	proof func(api.Hello) string
	agent string
	http  *http.Client
}

// ErrNotRunning means that no bot answers on this computer.
var ErrNotRunning = errors.New("WagyuBot is not running. Start it with: wagyubot service start")

// Stranger means that what answers on the port could not prove that it is the bot.
type Stranger struct {
	Dir  string
	Port int
}

func (s *Stranger) Error() string {
	// It may be another bot of the same person, which must not be ended for this.
	return fmt.Sprintf("another program answers on port %d: it is not the bot of %s, so nothing secret was sent to it. "+
		"If it is a bot of yours with another folder, set WAGYUBOT_DIR to that folder. "+
		"Otherwise find that program and end it, or set WAGYUBOT_PORT to another port", s.Port, s.Dir)
}

// Person returns a client that may do everything the user may.
func Person(dir string, port int) (*Client, error) {
	return open(dir, port, api.PersonToken, "", func(h api.Hello) string { return h.Person })
}

// Agent returns a client with the few rights of an AI agent. name says which one.
func Agent(dir string, port int, name string) (*Client, error) {
	return open(dir, port, api.AgentToken, name, func(h api.Hello) string { return h.Agent })
}

func open(dir string, port int, file, agent string, proof func(api.Hello) string) (*Client, error) {
	b, err := os.ReadFile(filepath.Join(dir, file))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotRunning
	}
	if err != nil {
		return nil, err
	}
	c := &Client{dir: dir, port: port, token: strings.TrimSpace(string(b)), proof: proof, agent: agent}
	// A transport of its own: no proxy, and no connection that was not opened by
	// dial. Each request has a connection to itself, which costs nothing here.
	c.http = &http.Client{Transport: &http.Transport{DialContext: c.dial, DisableKeepAlives: true}}
	return c, nil
}

// helloIn is how long a server gets to prove itself, and helloMost how much it may
// say for it. The bot says less than a kilobyte.
const (
	helloIn   = 10 * time.Second
	helloMost = 8 << 10
)

// dial opens a connection and has the server prove on it that it is the bot. A
// proof on one connection says nothing about the next, so each gets its own.
func (c *Client) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	ctx, stop := context.WithTimeout(ctx, helloIn)
	defer stop()
	conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, ErrNotRunning
	}
	end, _ := ctx.Deadline()
	_ = conn.SetDeadline(end)
	interrupt := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	err = c.hello(conn, addr)
	if !interrupt() && err == nil {
		err = ErrNotRunning
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// hello asks the server at the other end to prove that it knows our token.
func (c *Client) hello(conn net.Conn, addr string) error {
	random := make([]byte, 32)
	_, _ = rand.Read(random)
	nonce := hex.EncodeToString(random)
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/api/hello?nonce="+nonce, nil)
	if err != nil {
		return err
	}
	if err := req.Write(conn); err != nil {
		return ErrNotRunning
	}
	// The limit holds for the headers too, which ReadResponse would take without end.
	r := bufio.NewReader(io.LimitReader(conn, helloMost))
	// Without any answer it is a bot that ends, or one that is not up yet.
	if _, err := r.Peek(1); err != nil {
		return ErrNotRunning
	}
	other := &Stranger{Dir: c.dir, Port: c.port}
	res, err := http.ReadResponse(r, req)
	if err != nil {
		return other
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	var h api.Hello
	switch {
	case err != nil || res.StatusCode != http.StatusOK || json.Unmarshal(b, &h) != nil:
		return other
	// Anything after the answer would be taken for the answer to our request.
	case r.Buffered() > 0:
		return other
	case !hmac.Equal([]byte(c.proof(h)), []byte(api.Proof(c.token, c.port, nonce))):
		return other
	}
	return nil
}

// Refused is an answer of the bot that it will not do something.
type Refused struct {
	Text string
	// Confirm names what the user has to agree to first, or is "".
	Confirm string
}

func (r *Refused) Error() string { return r.Text }

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(c.port)+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	if c.agent != "" {
		req.Header.Set("X-Agent", c.agent)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var other *Stranger
		if errors.As(err, &other) {
			return other
		}
		return ErrNotRunning
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		var e struct{ Error, Confirm string }
		if json.Unmarshal(b, &e) != nil || e.Error == "" {
			return fmt.Errorf("the bot answered with HTTP %d", res.StatusCode)
		}
		return &Refused{Text: e.Error, Confirm: e.Confirm}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.call(ctx, http.MethodGet, path, nil, out)
}

func (c *Client) post(ctx context.Context, path string, in map[string]any, out any) error {
	if in == nil {
		in = map[string]any{}
	}
	return c.call(ctx, http.MethodPost, path, in, out)
}

// State returns what the bot does now.
func (c *Client) State(ctx context.Context) (s *bot.State, err error) {
	err = c.get(ctx, "/api/state", &s)
	return
}

// Wait returns when something of a level happened after a journal entry, or when the
// time is over.
func (c *Client) Wait(ctx context.Context, after int64, level store.Level, long time.Duration) (w *api.Wait, err error) {
	q := url.Values{"level": {strconv.Itoa(int(level))}, "seconds": {strconv.Itoa(int(long.Seconds()))}}
	if after >= 0 {
		q.Set("after", strconv.FormatInt(after, 10))
	}
	err = c.get(ctx, "/api/wait?"+q.Encode(), &w)
	return
}

// Journal returns the newest entries of a level, newest first.
func (c *Client) Journal(ctx context.Context, after int64, level store.Level, n int) (e []store.Entry, err error) {
	err = c.get(ctx, fmt.Sprintf("/api/journal?after=%d&level=%d&n=%d", after, level, n), &e)
	return
}

// Fills returns the newest executions, newest first.
func (c *Client) Fills(ctx context.Context, n int) (f []store.Fill, err error) {
	err = c.get(ctx, fmt.Sprintf("/api/fills?n=%d", n), &f)
	return
}

// News returns what the sources reported in the last hours, newest first.
func (c *Client) News(ctx context.Context, hours, weight, n int) (l []store.News, err error) {
	err = c.get(ctx, fmt.Sprintf("/api/news?hours=%d&weight=%d&n=%d", hours, weight, n), &l)
	return
}

// History returns the profit over time, for a day, week, month or all of it.
func (c *Client) History(ctx context.Context, span string) (p []store.Point, err error) {
	err = c.get(ctx, "/api/history?"+url.Values{"range": {span}}.Encode(), &p)
	return
}

// Hold keeps the bot back for some minutes.
func (c *Client) Hold(ctx context.Context, kind string, minutes int, why string) (l bot.Limit, err error) {
	err = c.post(ctx, "/api/hold", map[string]any{"kind": kind, "minutes": minutes, "why": why}, &l)
	return
}

// Release ends a hold early.
func (c *Client) Release(ctx context.Context, id int64) error {
	return c.post(ctx, "/api/release", map[string]any{"id": id}, nil)
}

// Judge says what a news item is worth.
func (c *Client) Judge(ctx context.Context, id, verdict, note string) (string, error) {
	var r struct{ Result string }
	err := c.post(ctx, "/api/judge", map[string]any{"id": id, "verdict": verdict, "note": note}, &r)
	return r.Result, err
}

// Forecast says what the agent expects of Monero in the next 24 hours.
func (c *Client) Forecast(ctx context.Context, expect, why, news string) (f bot.Forecast, err error) {
	err = c.post(ctx, "/api/forecast", map[string]any{"expect": expect, "why": why, "news": news}, &f)
	return
}

// Report writes a line for the user into the journal.
func (c *Client) Report(ctx context.Context, text string, urgent bool) error {
	return c.post(ctx, "/api/report", map[string]any{"text": text, "urgent": urgent}, nil)
}

// Set changes the controls.
func (c *Client) Set(ctx context.Context, x engine.Controls, confirm bool) (s *bot.State, err error) {
	err = c.post(ctx, "/api/set", map[string]any{"budget": x.Budget, "risk": x.Risk, "news": x.News, "calls": x.Calls, "confirm": confirm}, &s)
	return
}

// SetHarness chooses the AI agent that the bot starts by itself, or "" for none.
func (c *Client) SetHarness(ctx context.Context, id string) error {
	return c.post(ctx, "/api/agent", map[string]any{"harness": id}, nil)
}

// Stop takes all orders down, and sells everything if sell is set.
func (c *Client) Stop(ctx context.Context, sell bool) error {
	return c.post(ctx, "/api/stop", map[string]any{"sell": sell}, nil)
}

// Start ends a stop.
func (c *Client) Start(ctx context.Context) error { return c.post(ctx, "/api/start", nil, nil) }

// Clear ends the alarms that wait for a person.
func (c *Client) Clear(ctx context.Context) error { return c.post(ctx, "/api/clear", nil, nil) }

// CheckAccount looks at an account for live trading.
func (c *Client) CheckAccount(ctx context.Context, addr string) (k *bot.Check, err error) {
	err = c.post(ctx, "/api/live/check", map[string]any{"address": addr}, &k)
	return
}

// UseKey gives the bot an API wallet key.
func (c *Client) UseKey(ctx context.Context, addr, key string) error {
	return c.post(ctx, "/api/live/key", map[string]any{"address": addr, "key": key}, nil)
}

// GoLive starts to trade with real money.
func (c *Client) GoLive(ctx context.Context, budget float64) error {
	return c.post(ctx, "/api/live/start", map[string]any{"budget": budget}, nil)
}

// GoPaper ends it.
func (c *Client) GoPaper(ctx context.Context, confirm bool) error {
	return c.post(ctx, "/api/live/paper", map[string]any{"confirm": confirm}, nil)
}

// Login returns an address that opens the dashboard once.
func (c *Client) Login(ctx context.Context) (string, error) {
	var r struct{ URL string }
	err := c.post(ctx, "/api/login", nil, &r)
	return r.URL, err
}
