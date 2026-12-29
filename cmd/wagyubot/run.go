package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/fluffypony/wagyubot/internal/api"
	"github.com/fluffypony/wagyubot/internal/awake"
	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/harness"
	"github.com/fluffypony/wagyubot/internal/news"
	"github.com/fluffypony/wagyubot/internal/notify"
	"github.com/fluffypony/wagyubot/internal/release"
	"github.com/fluffypony/wagyubot/internal/service"
	"github.com/fluffypony/wagyubot/internal/web"
)

// What a test replaces, so that it reaches no real exchange, news site or desktop.
var (
	tune       = func(*bot.Options) {}
	readNews   = news.Run
	showAlert  = notify.Show
	keepAwake  = awake.Keep
	watchSleep = awake.Watch
	fullyAwake = awake.Full
	wakeAgent  = harness.Wake
)

func (c *cli) runCmd(*flag.FlagSet) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		return c.daemon(ctx)
	}
}

// daemon is the bot. Whatever ends it, it takes its live orders down first and writes
// down why it ended.
func (c *cli) daemon(parent context.Context) error {
	background := os.Getenv(service.ServiceEnv) == "1"
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	// Signals first: from here on none of them may end the program at once. Closing a
	// terminal sends a hangup, and so does Windows when a console closes. A broken
	// pipe to whoever read our output must not end a program that has orders out.
	signals := make(chan os.Signal, 8)
	asked := []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT}
	if !signal.Ignored(syscall.SIGHUP) { // nohup asks us to stay
		asked = append(asked, syscall.SIGHUP)
	}
	signal.Notify(signals, asked...)
	defer signal.Stop(signals)
	broken := make(chan os.Signal, 1)
	signal.Notify(broken, syscall.SIGPIPE)
	defer signal.Stop(broken)

	var why string
	var mu sync.Mutex
	because := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		if why == "" {
			why = s
			slog.Info("ending", "because", s)
			cancel()
		}
	}
	// Windows cannot send a signal to a background process; it sets an event.
	halted := service.Stops(ctx, c.dir)
	go func() {
		for {
			select {
			case s := <-signals:
				if s == os.Interrupt && !background {
					c.ended(true) // somebody pressed Ctrl+C
				}
				because("received the signal " + s.String())
			case <-halted:
				because("asked to stop")
				halted = nil
			case <-ctx.Done():
				return
			}
		}
	}()

	if err := service.MakeDir(c.dir); err != nil {
		return err
	}

	// One bot for a directory, and one for a port.
	unlock, l, err := c.claim(ctx, background)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer unlock()
	defer l.Close()
	if ctx.Err() == nil {
		c.ended(false)
	}

	// Only now is the log ours.
	log, err := openLog(filepath.Join(c.dir, logName), logLimit)
	if err != nil {
		return err
	}
	defer log.Close()
	var to io.Writer = log
	if !background {
		to = io.MultiWriter(log, lossy{c.errs})
	}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(to, nil)))
	defer slog.SetDefault(previous)

	// A part that fails ends the whole program in the same good order, and then counts
	// as a crash, so that the program is started again.
	var broke error
	err = c.trade(ctx, l, func(failure error) {
		mu.Lock()
		broke = failure
		mu.Unlock()
		because(failure.Error())
	})
	mu.Lock()
	reason := why
	if broke != nil {
		err = broke
	}
	mu.Unlock()
	if err != nil && !(errors.Is(err, context.Canceled) && reason != "") {
		slog.Error("WagyuBot ended with an error", "err", err)
		return err
	}
	slog.Info("WagyuBot ended", "because", reason)
	return nil
}

// claim takes the lock of the directory and the port. A bot in the background waits
// for them, so that it takes over when the other one ends; a person is told at once.
func (c *cli) claim(ctx context.Context, background bool) (unlock func(), l net.Listener, err error) {
	address := "127.0.0.1:" + strconv.Itoa(c.port)
	for told := false; ; {
		if unlock, err = service.Lock(c.dir); err == nil {
			if l, err = net.Listen("tcp", address); err == nil {
				return unlock, l, nil
			}
			unlock()
			err = fmt.Errorf("cannot listen on %s: %w. Another program uses the port; end it, or set WAGYUBOT_PORT", address, err)
		} else if errors.Is(err, service.ErrLocked) {
			err = fmt.Errorf("WagyuBot runs already for %s. To see it, run: wagyubot status", c.dir)
		}
		if !background {
			return nil, nil, err
		}
		if !told {
			fmt.Fprintln(c.errs, time.Now().Format(time.RFC3339), sentence(err.Error()), "Waiting.")
			told = true
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(retry):
		}
	}
}

var retry = 5 * time.Second // tests change it

// trade runs the bot with everything around it until the context ends.
func (c *cli) trade(ctx context.Context, l net.Listener, fail func(error)) error {
	exe, err := program()
	if err != nil {
		return err
	}
	release.Tidy(exe)

	// A message on the desktop must get out, also the one about orders that could not
	// be taken down, which comes just before the end.
	var alerts sync.WaitGroup
	opt := bot.Options{Version: version, Dir: c.dir,
		Harnesses: wakers,
		Wake:      func(ctx context.Context, id, reason string) error { return c.wake(ctx, id, exe, reason) },
		Full:      fullyAwake,
		Alert: func(text string) {
			alerts.Add(1)
			defer alerts.Done()
			slog.Warn(text)
			if err := showAlert("WagyuBot", text); err != nil {
				slog.Debug("no message on the desktop", "err", err)
			}
		},
		Newest: func(ctx context.Context) (string, error) { return release.Newest(ctx, version) },
	}
	tune(&opt)
	b, err := bot.New(opt)
	if err != nil {
		return err
	}
	server, err := api.New(b, c.dir, c.port, web.Site())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	var around sync.WaitGroup
	defer func() {
		cancel()
		around.Wait()
		// The goroutine of the last message may not have begun yet.
		time.Sleep(100 * time.Millisecond)
		waitFor(&alerts, 10*time.Second)
	}()
	around.Go(func() {
		if err := server.Serve(ctx, l); err != nil {
			fail(fmt.Errorf("the local web server ended: %w", err))
		}
	})
	around.Go(func() {
		readNews(ctx, news.Options{Version: version, Level: func() string { return b.State().Controls.News }, Known: b.Store().Known, Out: b.React, Silent: b.Silent})
	})
	around.Go(func() { stayAwake(ctx, b) })
	around.Go(func() { beforeSleep(ctx, b) })
	slog.Info("WagyuBot started", "version", version, "page", "http://127.0.0.1:"+strconv.Itoa(c.port))
	if term.IsTerminal(int(os.Stderr.Fd())) {
		fmt.Fprintln(c.errs, "To open the dashboard, run wagyubot in another terminal. Ctrl+C takes the orders down and ends.")
	}
	return b.Run(ctx)
}

// waitFor waits for a group, but not for ever.
func waitFor(g *sync.WaitGroup, long time.Duration) {
	all := make(chan struct{})
	go func() { g.Wait(); close(all) }()
	select {
	case <-all:
	case <-time.After(long):
	}
}

// stayAwake holds the computer awake while real money is in the market.
func stayAwake(ctx context.Context, b *bot.Bot) {
	changed, stop := b.Watch()
	defer stop()
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	for failed := false; ; {
		switch live := b.State().Mode == bot.Live; {
		case live && release == nil && !failed:
			r, err := keepAwake()
			if err != nil {
				slog.Warn("cannot keep the computer awake; set it to never sleep while the bot is live", "err", err)
				failed = true
				b.CannotStayAwake(true)
				break
			}
			release = r
		case !live:
			if release != nil {
				release()
				release = nil
			}
			failed = false
			b.CannotStayAwake(false)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// beforeSleep takes the orders down whenever the computer is about to sleep, on paper
// too, so that paper and real money stay comparable.
func beforeSleep(ctx context.Context, b *bot.Bot) {
	stop, err := watchSleep(b.Sleep, b.Woke, b.CannotHearSleep)
	if err != nil {
		b.CannotHearSleep(true)
		slog.Warn("cannot tell when the computer is about to sleep, so the orders stay where they are then", "err", err)
		return
	}
	<-ctx.Done()
	stop()
}

// wake starts one run of an agent without a person, and returns when it is over.
func (c *cli) wake(ctx context.Context, id, exe, reason string) error {
	found := harness.Found()
	i := slices.IndexFunc(found, func(h harness.Harness) bool { return h.ID == id && h.Wakes })
	if i < 0 {
		return fmt.Errorf("%s is not on this computer any more", id)
	}
	return wakeAgent(ctx, found[i], exe, c.dir, reason)
}

// wakers are the agents on this computer that the bot can start by itself.
func wakers() []bot.Harness {
	out := []bot.Harness{}
	for _, h := range harness.Found() {
		if h.Wakes {
			out = append(out, bot.Harness{ID: h.ID, Name: h.Name})
		}
	}
	return out
}

// program is the path of this program.
func program() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if to, err := filepath.EvalSymlinks(exe); err == nil {
		exe = to
	}
	return exe, nil
}

// keep is the hidden command behind the Run key on Windows: it runs the bot and
// starts it again after a crash. With --detach it starts itself without a window.
func (c *cli) keep(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("keep", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("dir", c.dir, "")
	port := f.String("port", "", "")
	apart := f.Bool("detach", false, "")
	if err := f.Parse(args); err != nil {
		return usage(err.Error())
	}
	if *port != "" {
		if err := os.Setenv("WAGYUBOT_PORT", *port); err != nil {
			return err
		}
	}
	exe, err := program()
	if err != nil {
		return err
	}
	if err := service.MakeDir(*dir); err != nil {
		return err
	}
	if *apart {
		return service.DetachKeep(exe, *dir)
	}
	return service.Keep(ctx, exe, *dir)
}
