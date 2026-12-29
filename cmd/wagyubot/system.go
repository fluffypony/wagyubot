package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/client"
	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/drain"
	"github.com/fluffypony/wagyubot/internal/harness"
	"github.com/fluffypony/wagyubot/internal/mcp"
	"github.com/fluffypony/wagyubot/internal/release"
	"github.com/fluffypony/wagyubot/internal/service"
	"github.com/fluffypony/wagyubot/internal/skill"
	"github.com/fluffypony/wagyubot/internal/store"
)

// startIn is how long a bot gets to answer after its start.
var startIn = 30 * time.Second

// endedName is a file in the bot's folder. It is there while the bot does not run
// because the user ended it.
const endedName = "ended"

// ended remembers that the user has ended the bot, or that it runs again.
func (c *cli) ended(yes bool) {
	file := filepath.Join(c.dir, endedName)
	if yes {
		_ = os.WriteFile(file, nil, 0o600)
	} else {
		_ = os.Remove(file)
	}
}

// up returns a client, and starts the bot first if it does not run. What the user has
// ended comes back only when the user asks for it, not because an agent looks at it.
// up prints nothing: the MCP server calls it.
func (c *cli) up(ctx context.Context, user bool) (*client.Client, *bot.State, error) {
	cl, s, err := c.connect(ctx)
	if err == nil {
		return cl, s, nil
	}
	if _, ok := service.Running(c.dir); !ok {
		if !errors.Is(err, client.ErrNotRunning) {
			return nil, nil, err
		}
		if _, err := os.Stat(filepath.Join(c.dir, endedName)); err == nil && !user {
			return nil, nil, mcp.ErrEnded
		}
		if err := c.launch(); err != nil {
			return nil, nil, fmt.Errorf("cannot start WagyuBot: %w", err)
		}
	}
	return c.answering(ctx)
}

// upForUser does that for somebody at a terminal, who has to know that the bot was
// down and that it trades again.
func (c *cli) upForUser(ctx context.Context) (*client.Client, *bot.State, error) {
	_, was := service.Running(c.dir)
	cl, s, err := c.up(ctx, true)
	if err == nil && !was {
		money := "play money"
		if s.Mode == bot.Live {
			money = "real money"
		}
		c.say("WagyuBot was not running. It runs now, with %s.", money)
	}
	return cl, s, err
}

// launch starts the bot in the background: the service if it is for this folder, else
// a process of its own.
func (c *cli) launch() error {
	// A service that does not start, as over SSH on a Mac where nobody is logged in,
	// must not leave the bot down. When it does start, it waits for this one to end.
	if service.Serves(c.dir) && service.Start() == nil {
		return nil
	}
	exe, err := program()
	if err != nil {
		return err
	}
	return service.Detach(exe, c.dir)
}

// answering waits until the bot answers.
func (c *cli) answering(ctx context.Context) (cl *client.Client, s *bot.State, err error) {
	for end := time.Now().Add(startIn); ; {
		if cl, s, err = c.connect(ctx); err == nil {
			return cl, s, nil
		}
		if time.Now().After(end) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	text := fmt.Sprintf("WagyuBot did not answer on port %d within %s: %v", c.port, ago(startIn), err)
	for _, name := range []string{service.ErrFile, logName} {
		if l := lastLines(filepath.Join(c.dir, name), 3); l != "" {
			text += fmt.Sprintf("\nThe end of %s:\n%s", filepath.Join(c.dir, name), l)
		}
	}
	return nil, nil, errors.New(text + "\n")
}

func lastLines(path string, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > 4096 {
		_, _ = f.Seek(-4096, 2)
	}
	b := make([]byte, 4096)
	got, _ := f.Read(b)
	l := strings.Split(strings.TrimSpace(string(b[:got])), "\n")
	return strings.Join(l[max(len(l)-n, 0):], "\n")
}

// openBrowser shows an address to the person. Tests replace it.
//
// The address carries a one-time code, and other users of the computer can read the
// arguments of a program. So on macOS it goes to osascript on its standard input,
// and reaches the browser as an event. On Linux it cannot be kept out of the
// browser's arguments, so there the bot serves only our own user. On Windows a
// normal user cannot read the arguments of another user's program.
var openBrowser = func(url string) error {
	cmd := exec.Command("xdg-open", url)
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("osascript")
		cmd.Stdin = strings.NewReader("open location " + strconv.Quote(url) + "\n")
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	}
	return cmd.Run()
}

// display says whether a browser that we start would be in front of the person.
func display() bool {
	if os.Getenv("SSH_CONNECTION") != "" {
		return false
	}
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows" || os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func (c *cli) openCmd(*flag.FlagSet) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		cl, _, err := c.upForUser(ctx)
		if err != nil {
			return err
		}
		ctx, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		url, err := cl.Login(ctx)
		if err != nil {
			return err
		}
		if display() && openBrowser(url) == nil {
			c.line("Opened the dashboard in your browser. If you do not see it, open this address within a minute:")
			c.line(url)
			return nil
		}
		c.line("Open this address in a browser on this computer within a minute:")
		c.line(url)
		if os.Getenv("SSH_CONNECTION") != "" {
			c.line()
			c.line("From your own computer, forward the port first, then open the address there:")
			c.line(fmt.Sprintf("  ssh -L %d:127.0.0.1:%d <this computer>", c.port, c.port))
		}
		return nil
	}
}

func (c *cli) mcpCmd(*flag.FlagSet) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		// Standard output belongs to the protocol.
		return mcp.Serve(ctx, mcp.Options{Version: version, Dir: c.dir, Port: c.port, Start: func(ctx context.Context) error {
			_, _, err := c.up(ctx, false)
			return err
		}})
	}
}

// halt stops the bot of this folder, service or not. err means that it could not be
// stopped. left means that it has ended, and says why its orders may still be out.
func (c *cli) halt(ctx context.Context) (left, err error) {
	// The newest entry before the stop. Its number, not the time: the journal is on
	// the exchange's clock.
	last, unread := c.journal(ctx, 0, store.Info, 1)
	if service.Serves(c.dir) {
		if err := service.Stop(); err != nil {
			return nil, err
		}
	}
	if err := service.Halt(c.dir); err != nil {
		return nil, err
	}
	var after int64
	if len(last) > 0 {
		after = last[0].ID
	}
	var urgent []store.Entry
	if unread == nil {
		urgent, unread = c.journal(ctx, after, store.Urgent, 1)
	}
	switch {
	case unread != nil:
		return fmt.Errorf("the journal cannot be read, so it is unknown whether the orders are down: %w", unread), nil
	case len(urgent) > 0:
		return errors.New(core.Plain(urgent[0].Text, 600)), nil
	}
	return nil, nil
}

// end stops the bot because the user wants it gone, so that no agent starts it again.
func (c *cli) end(ctx context.Context) (left, err error) {
	c.ended(true) // before it ends, or an agent that looks now would start it again
	left, err = c.halt(ctx)
	if _, still := service.Running(c.dir); still {
		c.ended(false)
	}
	return left, err
}

// haltToStart stops a bot that is started again right after. The new start takes
// down what could not be taken down, so that is only said and nothing ends here.
func (c *cli) haltToStart(ctx context.Context) error {
	left, err := c.halt(ctx)
	if left != nil {
		c.say("%s", c.warn(sentence(left.Error())))
	}
	return err
}

// journal reads the newest entries after a number, also when the bot does not run.
func (c *cli) journal(ctx context.Context, after int64, least store.Level, n int) ([]store.Entry, error) {
	db := filepath.Join(c.dir, dbName)
	if _, err := os.Stat(db); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	s, err := store.Open(db)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	// Ctrl+C must not turn a stop into one that nobody can check.
	return s.Journal(context.WithoutCancel(ctx), after, least, n)
}

const dbName = "wagyubot.db"

func (c *cli) serviceCmd(*flag.FlagSet) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if len(args) != 1 || !slices.Contains([]string{"start", "stop", "restart", "status"}, args[0]) {
			return usage("say start, stop, restart or status")
		}
		what := args[0]
		if what == "stop" {
			_, was := service.Running(c.dir)
			left, err := c.end(ctx)
			if err := errors.Join(err, left); err != nil {
				return err
			}
			if !was {
				c.say("WagyuBot was not running.")
				return nil
			}
			c.say("WagyuBot has ended and its orders are down. To start it again, run: wagyubot service start")
			if service.Serves(c.dir) {
				c.say("It also starts again when you log in. To stop that, run: wagyubot uninstall")
			}
			return nil
		}
		if what == "restart" {
			if err := c.haltToStart(ctx); err != nil {
				return err
			}
		}
		if what == "status" {
			pid, running := service.Running(c.dir)
			if running {
				c.row("Bot", fmt.Sprintf("runs as process %d, on http://127.0.0.1:%d", pid, c.port))
			} else {
				c.row("Bot", "does not run")
			}
			switch ok, kind := service.Installed(); {
			case service.Serves(c.dir):
				c.row("Service", kind)
				if a := service.Advice(); a != "" {
					c.row("", a)
				}
			case ok:
				c.row("Service", kind+", for another folder: "+service.Dir())
			case c.choices().NoService:
				c.row("Service", "none, as you chose. To install it, run: wagyubot setup --no-service=false")
			default:
				c.row("Service", "none. To install it, run: wagyubot setup")
			}
			c.row("Data", c.dir)
			if !running {
				return quiet
			}
			return nil
		}
		if _, ok := service.Running(c.dir); !ok {
			if err := c.launch(); err != nil {
				return err
			}
		}
		if _, _, err := c.answering(ctx); err != nil {
			return err
		}
		c.say("WagyuBot runs. To open the dashboard, run: wagyubot")
		return nil
	}
}

// choices are what the user asked of setup, so that an upgrade does not undo them.
type choices struct {
	NoAgents  bool `json:"noAgents,omitempty"`
	NoService bool `json:"noService,omitempty"`
}

const choicesName = "setup.json"

func (c *cli) choices() (x choices) {
	b, err := os.ReadFile(filepath.Join(c.dir, choicesName))
	if err == nil {
		_ = json.Unmarshal(b, &x) // a damaged file means the defaults
	}
	return x
}

func (c *cli) setupCmd(f *flag.FlagSet) func(context.Context, []string) error {
	noAgents, noService := f.Bool("no-agents", false, ""), f.Bool("no-service", false, "")
	return func(ctx context.Context, args []string) (err error) {
		if err := none(args); err != nil {
			return err
		}
		x := c.choices()
		// What was registered is taken out when the user says so, not on every later
		// run: they may have added the bot to an agent themselves since.
		disconnect := false
		f.Visit(func(set *flag.Flag) {
			switch set.Name {
			case "no-agents":
				x.NoAgents, disconnect = *noAgents, *noAgents
			case "no-service":
				x.NoService = *noService
			}
		})
		// There is one service for each user, and setup never takes it from another folder.
		if other := service.Dir(); !x.NoService && other != "" && !service.Serves(c.dir) {
			return fmt.Errorf("the background service runs the bot in %s, so nothing was changed. To set up that bot, run this with WAGYUBOT_DIR=%s. "+
				"To give the service to %s instead, first run wagyubot setup --no-service and then wagyubot service stop with WAGYUBOT_DIR=%s. "+
				"The bot in %s then no longer runs", other, other, c.dir, other, other)
		}
		// Nor does a shell without WAGYUBOT_PORT move the bot to another port.
		if p := service.Port(); p != "" && os.Getenv("WAGYUBOT_PORT") == "" && service.Serves(c.dir) {
			if c.port, err = strconv.Atoi(p); err != nil {
				return fmt.Errorf("the background service has a port that is none: %q", p)
			}
			if err := os.Setenv("WAGYUBOT_PORT", p); err != nil {
				return err
			}
		}
		exe, err := program()
		if err != nil {
			return err
		}
		if err := service.MakeDir(c.dir); err != nil {
			return err
		}
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(c.dir, choicesName), b, 0o600); err != nil {
			return err
		}

		c.say("Setting up WagyuBot %s.", version)
		c.line()
		// This needs no bot, so a bot that does not start cannot keep it from being done.
		if disconnect {
			c.disconnectAgents(ctx)
		}
		installed, err := c.setupService(ctx, exe, x.NoService)
		if err != nil {
			return err
		}
		_, s, err := c.answering(ctx)
		if err != nil {
			return err
		}
		c.row("Data", c.dir)

		var names []string
		switch {
		case disconnect:
			if s.Agent.Wakes != "" {
				c.say("%s", c.warn("The bot is still set to start "+s.Agent.Wakes+" by itself, which needs the skill. To end that, run: wagyubot agent off"))
			}
		case x.NoAgents:
			c.row("Agents", "left as they are (--no-agents)")
		default:
			names = c.connectAgents(ctx, exe)
		}

		c.line()
		c.line(c.bold("Next"))
		agent := "To use an AI agent with it, install Claude Code or Codex, then run: wagyubot setup"
		switch {
		case len(names) > 0:
			agent = "Start a new session in " + names[0] + " and ask: how is my WagyuBot doing?"
		case x.NoAgents:
			agent = "To connect your AI agent later, run: wagyubot setup --no-agents=false"
		}
		c.numbered("Run wagyubot to open the dashboard. The bot trades with play money until you decide otherwise.",
			agent, "Watch it for some days before you think about real money.")
		if !installed {
			c.line()
			c.say("%s", c.warn("The bot does not start by itself after a restart of this computer. Then run: wagyubot service start"))
		}
		return nil
	}
}

// setupService makes the bot run, as a service where that works, and says so.
func (c *cli) setupService(ctx context.Context, exe string, without bool) (installed bool, err error) {
	if err := c.portTaken(ctx); err != nil {
		return false, err
	}
	_, running := service.Running(c.dir)
	said := false
	switch {
	case !without:
		// A bot that somebody started by hand would keep the service waiting.
		if running {
			if err := c.haltToStart(ctx); err != nil {
				return false, err
			}
		}
		switch err := service.Install(exe, c.dir); {
		case err == nil:
			_, kind := service.Installed()
			c.row("Bot", "runs in the background, as "+kind)
			if a := service.Advice(); a != "" {
				c.row("", c.warn(a))
			}
			return true, nil
		case errors.Is(err, service.ErrNoManager):
			c.row("Bot", "runs as a background process: "+err.Error())
		default:
			c.row("Bot", c.warn("The service could not be installed: "+err.Error()))
		}
		said = true
		_, running = service.Running(c.dir)
	case service.Serves(c.dir):
		if err := c.haltToStart(ctx); err != nil {
			return false, err
		}
		if err := service.Remove(); err != nil {
			// The bot must not stay down over this.
			return false, errors.Join(fmt.Errorf("the service could not be removed: %w", err), c.launch())
		}
		c.row("Service", "removed. To have it again, run: wagyubot setup --no-service=false")
		running = false
	}
	// Without a service of ours: restart what is old, and start what is missing.
	if running {
		if _, s, err := c.connect(ctx); err == nil && s.Version == version {
			if !said {
				c.row("Bot", "runs already")
			}
			// Where the install failed, nothing starts the bot after a restart.
			return !said && service.Serves(c.dir), nil
		}
		if err := c.haltToStart(ctx); err != nil {
			return false, err
		}
	}
	if err := c.launch(); err != nil {
		return false, err
	}
	if without {
		c.row("Bot", "runs as a background process (--no-service)")
	}
	return !said && service.Serves(c.dir), nil
}

// portTaken refuses a port that the bot cannot get. It would wait for it for ever,
// and by then the service would be its own and not that of the bot which has the port.
func (c *cli) portTaken(ctx context.Context) error {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(c.port))
	if err == nil {
		return l.Close()
	}
	if _, ok := service.Running(c.dir); ok {
		// The port is this bot's own, unless the one there refuses our token.
		cl, err := client.Person(c.dir, c.port)
		if err != nil {
			return nil
		}
		ctx, stop := context.WithTimeout(ctx, answerIn)
		defer stop()
		var refused *client.Refused
		if _, err := cl.State(ctx); !errors.As(err, &refused) {
			return nil
		}
	}
	return fmt.Errorf("another program uses port %d, so the bot was not set up. If it is the WagyuBot of another folder, "+
		"run wagyubot service stop with that folder in WAGYUBOT_DIR. Or set WAGYUBOT_PORT to a free port for every command. "+
		"Then run wagyubot setup again", c.port)
}

// connectAgents gives every agent on this computer the bot's tools and the skill.
func (c *cli) connectAgents(ctx context.Context, exe string) (names []string) {
	found := harness.Found()
	label := "Agents"
	for _, h := range found {
		did, err := harness.Connect(ctx, h, exe)
		switch {
		case err != nil:
			did = c.warn("not connected: " + core.Plain(err.Error(), 300))
		default:
			names = append(names, h.Name)
			if did == "" {
				did = "connected"
			}
		}
		c.row(label, h.Name+": "+did)
		label = ""
	}
	if len(found) == 0 {
		c.row("Agents", "none found on this computer")
	}
	home, err := os.UserHomeDir()
	if err == nil {
		var files []string
		files, err = skill.Install(home)
		for i, file := range files {
			label := ""
			if i == 0 {
				label = "Skill"
			}
			c.row(label, file)
		}
	}
	if err != nil {
		c.row("Skill", c.warn("not installed: "+err.Error()))
	}
	return names
}

// disconnectAgents takes the bot out of the agents where it is registered, and the
// skill with it.
func (c *cli) disconnectAgents(ctx context.Context) {
	label := "Agents"
	for _, h := range harness.Found() {
		registered, unread := harness.Registered(h)
		if !registered && unread == nil {
			continue
		}
		did := "removed"
		if err := harness.Disconnect(ctx, h); err != nil {
			did = c.warn("not removed: " + core.Plain(err.Error(), 300))
		} else if unread != nil {
			continue // its settings never named the bot
		}
		c.row(label, h.Name+": "+did)
		label = ""
	}
	if label != "" {
		c.row(label, "none has the bot (--no-agents)")
	}
	home, err := os.UserHomeDir()
	if err == nil {
		// Every install writes this copy.
		file := filepath.Join(home, ".agents", "skills", skill.Name, "SKILL.md")
		_, before := os.Stat(file)
		if err = skill.Remove(home); err == nil && before == nil {
			if _, after := os.Stat(file); errors.Is(after, fs.ErrNotExist) {
				c.row("Skill", "removed")
			}
		}
	}
	if err != nil {
		c.row("Skill", c.warn("not removed: "+err.Error()))
	}
}

func (c *cli) upgradeCmd(*flag.FlagSet) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		exe, err := program()
		if err != nil {
			return err
		}
		if !release.Valid(version) {
			return errors.New("this program was built from source, so it has no releases to upgrade from")
		}
		v, err := release.Upgrade(ctx, exe)
		if errors.Is(err, release.ErrNewest) {
			c.say("You have the newest version, %s.", version)
			return nil
		}
		if err != nil {
			return err
		}
		c.say("Installed version %s. Restarting the bot.", v)
		return c.setUpAgain(exe, v)
	}
}

// setUpAgain lets the new program set itself up, which it knows best, and shows what
// it says. setup remembers what the user chose. The folder and the port are those of
// the service, whatever this shell has.
func (c *cli) setUpAgain(exe, v string) error {
	// No context: Ctrl+C reaches setup by itself, and killing it between the stop and
	// the start would leave the bot down.
	cmd := exec.Command(exe, "setup")
	if dir := service.Dir(); dir != "" {
		cmd.Env = append(os.Environ(), "WAGYUBOT_DIR="+dir, "WAGYUBOT_PORT="+service.Port())
	}
	cmd.Stdout, cmd.Stderr = c.out, c.errs
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("version %s is installed, but its setup failed: %w. Run: wagyubot setup", v, err)
	}
	c.say("WagyuBot %s runs.", v)
	return nil
}

// held says why it may be wrong to leave a live account alone, or "", and whether an
// order at Wagyu still goes on or needs the user.
func (c *cli) held(ctx context.Context) (account string, order bool) {
	ordered := func(d *drain.Summary) bool { return d != nil && (d.Open || d.Needs) }
	if _, ok := service.Running(c.dir); ok {
		_, s, err := c.connect(ctx)
		switch {
		case err != nil:
			return "the bot does not answer, so it is unknown what the account holds", false
		case s.Mode != bot.Live:
		case s.Phase == bot.Starting || s.Phase == bot.Blind:
			account = "the bot is not sure what the real account holds right now"
		case s.Money.HXMRUSD > core.MinOrderUSD || s.Money.Perp*s.Market.XMR > core.MinOrderUSD || -s.Money.Perp*s.Market.XMR > core.MinOrderUSD:
			account = fmt.Sprintf("the real account still holds HXMR (%s) and its hedge", usd(s.Money.HXMRUSD))
		}
		return account, ordered(s.Drain)
	}
	db := filepath.Join(c.dir, dbName)
	if _, err := os.Stat(db); errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	var memory struct{ Mode string }
	var orders *drain.Service
	s, err := store.Open(db)
	if err == nil {
		defer s.Close()
		if _, err = s.Get("bot", &memory); err == nil {
			orders, err = drain.New(drain.Options{Store: s, Now: func() int64 { return time.Now().UnixMilli() }})
		}
	}
	if err != nil {
		return "the bot's data cannot be read, so it is unknown whether it trades with real money", false
	}
	if memory.Mode == bot.Live {
		account = "the bot is live but does not run, so it is unknown what the account holds"
	}
	return account, ordered(orders.Summary())
}

func (c *cli) uninstallCmd(f *flag.FlagSet) func(context.Context, []string) error {
	purge, sure := f.Bool("purge", false, ""), f.Bool("yes", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		if other := service.Dir(); other != "" && !service.Serves(c.dir) {
			return fmt.Errorf("the background service runs the bot in %s. Run this with WAGYUBOT_DIR=%s", other, other)
		}
		if account, order := c.held(ctx); !*sure && (account != "" || order) {
			var why []string
			if account != "" {
				why = append(why, sentence(account)+" Run wagyubot stop --sell and wait until it has sold, or look after the account yourself at Hyperliquid.")
			}
			if order {
				why = append(why, "An order at Wagyu has not ended, and only this bot follows it. Wait until the dashboard says how it ended.")
			}
			return ask(strings.Join(why, " ") + " To uninstall all the same, add --yes")
		}
		if *purge {
			if err := c.agree(ctx, *sure, "Delete "+c.dir+" with the journal, the trades, the bot's key and the record of the orders at Wagyu?", "--purge deletes all data"); err != nil {
				return err
			}
		}
		exe, err := program()
		if err != nil {
			return err
		}
		out, err := c.end(ctx)
		if err != nil {
			c.say("%s", c.warn(sentence(err.Error())))
			if _, ok := service.Running(c.dir); ok {
				return errors.New("the bot still runs, so nothing was removed")
			}
		}
		if out != nil {
			// Once the program is gone, nothing takes the orders down.
			if !*sure {
				return ask(sentence(out.Error()) + " Nothing was removed. Uninstall again when the orders are down. " +
					"Or add --yes to uninstall and look after the account yourself at Hyperliquid")
			}
			c.say("%s", c.warn(sentence(out.Error())))
		}
		if err := service.Remove(); err != nil {
			return fmt.Errorf("the service could not be removed, so nothing was: %w. The bot is stopped; to start it, run: wagyubot service start", err)
		}
		var left []string
		for _, h := range harness.Found() {
			if err := harness.Disconnect(ctx, h); err != nil {
				left = append(left, h.Name+": "+core.Plain(err.Error(), 300))
			}
		}
		home, err := os.UserHomeDir()
		if err == nil {
			err = skill.Remove(home)
		}
		if err != nil {
			left = append(left, "the skill: "+err.Error())
		}
		if *purge {
			if err := purgeData(c.dir); err != nil {
				left = append(left, err.Error())
			}
		}
		if err := removeProgram(exe); err != nil {
			left = append(left, "the program: "+err.Error())
		}
		c.say("WagyuBot is removed: the service, its entries in your AI agents, the skill and the program.")
		if !*purge {
			c.say("Your data is still in %s.", c.dir)
		}
		for _, l := range left {
			c.say("%s", c.warn("Not removed: "+l))
		}
		if len(left) > 0 {
			return quiet
		}
		return nil
	}
}

// purgeData deletes the bot's files. The folder goes as a whole only when it is the
// bot's own: WAGYUBOT_DIR may point at a folder that holds other things.
func purgeData(dir string) error {
	if filepath.Base(dir) == ".wagyubot" {
		return os.RemoveAll(dir)
	}
	for _, name := range []string{dbName, dbName + "-wal", dbName + "-shm", "key.json", "key.json.new", "token", "agent-token",
		logName, logName + ".old", service.ErrFile, "bot.lock", "keeper.lock", "agent.log", "agent-mcp.json", positionName, choicesName, endedName} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	// The empty folder that an agent is started in, and OpenCode's settings there.
	agent := filepath.Join(dir, "agent")
	if st, err := os.Lstat(agent); err == nil && st.IsDir() {
		if err := os.Remove(filepath.Join(agent, "opencode.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		_ = os.Remove(agent) // it stays, and dir with it, if it holds anything else
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s holds other files, so it stays", dir)
	}
	return nil
}

// removeProgram deletes this program. A build with another name is somebody's own.
func removeProgram(exe string) error {
	if name := filepath.Base(exe); name != release.ProgramName(runtime.GOOS) {
		return fmt.Errorf("%s was not installed by the installer; delete it yourself", exe)
	}
	release.Tidy(exe)
	if runtime.GOOS != "windows" {
		return os.Remove(exe)
	}
	// Windows keeps a running program. Move it aside and delete it a moment later.
	gone := exe + ".old"
	if err := os.Rename(exe, gone); err != nil {
		return err
	}
	return errors.Join(deleteLater(gone), forgetPath(filepath.Dir(exe)))
}
