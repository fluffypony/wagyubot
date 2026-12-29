// WagyuBot quotes HXMR, Wagyu's Monero market on Hyperliquid, and hedges what it buys.
// This is the whole program: the bot, its command line and the server for AI agents.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/fluffypony/wagyubot"
	"github.com/fluffypony/wagyubot/internal/api"
)

// version is set when a release is built.
var version = "dev"

// Exit codes.
const (
	done     = 0
	failed   = 1
	wrongUse = 2
	needsYes = 3
)

// usage is an error in how a command was typed.
type usage string

func (u usage) Error() string { return string(u) }

// ask is returned when a person has to agree before something happens.
type ask string

func (a ask) Error() string { return string(a) }

// quiet ends a command that has said everything already.
var quiet = errors.New("")

// cli is where a command runs: which bot, and who reads what it prints.
type cli struct {
	dir   string
	port  int
	in    io.Reader
	out   io.Writer
	errs  io.Writer
	term  bool // a person can answer questions
	color bool
	width int
}

type command struct {
	name  string
	args  string
	about string
	more  string
	// flags declares the command's flags and returns what runs it.
	flags func(c *cli, f *flag.FlagSet) func(ctx context.Context, args []string) error
}

// commands in the order in which help lists them. A nil flags marks a group title.
var commands []command

func init() {
	commands = []command{
		{name: "Look"},
		{"", "", "Open the dashboard in your browser.", "", (*cli).openCmd},
		{"status", "[--json]", "What the bot does now, and how much it made.", "", (*cli).statusCmd},
		{"trades", "[-n 20] [--json]", "The newest trades.", "", (*cli).tradesCmd},
		{"news", "[--hours 48] [--all] [--json]", "The news and what the bot did about them.", "", (*cli).newsCmd},
		{"log", "[-n 50] [--follow] [--json]", "The journal: what happened, and who did it.", "", (*cli).logCmd},
		{"wait", "[--for 1h] [--level notice] [--json]", "Wait until something needs a look.",
			"It ends as soon as something happened that is at least of the level (info, notice or urgent), " +
				"or when the time is over. It remembers where it was, so nothing is lost between two calls.", (*cli).waitCmd},

		{name: "Change"},
		{"set", "budget 2000 | risk calm | news balanced | calls on [--yes]", "Change the settings; several at once work.",
			"budget  dollars that the bot may use\nrisk    calm, steady or bold\nnews    reaction to news: off, guard, balanced or fast\n" +
				"calls   on or off: ask you for Monero that you would sell anyway, when HXMR trades above it\n" +
				"With real money, a change that allows more risk asks first. Without a terminal it needs --yes.", (*cli).setCmd},
		{"stop", "[--sell] [--yes]", "Take the orders down. With --sell, also sell everything.",
			"Without --sell the bot keeps the HXMR and its hedge, in balance, unless an alarm makes it sell them.", (*cli).stopCmd},
		{"start", "[--yes]", "Trade again after a stop.", "", (*cli).startCmd},
		{"clear", "[--yes]", "End the alarms that wait for you, after you have checked them.", "", (*cli).clearCmd},
		{"live", "", "Trade with real money. It asks for each step.", "", (*cli).liveCmd},
		{"paper", "[--yes]", "Go back to play money.",
			"The bot must have sold its HXMR and closed the hedge first: run wagyubot stop --sell. " +
				"Something may stay only when the bot cannot sell it: because its key is dead, or because it is too little. It says what, and asks.", (*cli).paperCmd},
		{"agent", "[claude|codex|opencode|off] [--json]", "Which AI agent the bot may start by itself.",
			"wagyubot agent run \"Look at the last hour.\" starts it once, now. Use that for a schedule of your own, such as cron. " +
				"Such a run can use the bot's tools and search the web, and nothing else.", (*cli).agentCmd},

		{name: "System"},
		{"setup", "[--no-agents] [--no-service]", "Install the background service and connect your AI agents.",
			"--no-service removes the service and runs the bot without one. --no-agents takes the bot out of your AI agents.\n" +
				"It is safe to run again. It remembers both flags; --no-service=false and --no-agents=false take them back.", (*cli).setupCmd},
		{"service", "start|stop|restart|status", "The bot in the background.",
			"After a stop your AI agent does not start it again; you do, or your next login does if the service is installed.", (*cli).serviceCmd},
		{"doctor", "[--json]", "Check what usually goes wrong, and say how to fix it.", "", (*cli).doctorCmd},
		{"upgrade", "", "Install the newest version.", "", (*cli).upgradeCmd},
		{"uninstall", "[--purge] [--yes]", "Remove WagyuBot. --purge also deletes its data.", "", (*cli).uninstallCmd},
		{"run", "", "Run the bot in this terminal.", "This is what the background service runs.", (*cli).runCmd},
		{"mcp", "", "Serve an AI agent over MCP on standard input and output.", "", (*cli).mcpCmd},
		{"version", "[--json]", "The version of this program.", "", (*cli).versionCmd},
		{"licences", "", "The licences of WagyuBot and of the code in it.", "", (*cli).licencesCmd},
		{"help", "[command]", "This help, or the help of one command.", "", nil},
	}
}

func find(name string) *command {
	i := slices.IndexFunc(commands, func(c command) bool { return c.name == name && (c.flags != nil || name == "help") })
	if i < 0 {
		return nil
	}
	return &commands[i]
}

func (c *cli) help(of *command) {
	if of != nil && of.name != "" && of.name != "help" {
		fmt.Fprintf(c.out, "%s\n\n  wagyubot %s\n", of.about, strings.TrimSpace(of.name+" "+of.args))
		if of.more != "" {
			c.line()
			c.wrapped("", of.more)
		}
		return
	}
	fmt.Fprintln(c.out, c.bold("WagyuBot")+" earns the spread on HXMR, Wagyu's Monero market on Hyperliquid.")
	for _, x := range commands {
		if x.flags == nil && x.name != "help" {
			fmt.Fprintf(c.out, "\n%s\n", c.bold(x.name))
			continue
		}
		left := "wagyubot"
		if x.name != "" {
			left += " " + x.name
		}
		fmt.Fprintf(c.out, "  %-20s %s\n", left, x.about)
	}
	fmt.Fprintf(c.out, "\nIt starts with play money. The guide is at https://wagyubot.com\n")
}

// run does one command line and returns the exit code.
func (c *cli) run(ctx context.Context, args []string) int {
	name := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	switch {
	case name == "help":
		var of *command
		if len(args) > 0 {
			if of = find(args[0]); of == nil {
				fmt.Fprintf(c.errs, "There is no command %q. Run: wagyubot help\n", args[0])
				return wrongUse
			}
		}
		c.help(of)
		return done
	case name == "keep":
		return c.report(c.keep(ctx, args))
	case name == "" && len(args) == 1 && (args[0] == "--version" || args[0] == "-version"):
		name, args = "version", nil
	}
	cmd := find(name)
	if cmd == nil {
		fmt.Fprintf(c.errs, "There is no command %q. Run: wagyubot help\n", name)
		return wrongUse
	}
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	do := cmd.flags(c, f)
	// Flags may stand anywhere: "set budget 2000 --yes".
	var rest []string
	for {
		if err := f.Parse(args); errors.Is(err, flag.ErrHelp) {
			if name == "" {
				cmd = nil
			}
			c.help(cmd)
			return done
		} else if err != nil {
			return c.report(usage(err.Error() + ". Run: wagyubot help " + name))
		}
		if args = f.Args(); len(args) == 0 {
			break
		}
		rest, args = append(rest, args[0]), args[1:]
	}
	return c.report(do(ctx, rest))
}

// report prints an error and says which exit code it is.
func (c *cli) report(err error) int {
	var u usage
	var a ask
	switch {
	case err == nil:
		return done
	case errors.Is(err, quiet):
		return failed
	case errors.As(err, &u):
		fmt.Fprintln(c.errs, sentence(string(u)))
		return wrongUse
	case errors.As(err, &a):
		fmt.Fprintln(c.errs, sentence(string(a)))
		return needsYes
	case errors.Is(err, context.Canceled):
		return failed
	}
	fmt.Fprintln(c.errs, sentence(err.Error()))
	return failed
}

// sentence makes an error of the program or the bot read as one.
func sentence(s string) string {
	if s == "" {
		return s
	}
	// A path or a command at the start stays as it is.
	first := strings.Fields(s)[0]
	if !strings.ContainsAny(first, "/\\.") && first != "launchctl" && first != "systemctl" && !strings.HasPrefix(first, "wagyubot") {
		s = strings.ToUpper(s[:1]) + s[1:]
	}
	if !strings.ContainsAny(s[len(s)-1:], ".?!:\n") {
		s += "."
	}
	return s
}

// none refuses words that a command does not take.
func none(args []string) error {
	if len(args) > 0 {
		return usage(fmt.Sprintf("there is nothing to do with %q here. Run: wagyubot help", args[0]))
	}
	return nil
}

func (c *cli) printJSON(v any) error {
	e := json.NewEncoder(c.out)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// jsonLine prints a value on one line.
func (c *cli) jsonLine(v any) error { return json.NewEncoder(c.out).Encode(v) }

func (c *cli) versionCmd(f *flag.FlagSet) func(context.Context, []string) error {
	asJSON := f.Bool("json", false, "")
	return func(_ context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		if *asJSON {
			return c.printJSON(map[string]string{"version": version})
		}
		// The upgrade reads this line.
		fmt.Fprintln(c.out, "wagyubot "+version)
		return nil
	}
}

func (c *cli) licencesCmd(*flag.FlagSet) func(context.Context, []string) error {
	return func(_ context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s\n%s", wagyubot.Own, wagyubot.Others)
		return nil
	}
}

// place says where the bot lives.
func place() (dir string, port int, err error) {
	if dir = os.Getenv("WAGYUBOT_DIR"); dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", 0, err
		}
		dir = filepath.Join(home, ".wagyubot")
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return "", 0, err
	}
	port = api.Port
	if p := os.Getenv("WAGYUBOT_PORT"); p != "" {
		if port, err = strconv.Atoi(p); err != nil || port < 1 || port > 65535 {
			return "", 0, fmt.Errorf("WAGYUBOT_PORT must be a port number, not %q", p)
		}
	}
	return dir, port, nil
}

func main() {
	dir, port, err := place()
	if err != nil {
		fmt.Fprintln(os.Stderr, sentence(err.Error()))
		os.Exit(failed)
	}
	out := int(os.Stdout.Fd())
	c := &cli{dir: dir, port: port, in: os.Stdin, out: os.Stdout, errs: os.Stderr,
		term:  term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(out),
		color: term.IsTerminal(out) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb",
		width: 80,
	}
	if c.color {
		c.color = enableColor(os.Stdout)
	}
	if w, _, err := term.GetSize(out); err == nil && w >= 40 {
		c.width = min(w, 100)
	}
	ctx := context.Background()
	// The bot and the MCP server end in their own way; every other command may just go.
	if len(os.Args) < 2 || os.Args[1] != "run" {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	os.Exit(c.run(ctx, os.Args[1:]))
}
