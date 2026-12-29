package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/fakehl"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/harness"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/mcp"
	"github.com/fluffypony/wagyubot/internal/news"
	"github.com/fluffypony/wagyubot/internal/service"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// The test binary is also the program: started with this variable, it runs main
// against a fake exchange, and reaches no news site, desktop or agent.
const asProgram = "WAGYUBOT_TEST_PROGRAM"

// withAgent lets that program see the agents on this computer.
const withAgent = "WAGYUBOT_TEST_AGENT"

// withNews makes it read two reports of one event, and one of another.
const withNews = "WAGYUBOT_TEST_NEWS"

// unwatched is set for a bot on a system that neither keeps awake nor says when it sleeps.
const unwatched = "WAGYUBOT_TEST_UNWATCHED"

// testNews is what that program reads, as the sources would hand it over.
func testNews() []store.News {
	at := time.Now().UnixMilli() - 60_000
	item := func(id, publisher string, tier int, kind, title string) store.News {
		return store.News{ID: id, Time: at, Source: publisher, Publisher: publisher, Tier: tier, Title: title, Kind: kind, Weight: bot.Critical}
	}
	return []store.News{
		item("a", "Paper", bot.Press, "outage", "Hyperliquid stands still, says Paper"),
		item("b", "Exchange", bot.Official, "outage", "Withdrawals of HXMR are stuck"),
		item("c", "Paper", bot.Press, "hack", "A theft that only Paper reports"),
	}
}

func TestMain(m *testing.M) {
	if db := os.Getenv(alarmIn); db != "" {
		alarm(db)
		return
	}
	if api := os.Getenv(asProgram); api != "" {
		ws := "ws" + strings.TrimPrefix(api, "http") + "/ws"
		tune = func(o *bot.Options) {
			o.API, o.WS = api, ws
			o.Wagyu = wagyu.At("http://127.0.0.1:1", http.DefaultClient) // nobody answers there
			o.Feeds = func(ctx context.Context, b *bot.Bot, user string) { go feed.Hyperliquid(ctx, ws, user, nil, b.Put) }
			o.Newest = nil
			if os.Getenv(withAgent) == "" {
				o.Harnesses = nil
			}
		}
		readNews = func(ctx context.Context, o news.Options) {
			if os.Getenv(withNews) != "" {
				if err := o.Out(ctx, testNews()); err != nil {
					panic(err)
				}
			}
			<-ctx.Done()
		}
		showAlert = func(string, string) error { return nil }
		keepAwake = func() (func(), error) { return func() {}, nil }
		watchSleep = func(func(context.Context), func(), func(bool)) (func(), error) { return func() {}, nil }
		fullyAwake = func() bool { return true }
		if os.Getenv(unwatched) != "" { // the system does neither
			keepAwake = func() (func(), error) { return func() {}, errors.New("no") }
			watchSleep = func(func(context.Context), func(), func(bool)) (func(), error) { return func() {}, errors.New("no") }
		}
		retry = 100 * time.Millisecond
		main()
		return
	}
	os.Exit(m.Run())
}

const wallet = "0x1111111111111111111111111111111111111111"

// world is a fake exchange, a home and a bot's directory of one test.
type world struct {
	t    *testing.T
	x    *fakehl.Exchange
	dir  string
	port int
	key  string
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func newWorld(t *testing.T) *world {
	t.Helper()
	if testing.Short() {
		t.Skip("runs the whole program")
	}
	home := t.TempDir()
	w := &world{t: t, x: fakehl.New(1), dir: filepath.Join(home, ".wagyubot"), port: freePort(t)}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("WAGYUBOT_DIR", w.dir)
	t.Setenv("WAGYUBOT_PORT", strconv.Itoa(w.port))
	t.Setenv(asProgram, w.x.URL)
	key, err := hl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	w.key = key.Hex()
	w.x.AddUser(wallet, key.Address(), 800)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(30 * time.Millisecond):
				w.x.Step()
			}
		}
	}()
	t.Cleanup(func() { close(done); w.x.Close() })
	return w
}

// process is a running "wagyubot run".
type process struct {
	cmd   *exec.Cmd
	ended chan error
	errs  *buffer
}

type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func (w *world) start(env ...string) *process {
	w.t.Helper()
	p := &process{cmd: exec.Command(os.Args[0], "run"), ended: make(chan error, 1), errs: &buffer{}}
	p.cmd.Env = append(os.Environ(), env...)
	p.cmd.Stdout, p.cmd.Stderr = p.errs, p.errs
	if err := p.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	go func() { p.ended <- p.cmd.Wait() }()
	w.t.Cleanup(func() { _ = p.cmd.Process.Kill() })
	return p
}

func (p *process) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-p.ended:
		p.ended <- err
		return err
	case <-time.After(40 * time.Second):
		t.Fatalf("the program does not end:\n%s", p.errs)
		return nil
	}
}

// command runs a command line in this process.
func (w *world) command(term bool, input string, args ...string) (int, string) {
	w.t.Helper()
	var out bytes.Buffer
	c := &cli{dir: w.dir, port: w.port, in: strings.NewReader(input), out: &out, errs: &out, term: term, width: 80}
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	return c.run(ctx, args), out.String()
}

// must runs a command that has to end with a code, and returns what it printed.
func (w *world) must(code int, args ...string) string {
	w.t.Helper()
	got, out := w.command(false, "", args...)
	if got != code {
		w.t.Fatalf("wagyubot %s: exit %d, want %d\n%s", strings.Join(args, " "), got, code, out)
	}
	return out
}

func (w *world) state() (s *bot.State) {
	code, out := w.command(false, "", "status", "--json")
	if code == 0 {
		_ = json.Unmarshal([]byte(out), &s)
	}
	return s
}

func (w *world) until(what string, ok func(*bot.State) bool) *bot.State {
	w.t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if s := w.state(); s != nil && ok(s) {
			return s
		}
	}
	log, _ := os.ReadFile(filepath.Join(w.dir, logName))
	w.t.Fatalf("waited in vain for %s\n%s", what, log)
	return nil
}

func (w *world) orders() (n int) {
	w.x.See(wallet, func(a *fakehl.Account) { n = len(a.Orders) })
	return n
}

func trading(s *bot.State) bool { return s.Phase == bot.Trading && len(s.Orders) > 0 }

// goLive types the three steps at a terminal, with another risk if one is given. It
// returns what was shown.
func (w *world) goLive(risk ...string) string {
	w.t.Helper()
	old := secret
	w.t.Cleanup(func() { secret = old })
	secret = func(*cli, context.Context, string) (string, error) { return w.key, nil }
	code, out := w.command(true, wallet+"\n600\n"+strings.Join(risk, "")+"\n600\n", "live")
	if code != 0 || !strings.Contains(out, "now trades with real money") {
		w.t.Fatalf("exit %d\n%s", code, out)
	}
	if strings.Contains(out, w.key) {
		w.t.Fatal("the key was printed")
	}
	return out
}

// The promise that matters most: whatever asks the program to end, no live order
// stays behind, and the log says why it ended.
func TestEndTakesLiveOrdersDown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such signals")
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			w := newWorld(t)
			p := w.start()
			w.until("paper orders", trading)
			w.goLive()
			// The bot may be moving an order at the moment when it is counted.
			w.until("live orders", func(s *bot.State) bool { return s.Mode == bot.Live && trading(s) && w.orders() > 0 })
			if err := p.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			// A second, impatient signal changes nothing.
			_ = p.cmd.Process.Signal(sig)
			if err := p.end(t); err != nil {
				t.Fatalf("%v\n%s", err, p.errs)
			}
			if n := w.orders(); n != 0 {
				t.Fatalf("%d orders left behind\n%s", n, p.errs)
			}
			log, err := os.ReadFile(filepath.Join(w.dir, logName))
			if err != nil || !strings.Contains(string(log), "received the signal "+sig.String()) || !strings.Contains(string(log), "WagyuBot ended") {
				t.Fatalf("%v\n%s", err, log)
			}
			// Ctrl+C is the user. The others come from the system too, when it shuts down.
			if _, err := os.Stat(filepath.Join(w.dir, endedName)); (err == nil) != (sig == syscall.SIGINT) {
				t.Fatal("ended by the user:", err == nil)
			}
		})
	}
}

// What the system refuses reaches the person, not only the log.
func TestTheComputerThatCannotBeWatched(t *testing.T) {
	w := newWorld(t)
	w.start(unwatched + "=1")
	w.until("paper orders", trading)
	w.goLive()
	w.until("one need for both", func(s *bot.State) bool {
		return slices.ContainsFunc(s.Needs, func(n bot.Need) bool { return n.Kind == "sleep" && strings.Contains(n.Text, "neither keep") })
	})
}

// Whoever read the output may go away. The program must not die of the broken pipe
// with its orders out.
func TestBrokenOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGPIPE")
	}
	w := newWorld(t)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "run")
	cmd.Stdout, cmd.Stderr = write, write
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	write.Close()
	read.Close()
	w.until("orders", trading)
	w.goLive()
	w.until("live orders", func(s *bot.State) bool { return s.Mode == bot.Live && trading(s) })
	_ = cmd.Process.Signal(syscall.SIGTERM) // it now logs into the broken pipe
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if n := w.orders(); n != 0 {
		t.Fatalf("%d orders left behind", n)
	}
}

func TestOneBot(t *testing.T) {
	w := newWorld(t)
	first := w.start()
	w.until("the bot", func(*bot.State) bool { return true })

	// The same directory on another port, and the same port with another directory.
	for _, env := range []string{"WAGYUBOT_PORT=" + strconv.Itoa(freePort(t)), "WAGYUBOT_DIR=" + t.TempDir()} {
		second := w.start(env)
		if err := second.end(t); err == nil {
			t.Fatalf("a second bot ran with %s", env)
		}
		if out := second.errs.String(); !strings.Contains(out, "runs already") && !strings.Contains(out, "Another program uses the port") {
			t.Fatal(out)
		}
	}

	// In the background it waits instead, and takes over.
	waiting := w.start("WAGYUBOT_SERVICE=1")
	for end := time.Now().Add(20 * time.Second); !strings.Contains(waiting.errs.String(), "Waiting."); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("it does not wait:\n%s", waiting.errs)
		}
	}
	select {
	case err := <-waiting.ended:
		t.Fatalf("it did not wait: %v\n%s", err, waiting.errs)
	default:
	}
	if runtime.GOOS == "windows" { // has no signal that asks
		_ = first.cmd.Process.Kill()
		_ = first.end(t)
	} else {
		_ = first.cmd.Process.Signal(syscall.SIGTERM)
		if err := first.end(t); err != nil {
			t.Fatal(err)
		}
	}
	w.until("the second bot", func(*bot.State) bool { return true })
	// service stop asks it to end in good order.
	out := w.must(done, "service", "stop")
	if !strings.Contains(out, "orders are down") {
		t.Fatal(out)
	}
	if err := waiting.end(t); err != nil {
		t.Fatal(err)
	}
}

// A stop is done when the exchange says so, not when the bot was told.
func TestAStopWaitsForTheExchange(t *testing.T) {
	defer func(d time.Duration) { downIn = d }(downIn)
	downIn = 5 * time.Second
	w := newWorld(t)
	w.start()
	w.until("paper orders", trading)
	w.goLive()
	live := func(s *bot.State) bool { return s.Mode == bot.Live && trading(s) && w.orders() > 0 }
	w.until("live orders", live)
	w.x.SetStill(true) // nobody takes the orders that rest

	w.x.SetChaos(fakehl.Chaos{Break: 1})
	if out := w.must(failed, "stop"); !strings.Contains(out, "has not confirmed that the old ones are down") || w.orders() == 0 {
		t.Fatalf("%d orders\n%s", w.orders(), out)
	}
	if out := w.must(done, "status"); !strings.Contains(out, "has not confirmed yet which ones rest there") || !strings.Contains(out, "since") {
		t.Fatal(out)
	}
	if out := w.must(failed, "stop", "--sell", "--yes"); !strings.Contains(out, "cannot trade right now") {
		t.Fatal(out)
	}
	w.x.SetChaos(fakehl.Chaos{})
	downIn = 30 * time.Second // it tries again after a while only
	if out := w.must(done, "stop"); !strings.Contains(out, "The orders are down.") || w.orders() != 0 {
		t.Fatalf("%d orders\n%s", w.orders(), out)
	}

	w.must(done, "start", "--yes")
	w.until("live orders again", live)
	w.x.See(wallet, func(a *fakehl.Account) { clear(a.Agents) })
	if out := w.must(failed, "stop"); !strings.Contains(out, "does not accept the bot's key") || !strings.Contains(out, "cancel them yourself") || w.orders() == 0 {
		t.Fatalf("%d orders\n%s", w.orders(), out)
	}
}

// A stop does not end what an alarm sells. The bot must not say that all stays, nor that
// the exchange leaves the user's orders up.
func TestAStopWhileAnAlarmSells(t *testing.T) {
	w := newWorld(t)
	t.Cleanup(func() { w.command(false, "", "service", "stop") })
	p := w.start()
	w.until("paper orders", trading)
	w.goLive()
	w.until("live orders", func(s *bot.State) bool { return s.Mode == bot.Live && trading(s) })
	w.must(done, "service", "stop")
	_ = p.end(t)
	w.x.See(wallet, func(a *fakehl.Account) { a.HXMR = 0.8 }) // now, or it sells that before

	// The key ends in twelve hours, so the bot sells.
	db, err := store.Open(filepath.Join(w.dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	var mem map[string]json.RawMessage
	if _, err := db.Get("bot", &mem); err != nil {
		t.Fatal(err)
	}
	mem["keyEnds"], _ = json.Marshal(time.Now().Add(12 * time.Hour).UnixMilli())
	if err := errors.Join(db.Put("bot", mem), db.Close()); err != nil {
		t.Fatal(err)
	}
	w.x.SetStill(true) // nobody takes the offer
	w.start()
	w.until("the sale", func(s *bot.State) bool { return s.Phase == bot.Leaving && len(s.Orders) > 0 && s.Orders[0].Exit })
	if out := w.must(done, "stop"); !strings.Contains(out, "an alarm still makes the bot sell its HXMR") {
		t.Fatal(out)
	}
	out := strings.Join(strings.Fields(w.must(done, "status")), " ")
	if !strings.Contains(out, "Selling the HXMR.") || !strings.Contains(out, "unless an alarm makes it sell them") {
		t.Fatal(out)
	}
}

// Nobody offers the perp, so the short cannot be closed and the sale waits. The program must
// not say that the bot sells.
func TestASaleThatWaits(t *testing.T) {
	w := newWorld(t)
	t.Cleanup(func() { w.command(false, "", "service", "stop") })
	w.x.SetStill(true)
	w.x.See(wallet, func(a *fakehl.Account) { a.HXMR = 0.8 })
	w.start()
	w.until("paper orders", trading)
	w.goLive()
	w.until("the hedge", func(s *bot.State) bool { return s.Mode == bot.Live && s.Money.Perp < -0.7 })
	w.x.SetGone(core.XMR, core.Sell)
	w.until("no quotes", func(s *bot.State) bool { return s.Phase == bot.Paused && len(s.Orders) == 0 })
	if out := w.must(done, "stop", "--sell", "--yes"); !strings.Contains(out, "The sale of the HXMR waits: an order book has only one side.") {
		t.Fatal(out)
	}
}

// Before the bot has read its account it does not ask about an amount of zero.
func TestSellingWhatIsNotKnown(t *testing.T) {
	w := newWorld(t)
	t.Cleanup(func() { w.command(false, "", "service", "stop") })
	w.x.See(wallet, func(a *fakehl.Account) { a.HXMR = 0.8 })
	p := w.start()
	w.until("paper orders", trading)
	w.goLive()
	w.until("live orders", func(s *bot.State) bool { return s.Mode == bot.Live && trading(s) })
	if _, out := w.command(true, "n\n", "stop", "--sell"); !strings.Contains(out, " HXMR ($") {
		t.Fatal(out)
	}
	w.must(done, "service", "stop")
	_ = p.end(t)

	w.x.SetChaos(fakehl.Chaos{Break: 1})
	w.start()
	w.until("a bot that cannot read its account", func(s *bot.State) bool { return s.Mode == bot.Live && s.Market.Ready && !s.Money.Known })
	if _, out := w.command(true, "n\n", "stop", "--sell"); !strings.Contains(out, "The bot has not read the account yet. Sell all its HXMR") {
		t.Fatal(out)
	}
	w.x.SetChaos(fakehl.Chaos{})
}

// Once the user has ended the bot, no agent that looks at it may start it again, least
// of all with real money. After a crash one may.
func TestTheUserEndedTheBot(t *testing.T) {
	w := newWorld(t)
	c := &cli{dir: w.dir, port: w.port, out: io.Discard, errs: io.Discard}
	ctx := context.Background()
	t.Cleanup(func() { w.command(false, "", "service", "stop") })
	if out := w.must(done, "start"); !strings.Contains(out, "It runs now, with play money") {
		t.Fatal(out)
	}
	w.goLive()
	w.must(done, "service", "stop")
	if _, _, err := c.up(ctx, false); !errors.Is(err, mcp.ErrEnded) {
		t.Fatal(err)
	}
	if out := w.must(failed, "agent", "run"); !strings.Contains(out, "The user has ended WagyuBot") {
		t.Fatal(out)
	}
	w.must(done, "service", "stop") // it does not run, and stays down
	if _, _, err := c.up(ctx, false); !errors.Is(err, mcp.ErrEnded) {
		t.Fatal(err)
	}
	if pid, ok := service.Running(w.dir); ok {
		t.Fatal("the bot runs again as", pid)
	}

	if out := w.must(done, "start"); !strings.Contains(out, "It runs now, with real money") {
		t.Fatal(out)
	}
	pid, ok := service.Running(w.dir)
	p, err := os.FindProcess(pid)
	if !ok || err != nil || p.Kill() != nil {
		t.Fatal(pid, ok, err)
	}
	for end := time.Now().Add(10 * time.Second); ok && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		_, ok = service.Running(w.dir)
	}
	if _, s, err := c.up(ctx, false); err != nil || s.Mode != bot.Live {
		t.Fatal(err)
	}
}

// A bot that has read nothing yet must not say that it made and holds nothing.
func TestStatusOfAStart(t *testing.T) {
	var out bytes.Buffer
	c := &cli{out: &out, width: 200}
	s := &bot.State{Phase: bot.Starting, Headline: "Getting ready: no prices from Hyperliquid yet.", Mode: bot.Live, Time: time.Now().UnixMilli(), Unsure: true,
		Controls: engine.Controls{Budget: 1000, Risk: "steady", News: "guard"}, Money: bot.Money{Account: wallet, Budget: 250, Cap: 100}, Full: time.Now().Add(time.Hour).UnixMilli()}
	c.printState(s)
	if got := out.String(); strings.Contains(got, "1970") || strings.Contains(got, "1 Jan") || strings.Contains(got, "$0") || strings.Contains(got, "none") ||
		!strings.Contains(got, "not known") || !strings.Contains(got, "$1,000 ($250 until") || !strings.Contains(got, "has not confirmed") {
		t.Fatal(got)
	}
}

func TestCommands(t *testing.T) {
	w := newWorld(t)
	out := w.must(failed, "status")
	if !strings.Contains(out, "not running") {
		t.Fatal(out)
	}
	// "start" starts the program when it does not run: in a process of its own.
	w.must(done, "start")
	t.Cleanup(func() { w.command(false, "", "service", "stop") })
	w.until("orders", trading)

	for _, x := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"status"}, done, "paper money"},
		{[]string{"trades"}, done, ""},
		{[]string{"news"}, done, "Nothing that matters"},
		{[]string{"log", "-n", "5"}, done, "started"},
		{[]string{"agent"}, done, "no AI agent by itself"},
		{[]string{"agent", "claude"}, failed, "cannot find claude"},
		{[]string{"agent", "cursor"}, wrongUse, "one of: claude"},
		{[]string{"agent", "run"}, failed, "Choose the agent first"},
		{[]string{"set"}, wrongUse, "what to set"},
		{[]string{"set", "budget", "50"}, wrongUse, "from $100 to $25,000"},
		{[]string{"set", "risk", "wild"}, wrongUse, "calm, steady or bold"},
		{[]string{"set", "colour", "red"}, wrongUse, "no setting"},
		{[]string{"set", "calls", "maybe"}, wrongUse, "on or off"},
		{[]string{"trades", "-n", "0"}, wrongUse, "from 1 to 500"},
		{[]string{"trades", "now"}, wrongUse, "nothing to do"},
		{[]string{"nonsense"}, wrongUse, "no command"},
		{[]string{"status", "--nope"}, wrongUse, "nope"},
		{[]string{"live"}, needsYes, "person at a terminal"},
		{[]string{"paper"}, failed, "already"},
		{[]string{"clear"}, done, "No alarm"},
		{[]string{"set", "--help"}, done, "--yes"},
		{[]string{"help"}, done, "wagyubot uninstall"},
		{[]string{"licences"}, done, "golang.org/x/net"},
		{[]string{"version"}, done, "wagyubot dev"},
		// On paper nobody has to agree to anything.
		{[]string{"set", "budget", "$2,000", "risk", "calm"}, done, "$1,000 -> $2,000"},
		{[]string{"set", "budget", "2000"}, done, "already"},
		{[]string{"set", "calls", "on"}, done, "sold for USDC"},
		{[]string{"set", "news", "balanced"}, done, "Done."}, // calls stay on
		{[]string{"status"}, done, "calls on"},
		{[]string{"status"}, done, "0 of the 5 calls"},
		{[]string{"set", "calls", "off", "news", "guard"}, done, "on -> off"},
		{[]string{"stop"}, done, "orders are down"},
		{[]string{"start"}, done, "Started."},
	} {
		if out := w.must(x.code, x.args...); !strings.Contains(out, x.says) {
			t.Fatalf("wagyubot %v does not say %q:\n%s", x.args, x.says, out)
		}
	}
	for _, args := range [][]string{{"status", "--json"}, {"trades", "--json"}, {"news", "--json"}, {"log", "--json"}, {"agent", "--json"}, {"version", "--json"}} {
		if out := w.must(done, args...); !json.Valid([]byte(out)) {
			t.Fatalf("%v: %s", args, out)
		}
	}

	// wait keeps its place: what happens between two calls is shown by the next.
	if out := w.must(done, "wait", "--for", "1s"); !strings.Contains(out, "Nothing happened") {
		t.Fatal(out)
	}
	w.must(done, "set", "risk", "steady")
	w.must(done, "stop")
	if out := w.must(done, "wait", "--for", "30s"); !strings.Contains(out, "takes its orders down") {
		t.Fatal(out)
	}
	if out := w.must(done, "wait", "--for", "1s"); !strings.Contains(out, "Nothing happened") {
		t.Fatal(out)
	}
	w.must(done, "start")

	w.until("orders", trading)
	// The account holds some HXMR already. A stopped bot goes live stopped, and keeps
	// what it finds: a trading one would soon sell it.
	w.must(done, "stop")
	w.x.See(wallet, func(a *fakehl.Account) { a.HXMR = 0.5 })
	// Calls stay on through going live with another risk, and the facts name them.
	w.must(done, "set", "calls", "on")
	if out := w.goLive("calm"); !strings.Contains(out, "may ask you to sell") {
		t.Fatal(out)
	}
	s := w.until("the HXMR", func(s *bot.State) bool { return s.Mode == bot.Live && s.Money.HXMRUSD > 100 })
	if s.Controls.Budget != 600 || s.Controls.Risk != "calm" || !s.Controls.Calls {
		t.Fatalf("%+v", s.Controls)
	}
	w.must(done, "set", "calls", "off")
	w.must(done, "set", "risk", "steady", "--yes")
	if out := w.must(done, "status"); !strings.Contains(out, "REAL MONEY on 0x1111") || !strings.Contains(out, "the first day") {
		t.Fatal(out)
	}
	// The account is not left alone by accident.
	if out := w.must(needsYes, "uninstall"); !strings.Contains(out, "still holds") {
		t.Fatal(out)
	}
	w.must(failed, "paper")
	w.must(needsYes, "start")
	w.must(done, "start", "--yes")
	w.until("live orders", trading)

	// With real money, what allows more or sells needs a person's yes.
	for _, args := range [][]string{{"set", "risk", "bold"}, {"set", "budget", "700"}, {"set", "news", "off"}, {"set", "calls", "on"}, {"stop", "--sell"}} {
		w.must(needsYes, args...)
		if code, out := w.command(true, "n\n", args...); code != failed || !strings.Contains(out, "Nothing was changed") {
			t.Fatalf("%v: %d %s", args, code, out)
		}
	}
	if s := w.state(); s.Controls.Risk != "steady" || s.Controls.Budget != 600 {
		t.Fatalf("something changed: %+v", s.Controls)
	}
	w.must(done, "set", "risk", "calm") // less risk needs nobody
	w.must(done, "set", "risk", "steady", "--yes")
	if code, out := w.command(true, "yes\n", "set", "budget", "700"); code != done {
		t.Fatal(out)
	}
	w.must(done, "stop")
	w.must(needsYes, "start")
	w.must(done, "start", "--yes")

	w.must(done, "stop", "--sell", "--yes")
	w.until("an empty account", func(s *bot.State) bool { return s.Money.HXMRUSD < 10 && math.Abs(s.Money.Perp) < 1e-9 })
	w.must(done, "paper")

	// A bot that does not run cannot say what a live account holds.
	w.must(done, "start")
	w.goLive()
	w.must(done, "service", "stop")
	if n := w.orders(); n != 0 {
		t.Fatalf("%d orders left behind", n)
	}
	if out := w.must(needsYes, "uninstall"); !strings.Contains(out, "does not run") {
		t.Fatal(out)
	}
}

func TestAgentRun(t *testing.T) {
	w := newWorld(t)
	bin, name := t.TempDir(), "codex"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(withAgent, "1")
	w.must(done, "start")
	t.Cleanup(func() { w.command(false, "", "service", "stop") })
	w.must(done, "agent", "codex")
	asked, old := "", wakeAgent
	t.Cleanup(func() { wakeAgent = old })
	wakeAgent = func(_ context.Context, h harness.Harness, _, dir, reason string) error {
		asked = h.ID + " in " + dir + ": " + reason
		return nil
	}
	w.must(done, "agent", "run", "Look at", "the last hour.")
	if asked != "codex in "+w.dir+": Look at the last hour." {
		t.Fatal(asked)
	}
}

// A part that fails must still take the orders down, and count as a crash, so that
// the service starts the bot again.
func TestFailedPartIsACrash(t *testing.T) {
	w := newWorld(t)
	old := tune
	t.Cleanup(func() { tune = old })
	api := w.x.URL
	tune = func(o *bot.Options) {
		o.API, o.WS = api, "ws"+strings.TrimPrefix(api, "http")+"/ws"
		o.Feeds = func(context.Context, *bot.Bot, string) {}
	}
	quiet := readNews
	t.Cleanup(func() { readNews = quiet })
	readNews = func(ctx context.Context, _ news.Options) { <-ctx.Done() }
	var out bytes.Buffer
	c := &cli{dir: w.dir, port: w.port, out: &out, errs: &out}
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A listener that is closed already makes the web server fail at once.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var failure error
	err = c.trade(ctx, l, func(e error) { failure = e; cancel() })
	if failure == nil || !strings.Contains(failure.Error(), "web server") {
		t.Fatal(failure, err)
	}
}

func TestUninstall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mine")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{dbName, "token", "agent-mcp.json", "agent/opencode.json", "holiday.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// WAGYUBOT_DIR may point anywhere: only the bot's files go.
	if err := purgeData(dir); err == nil || !strings.Contains(err.Error(), "stays") {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 1 || left[0].Name() != "holiday.jpg" {
		t.Fatal(left)
	}
	if err := removeProgram(os.Args[0]); err == nil {
		t.Fatal("removed a program that is not the installed one")
	}
}

func TestLogKeepsTheReason(t *testing.T) {
	path := filepath.Join(t.TempDir(), logName)
	l, err := openLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if _, err := io.WriteString(l, strings.Repeat(strconv.Itoa(i), 39)+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	now, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".old")
	if len(now) > 100 || len(old) > 100 || !bytes.HasPrefix(now, []byte("8")) || !bytes.HasPrefix(old, []byte("6")) {
		t.Fatalf("%q %q", now, old)
	}
	names, _ := filepath.Glob(path + "*")
	if !slices.Equal(names, []string{path, path + ".old"}) {
		t.Fatal(names)
	}
}

func TestText(t *testing.T) {
	for x, want := range map[float64]string{0: "$0", 12.4: "$12.40", -3.1: "-$3.10", 100: "$100", 1234.4: "$1,234", 1234567: "$1,234,567", -0.001: "$0", -2000: "-$2,000"} {
		if got := usd(x); got != want {
			t.Errorf("usd(%v) = %q, want %q", x, got, want)
		}
	}
	for _, l := range wrap("the quick brown fox jumps over the lazy dog and runs for a long way", 20) {
		if len(l) > 20 {
			t.Errorf("too wide: %q", l)
		}
	}
	if got := sentence("cannot find it"); got != "Cannot find it." {
		t.Error(got)
	}
	if got := sentence("wagyubot: see /tmp/x"); got != "wagyubot: see /tmp/x." {
		t.Error(got)
	}
}

// The address that opens the dashboard holds a one-time code, which other users must
// not find in the list of processes.
func TestTheCodeIsNoArgument(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS can take the address on standard input")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"$*\" > " + bin + "/args\ncat > " + bin + "/input\n"
	for _, name := range []string{"open", "osascript"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":/bin:/usr/bin")
	address := "http://127.0.0.1:11193/#code=0123456789abcdef"
	if err := openBrowser(address); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(bin, "args"))
	input, _ := os.ReadFile(filepath.Join(bin, "input"))
	if strings.Contains(string(args), "0123456789abcdef") || string(input) != "open location \""+address+"\"\n" {
		t.Fatalf("arguments %q, input %q", args, input)
	}
}

// An account can hold more HXMR than the settings let the bot buy; then that is what
// the user can lose.
func TestWhatIsAtStake(t *testing.T) {
	for held, want := range map[float64]string{
		100: "It holds at most $250 of HXMR.",
		900: "It buys HXMR up to $250, but the account holds $900 now.",
	} {
		var out bytes.Buffer
		(&cli{out: &out, width: 200}).means(engine.Controls{Budget: 1000, Risk: "calm", News: "off"}, held)
		if !strings.Contains(out.String(), want) {
			t.Errorf("holding %v:\n%s", held, out.String())
		}
	}
}

// later gives the answer to a question only after something else has happened.
type later struct {
	first  func()
	answer *strings.Reader
}

func (l *later) Read(p []byte) (int, error) {
	if l.first != nil {
		l.first()
		l.first = nil
	}
	return l.answer.Read(p)
}

func TestSetLeavesOtherSettingsAlone(t *testing.T) {
	w := newWorld(t)
	w.start()
	w.until("paper orders", trading)
	w.goLive()
	w.until("live", func(s *bot.State) bool { return s.Mode == bot.Live })
	t.Cleanup(func() { w.command(false, "", "service", "stop") })
	// The news level changes elsewhere while the question about the budget stands.
	var out bytes.Buffer
	c := &cli{dir: w.dir, port: w.port, out: &out, errs: &out, term: true, width: 80,
		in: &later{first: func() { w.must(done, "set", "news", "fast") }, answer: strings.NewReader("y\n")}}
	if code := c.run(context.Background(), []string{"set", "budget", "700"}); code != done {
		t.Fatal(out.String())
	}
	if s := w.state(); s.Controls.Budget != 700 || s.Controls.News != "fast" {
		t.Fatalf("%+v", s.Controls)
	}
}

func TestStatusTellsHowRealOrdersFill(t *testing.T) {
	const line = "Real orders got 61% of the fills that the simulation expected (37 orders)."
	var out bytes.Buffer
	c := &cli{out: &out, width: 200}
	s := &bot.State{Phase: bot.Trading, Mode: bot.Live, Time: time.Now().UnixMilli()}
	if c.printState(s); strings.Contains(out.String(), "Real fills") {
		t.Fatal(out.String())
	}
	s.Real = line
	if c.printState(s); !strings.Contains(out.String(), "Real fills    "+line) {
		t.Fatal(out.String())
	}
}

// The terminal tells the reports of one event together.
func TestNewsTogether(t *testing.T) {
	w := newWorld(t)
	t.Setenv(withNews, "1")
	w.must(done, "start")
	t.Cleanup(func() { w.command(false, "", "service", "stop") })
	w.until("the hold", func(s *bot.State) bool { return len(s.Limits) == 1 })
	var out string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if out = w.must(done, "news"); strings.Contains(out, "theft") {
			break
		}
	}
	for _, want := range []string{
		"critical  Exchange, Paper\n  Withdrawals of HXMR are stuck\n  Hyperliquid stands still, says Paper (Paper, press, ",
		". Took its orders down for up to 60 minutes.\n",
		"critical  Paper, press\n  A theft that only Paper reports\n",
		"  Bot: Waits for a second publisher.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}
