package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/fluffypony/wagyubot/internal/api"
	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

var drainRoutes = []string{
	"GET /api/drain", "POST /api/drain/challenge", "POST /api/drain/prove", "POST /api/drain/coin",
	"POST /api/drain/quote", "POST /api/drain/order", "POST /api/drain/refund",
	"POST /api/drain/out/quote", "POST /api/drain/out", "POST /api/drain/out/message", "POST /api/drain/out/sign", "POST /api/drain/out/cancel", "POST /api/drain/in",
}

type caller struct {
	t     *testing.T
	base  string
	token string
}

func (c caller) ask(route string, in any) (int, string) {
	c.t.Helper()
	method, path, _ := strings.Cut(route, " ")
	var body io.Reader
	if method == http.MethodPost {
		b, err := json.Marshal(in)
		if err != nil {
			c.t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

// safe collects what the program logs.
type safe struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safe) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safe) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestTheDrainIsForAPersonOnly(t *testing.T) {
	const stranger = "0x1111111111111111111111111111111111111111"
	w := fakewagyu.New(fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Ethereum, Address: stranger, Symbol: "PEPE\u202e\x07",
		Name: "<b>\u202egnp.exe</b>\n" + strings.Repeat("x", 500), Decimals: 18}, Price: 1})
	t.Cleanup(w.Close)
	logs := &safe{}
	dir, port := start(t, func(o *bot.Options) { o.Wagyu = w.Client() })
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	token := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	person := caller{t, base, token(api.PersonToken)}
	agent := caller{t, base, token(api.AgentToken)}
	for _, route := range drainRoutes {
		if code, body := agent.ask(route, map[string]any{}); code != http.StatusForbidden || !strings.Contains(body, "Only a person") {
			t.Errorf("the agent and %s: %d %s", route, code, body)
		}
		if code, _ := (caller{t, base, ""}).ask(route, map[string]any{}); code != http.StatusUnauthorized {
			t.Errorf("a stranger and %s: %d", route, code)
		}
	}
	if code, body := agent.ask("POST /api/sleepless", map[string]any{}); code != http.StatusForbidden || !strings.Contains(body, "Only a person") {
		t.Errorf("the agent answers the warning about sleep: %d %s", code, body)
	}
	if w.Count(fakewagyu.Tokens)+w.Count(fakewagyu.Quote)+w.Count(fakewagyu.Create) != 0 {
		t.Fatal("a refused caller reached Wagyu")
	}

	var seen []string
	ok := func(route string, in any, into any) {
		t.Helper()
		code, body := person.ask(route, in)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", route, code, body)
		}
		seen = append(seen, body)
		if into != nil {
			if err := json.Unmarshal([]byte(body), into); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The words of a stranger arrive without what could hide or turn them around.
	var coin drain.Coin
	ok("POST /api/drain/coin", map[string]any{"chain": 1, "address": stranger}, &coin)
	if coin.Listed || coin.Symbol != "PEPE" || !strings.HasPrefix(coin.Name, "<b>gnp.exe</b> xxx") || len([]rune(coin.Name)) != 48 {
		t.Fatalf("%q %q", coin.Symbol, coin.Name)
	}
	// No route takes the address that the USDC goes to.
	for _, route := range []string{"POST /api/drain/order", "POST /api/drain/quote"} {
		code, body := person.ask(route, map[string]any{"chain": 1, "address": stranger, "amount": "30", "toAddress": stranger})
		if code != http.StatusBadRequest || !strings.Contains(body, "unknown field") {
			t.Fatal(route, code, body)
		}
	}

	k, err := hl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var challenge struct{ Text string }
	ok("POST /api/drain/challenge", map[string]any{"address": k.Address()}, &challenge)
	var v drain.View
	ok("POST /api/drain/prove", map[string]any{"signature": k.SignPersonal(challenge.Text)}, &v)
	if v.Account != k.Address() || len(v.Coins) < 25 || len(v.Chains) != 8 {
		t.Fatalf("%+v", v)
	}
	// Looking at another account in the dialog ends the proof.
	code, body := person.ask("POST /api/live/check", map[string]any{"address": "0x00000000000000000000000000000000000000a1"})
	if code != http.StatusOK {
		t.Fatal(code, body)
	}
	if _, body = person.ask("GET /api/drain", nil); strings.Contains(body, k.Address()) {
		t.Fatal("the proof stays:", body)
	}
	ok("POST /api/drain/challenge", map[string]any{"address": k.Address()}, &challenge)
	ok("POST /api/drain/prove", map[string]any{"signature": k.SignPersonal(challenge.Text)}, nil)

	var e drain.Estimate
	ok("POST /api/drain/quote", map[string]any{"chain": 1, "address": stranger, "amount": "30"}, &e)
	// Wagyu asks for a refund address at the first read already, so that nothing waits.
	w.Change(func(o *wagyu.Order) { o.State = wagyu.State{Kind: "action_required", Action: "refund_address"} })
	ok("POST /api/drain/order", map[string]any{"chain": 1, "address": stranger, "amount": "30", "seenAccount": e.Account, "seenOut": e.Out}, &v)
	if len(v.Orders) != 1 || v.Orders[0].Refund != "Ethereum" || v.Orders[0].Coin.Listed {
		t.Fatalf("%+v", v.Orders)
	}
	// The words of a stranger are no part of a sentence of the bot.
	if strings.Contains(strings.Join(append(v.Orders[0].Text, v.Orders[0].Title), " "), "PEPE") {
		t.Fatal(v.Orders[0].Text)
	}

	// The agent sees that there is an order and how far it is, and nothing else.
	code, state := agent.ask("GET /api/state", nil)
	var s bot.State
	if code != http.StatusOK || json.Unmarshal([]byte(state), &s) != nil || s.Drain == nil || s.Drain.State != "action_required" || !s.Drain.Open || !s.Drain.Needs {
		t.Fatal(code, state)
	}
	if !strings.Contains(state, `"kind":"swap","text":"A swap at Wagyu needs you.`) {
		t.Fatal(state)
	}
	_, journal := agent.ask("GET /api/journal", nil)
	if !strings.Contains(journal, "needs you. Open it on the dashboard.") {
		t.Fatal(journal)
	}
	ok("POST /api/drain/refund", map[string]any{"id": v.Orders[0].ID, "address": k.Address()}, &v)
	if v.Orders[0].State != "paused" || len(w.Returns()) != 1 {
		t.Fatalf("%+v %v", v.Orders[0], w.Returns())
	}
	ok("GET /api/drain", nil, nil)

	session, order := w.Sessions()[0], w.Newest()
	for what, text := range map[string]string{"the state": state, "the journal": journal} {
		for _, secret := range []string{order.DepositAddress, order.OrderID, "PEPE", "gnp.exe", k.Address()} {
			if strings.Contains(text, secret) {
				t.Errorf("%s tells the agent %q", what, secret)
			}
		}
	}
	for _, text := range append(seen, state, journal, logs.String()) {
		if strings.Contains(text, session) {
			t.Fatal("the session got out:", text)
		}
	}
}
