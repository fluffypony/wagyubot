package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fluffypony/wagyubot/internal/api"
	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/client"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/store"
)

var ctx = context.Background()

func start(t *testing.T) (dir string, port int) {
	t.Helper()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	x := fakehl.New(1)
	run, stop := context.WithCancel(ctx)
	go func() {
		for run.Err() == nil {
			x.Step()
			time.Sleep(30 * time.Millisecond)
		}
	}()
	dir = t.TempDir()
	b, err := bot.New(bot.Options{Version: "test", Dir: dir, API: x.URL, WS: x.WS(), Feeds: func(ctx context.Context, b *bot.Bot, user string) {
		go feed.Hyperliquid(ctx, x.WS(), user, nil, b.Put)
	}})
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = l.Addr().(*net.TCPAddr).Port
	s, err := api.New(b, dir, port, fstest.MapFS{"index.html": {Data: []byte("<title>dashboard</title>")}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 2)
	go func() { _ = b.Run(run); done <- true }()
	go func() { _ = s.Serve(run, l); done <- true }()
	t.Cleanup(func() { stop(); <-done; <-done; x.Close() })
	return dir, port
}

func TestWhoMayDoWhat(t *testing.T) {
	dir, port := start(t)
	person, err := client.Person(dir, port)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := client.Agent(dir, port, "Test Harness")

	for i := 0; ; i++ {
		s, err := person.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if s.Phase == bot.Trading {
			break
		}
		if i > 200 {
			t.Fatalf("%+v", s)
		}
		time.Sleep(50 * time.Millisecond)
	}
	var no *client.Refused
	for name, f := range map[string]func() error{
		"set":   func() error { _, err := agent.Set(ctx, engine.Defaults, true); return err },
		"stop":  func() error { return agent.Stop(ctx, true) },
		"start": func() error { return agent.Start(ctx) },
		"clear": func() error { return agent.Clear(ctx) },
		"key":   func() error { return agent.UseKey(ctx, "0x", "0x") },
		"live":  func() error { return agent.GoLive(ctx, 100) },
		"paper": func() error { return agent.GoPaper(ctx, true) },
		"check": func() error { _, err := agent.CheckAccount(ctx, "0x"); return err },
		"login": func() error { _, err := agent.Login(ctx); return err },
	} {
		if err := f(); !errors.As(err, &no) || !strings.Contains(no.Text, "Only a person") {
			t.Errorf("the agent may not %s: %v", name, err)
		}
	}

	// What it may do.
	first, err := agent.Wait(ctx, -1, store.Info, 0)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = person.Report(ctx, "Hello.", false)
	}()
	w, err := agent.Wait(ctx, first.Latest, store.Info, 10*time.Second)
	if err != nil || len(w.Entries) != 1 || w.Entries[0].Text != "Hello." || w.Latest <= first.Latest {
		t.Fatalf("%+v %v", w, err)
	}
	if w, err = agent.Wait(ctx, w.Latest, store.Notice, time.Second); err != nil || len(w.Entries) != 0 {
		t.Fatalf("%+v %v", w, err)
	}
	h, err := agent.Hold(ctx, bot.KindCareful, 30, "A test.")
	if err != nil || h.From != engine.Agent || h.ID == 0 {
		t.Fatalf("%+v %v", h, err)
	}
	if err := agent.Release(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	if err := agent.Report(ctx, "All quiet.", false); err != nil {
		t.Fatal(err)
	}
	s, err := person.State(ctx)
	if err != nil || s.Agent.Name != "Test Harness" || s.Agent.Calls < 5 {
		t.Fatalf("%+v %v", s.Agent, err)
	}
	if j, err := person.Journal(ctx, 0, store.Info, 1); err != nil || len(j) != 1 || j[0].Who != engine.Agent {
		t.Fatalf("%+v %v", j, err)
	}
	c := s.Controls
	c.Risk = "calm"
	if s, err = person.Set(ctx, c, false); err != nil || s.Controls.Risk != "calm" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := person.Fills(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if n, err := agent.News(ctx, 24, 0, 5); err != nil || len(n) != 0 {
		t.Fatal(n, err)
	}
	for _, f := range []string{api.PersonToken, api.AgentToken} {
		if i, err := os.Stat(filepath.Join(dir, f)); err != nil || i.Mode().Perm() != 0o600 {
			t.Fatal(i, err)
		}
	}
	if _, err := client.Person(t.TempDir(), port); !errors.Is(err, client.ErrNotRunning) {
		t.Fatal(err)
	}
}

func TestOtherWebsitesStayOut(t *testing.T) {
	dir, port := start(t)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	token, _ := os.ReadFile(filepath.Join(dir, api.PersonToken))
	send := func(method, path string, h map[string]string) *http.Response {
		t.Helper()
		r, _ := http.NewRequest(method, base+path, strings.NewReader("{}"))
		for k, v := range h {
			if k == "Host" {
				r.Host = v
			}
			r.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	me := "Bearer " + string(token)
	for name, x := range map[string]struct {
		method, path string
		h            map[string]string
		want         int
	}{
		"no token":          {"GET", "/api/state", nil, 401},
		"wrong token":       {"GET", "/api/state", map[string]string{"Authorization": "Bearer x"}, 401},
		"stream, no token":  {"GET", "/api/stream", nil, 401},
		"another host name": {"GET", "/api/state", map[string]string{"Authorization": me, "Host": "evil.example"}, 421},
		"another website":   {"POST", "/api/stop", map[string]string{"Authorization": me, "Origin": "https://evil.example", "Content-Type": "application/json"}, 403},
		"a form":            {"POST", "/api/stop", map[string]string{"Authorization": me, "Content-Type": "text/plain"}, 415},
		"a wrong code":      {"GET", "/login?code=1", nil, 200}, // shows the page, but opens no session
		"no such call":      {"GET", "/api/withdraw", map[string]string{"Authorization": me}, 404},
		"an unknown field":  {"POST", "/api/stop", map[string]string{"Authorization": me, "Content-Type": "application/json"}, 200},
		"the page":          {"GET", "/", nil, 200},
	} {
		res := send(x.method, x.path, x.h)
		if res.StatusCode != x.want {
			t.Errorf("%s: HTTP %d, want %d", name, res.StatusCode, x.want)
		}
		if name == "a wrong code" && len(res.Cookies()) != 0 {
			t.Error("a wrong code opened a session")
		}
	}

	// The browser's way in works once.
	person, _ := client.Person(dir, port)
	url, err := person.Login(ctx)
	if err != nil || !strings.HasPrefix(url, base+"/login?code=") {
		t.Fatal(url, err)
	}
	res := send("GET", strings.TrimPrefix(url, base), nil)
	if len(res.Cookies()) != 1 || !res.Cookies()[0].HttpOnly || res.Cookies()[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("%+v", res.Cookies())
	}
	c := res.Cookies()[0]
	if again := send("GET", strings.TrimPrefix(url, base), nil); len(again.Cookies()) != 0 {
		t.Fatal("a code works twice")
	}
	if res := send("GET", "/api/state", map[string]string{"Cookie": c.Name + "=" + c.Value}); res.StatusCode != 200 {
		t.Fatal(res.Status)
	}
	end, sum, _ := strings.Cut(c.Value, ".")
	later, _ := strconv.ParseInt(end, 10, 64)
	for name, v := range map[string]string{"one that lasts longer": strconv.FormatInt(later+1, 10) + "." + sum, "one without an end": sum, "one that is over": "1." + sum} {
		if res := send("GET", "/api/state", map[string]string{"Cookie": c.Name + "=" + v}); res.StatusCode != 401 {
			t.Errorf("a forged session, %s: %s", name, res.Status)
		}
	}
	res = send("GET", "/api/stream", map[string]string{"Cookie": c.Name + "=" + c.Value})
	line, err := bufio.NewReader(res.Body).ReadString('\n')
	var s bot.State
	if err != nil || json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &s) != nil || s.Version != "test" {
		t.Fatal(line, err)
	}
}

// Whoever asks again after the last answer sees every entry, however many there are.
func TestWaitSkipsNothing(t *testing.T) {
	dir, port := start(t)
	person, err := client.Person(dir, port)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if s, err := person.State(ctx); err != nil {
			t.Fatal(err)
		} else if s.Market.Ready {
			break
		} else if i > 200 {
			t.Fatal("no market")
		}
		time.Sleep(50 * time.Millisecond)
	}
	const many = 120
	for i := range many {
		if err := person.Report(ctx, fmt.Sprint("line ", i), false); err != nil {
			t.Fatal(err)
		}
	}
	next, after := 0, int64(0)
	for next < many {
		w, err := person.Wait(ctx, after, store.Info, 2*time.Second)
		if err != nil || len(w.Entries) == 0 || w.Latest <= after {
			t.Fatalf("stuck at line %d: %+v %v", next, w, err)
		}
		for _, e := range w.Entries {
			if e.ID <= after {
				t.Fatalf("entry %d twice", e.ID)
			}
			if after = e.ID; e.Kind == "note" {
				if e.Text != fmt.Sprint("line ", next) {
					t.Fatalf("%q instead of line %d", e.Text, next)
				}
				next++
			}
		}
		after = w.Latest
	}
	if w, err := person.Wait(ctx, after, store.Urgent, 0); err != nil || len(w.Entries) != 0 || w.Latest < after {
		t.Fatalf("%+v %v", w, err)
	}
}
