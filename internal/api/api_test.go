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
	"runtime"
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

func start(t *testing.T, options ...func(*bot.Options)) (dir string, port int) {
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
	o := bot.Options{Version: "test", Dir: dir, API: x.URL, WS: x.WS(), Feeds: func(ctx context.Context, b *bot.Bot, user string) {
		go feed.Hyperliquid(ctx, x.WS(), user, nil, b.Put)
	}}
	for _, f := range options {
		f(&o)
	}
	b, err := bot.New(o)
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
		"set": func() error { _, err := agent.Set(ctx, engine.Defaults, true); return err },
		"calls": func() error {
			c := engine.Defaults
			c.Calls = true
			_, err := agent.Set(ctx, c, true)
			return err
		},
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
		if i, err := os.Stat(filepath.Join(dir, f)); err != nil || i.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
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
		"the old login":     {"GET", "/login?code=1", nil, 404},
		"a cookie":          {"GET", "/api/state", map[string]string{"Cookie": "wagyubot=" + string(token)}, 401},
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

}

// The browser's way in: a code in the address, after the #, which works once and
// becomes a session that the page sends itself.
func TestSessions(t *testing.T) {
	dir, port := start(t)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	person, _ := client.Person(dir, port)
	url, err := person.Login(ctx)
	code, ok := strings.CutPrefix(url, base+"/#code=")
	if err != nil || !ok {
		t.Fatal(url, err)
	}

	open := func(code string, h map[string]string) (*http.Response, string) {
		t.Helper()
		r, _ := http.NewRequest("POST", base+"/api/session", strings.NewReader(`{"code":"`+code+`"}`))
		r.Header.Set("Content-Type", "application/json")
		for k, v := range h {
			r.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct{ Session string }
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res, out.Session
	}
	for name, h := range map[string]map[string]string{"another website": {"Origin": "https://evil.example"}, "a form": {"Content-Type": "text/plain"}} {
		if res, _ := open(code, h); res.StatusCode == 200 {
			t.Fatal("a session for " + name)
		}
	}
	if res, id := open("1", nil); res.StatusCode != 401 || id != "" {
		t.Fatal("a wrong code opened a session", res.Status)
	}
	res, id := open(code, nil)
	if res.StatusCode != 200 || len(id) != 64 || len(res.Cookies()) != 0 {
		t.Fatal(res.Status, id, res.Cookies())
	}
	if res, again := open(code, nil); res.StatusCode != 401 || again != "" {
		t.Fatal("a code works twice")
	}

	get := func(base, path, id string) *http.Response {
		t.Helper()
		r, _ := http.NewRequest("GET", base+path, nil)
		r.Header.Set("Authorization", "Bearer "+id)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	if res := get(base, "/api/state", id); res.StatusCode != 200 {
		t.Fatal(res.Status)
	}
	line, err := bufio.NewReader(get(base, "/api/stream", id).Body).ReadString('\n')
	var s bot.State
	if err != nil || json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &s) != nil || s.Version != "test" {
		t.Fatal(line, err)
	}

	// A bot that starts again knows no session of the one before.
	dir2, port2 := start(t)
	for _, name := range []string{api.PersonToken, api.AgentToken} {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		if err := os.WriteFile(filepath.Join(dir2, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if res := get("http://127.0.0.1:"+strconv.Itoa(port2), "/api/state", id); res.StatusCode != 401 {
		t.Fatal("a session outlived its bot: ", res.Status)
	}
}

func TestHello(t *testing.T) {
	dir, port := start(t)
	person, _ := os.ReadFile(filepath.Join(dir, api.PersonToken))
	agent, _ := os.ReadFile(filepath.Join(dir, api.AgentToken))
	ask := func(nonce string) (int, api.Hello) {
		t.Helper()
		res, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/api/hello?nonce=" + nonce)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var h api.Hello
		_ = json.NewDecoder(res.Body).Decode(&h)
		return res.StatusCode, h
	}
	nonce := strings.Repeat("0a", 16)
	code, h := ask(nonce)
	if code != 200 || h.Person != api.Proof(string(person), port, nonce) || h.Agent != api.Proof(string(agent), port, nonce) {
		t.Fatal(code, h)
	}
	for _, bad := range []string{"", "0a0a", strings.Repeat("0a", 65), strings.Repeat("zz", 16)} {
		if code, h := ask(bad); code != 400 || h.Person != "" {
			t.Errorf("%q: %d %+v", bad, code, h)
		}
	}
}

// Another user holds a port that a command takes for the bot's, has the real bot on
// its own port make the proof, and waits for what the command sends next.
func TestAProofFromAnotherPortIsNoProof(t *testing.T) {
	dir, port := start(t)
	in, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	got := make(chan string, 1)
	go func() {
		var next []byte
		defer func() { got <- string(next) }()
		c, err := in.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		hello, err := http.ReadRequest(r)
		if err != nil {
			return
		}
		real := "127.0.0.1:" + strconv.Itoa(port)
		bot, err := net.Dial("tcp", real)
		if err != nil {
			return
		}
		defer bot.Close()
		hello.Host = real
		if hello.Write(bot) != nil {
			return
		}
		res, err := http.ReadResponse(bufio.NewReader(bot), hello)
		if err != nil || res.StatusCode != http.StatusOK || res.Write(c) != nil {
			return
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		next = make([]byte, 4096)
		n, _ := r.Read(next)
		next = next[:n]
	}()

	stranger := in.Addr().(*net.TCPAddr).Port
	p, err := client.Person(dir, stranger)
	if err != nil {
		t.Fatal(err)
	}
	var other *client.Stranger
	if _, err := p.State(ctx); !errors.As(err, &other) {
		t.Error("the relay was taken for the bot: ", err)
	}
	if sent := <-got; sent != "" {
		t.Fatal("the relay was sent: ", sent)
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
