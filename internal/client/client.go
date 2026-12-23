// Package client talks to the bot that runs on this computer.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	base  string
	token string
	agent string
	http  *http.Client
}

// ErrNotRunning means that no bot answers on this computer.
var ErrNotRunning = errors.New("WagyuBot is not running. Start it with: wagyubot service start")

// Person returns a client that may do everything the user may.
func Person(dir string, port int) (*Client, error) { return open(dir, port, api.PersonToken, "") }

// Agent returns a client with the few rights of an AI agent. name says which one.
func Agent(dir string, port int, name string) (*Client, error) {
	return open(dir, port, api.AgentToken, name)
}

func open(dir string, port int, file, agent string) (*Client, error) {
	b, err := os.ReadFile(filepath.Join(dir, file))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotRunning
	}
	if err != nil {
		return nil, err
	}
	return &Client{base: "http://127.0.0.1:" + strconv.Itoa(port), token: strings.TrimSpace(string(b)), agent: agent, http: &http.Client{}}, nil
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
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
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

// Report writes a line for the user into the journal.
func (c *Client) Report(ctx context.Context, text string, urgent bool) error {
	return c.post(ctx, "/api/report", map[string]any{"text": text, "urgent": urgent}, nil)
}

// Set changes the controls.
func (c *Client) Set(ctx context.Context, x engine.Controls, confirm bool) (s *bot.State, err error) {
	err = c.post(ctx, "/api/set", map[string]any{"budget": x.Budget, "risk": x.Risk, "news": x.News, "confirm": confirm}, &s)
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
