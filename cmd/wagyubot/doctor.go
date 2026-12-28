package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/harness"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/service"
	"github.com/fluffypony/wagyubot/internal/skill"
)

// Where doctor looks. Tests change them.
var (
	hyperliquidURL = hl.MainnetURL
	wagyuURL       = "https://api.wagyu.xyz/v2/bridges/terms"
)

// check is one thing that doctor looked at.
type check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, warn or bad
	Text   string `json:"text"`
	Fix    string `json:"fix,omitempty"`
}

const (
	fine  = "ok"
	warn  = "warn"
	wrong = "bad"
)

// offClock is how far the computer's clock may be from Hyperliquid's.
const offClock = 2 * time.Second

func (c *cli) doctorCmd(f *flag.FlagSet) func(context.Context, []string) error {
	asJSON := f.Bool("json", false, "")
	return func(ctx context.Context, args []string) error {
		if err := none(args); err != nil {
			return err
		}
		checks := c.examine(ctx)
		if *asJSON {
			if err := c.printJSON(checks); err != nil {
				return err
			}
		}
		worst := fine
		for _, x := range checks {
			if x.Status == wrong {
				worst = wrong
			}
			if *asJSON {
				continue
			}
			mark := c.good("ok   ")
			switch x.Status {
			case warn:
				mark = c.warn("check")
			case wrong:
				mark = c.bad("wrong")
			}
			for i, l := range wrap(x.Text, c.width-22) {
				left := mark + "  " + fmt.Sprintf("%-13s", x.Name)
				if i > 0 {
					left = strings.Repeat(" ", 20)
				}
				c.line(left + "  " + l)
			}
			if x.Fix != "" {
				c.wrapped(strings.Repeat(" ", 22), x.Fix)
			}
		}
		if worst == wrong {
			return quiet
		}
		return nil
	}
}

func (c *cli) examine(ctx context.Context) []check {
	var out []check
	add := func(name, status, text, fix string) { out = append(out, check{name, status, text, fix}) }

	_, s, err := c.connect(ctx)
	switch {
	case err != nil:
		add("Bot", wrong, err.Error(), "")
	case s.Version != version:
		add("Bot", warn, fmt.Sprintf("Runs version %s, and this program is %s.", s.Version, version), "Run: wagyubot service restart")
	case s.Phase == bot.Blind:
		add("Bot", wrong, bot.Plain(s.Headline, 600), "")
	default:
		add("Bot", fine, fmt.Sprintf("Runs version %s: %s", s.Version, bot.Plain(s.Headline, 600)), "")
	}

	switch ahead, err := hyperliquidAhead(ctx); {
	case err != nil:
		add("Hyperliquid", wrong, "Cannot reach it: "+err.Error(), "Check the internet connection, and that nothing blocks api.hyperliquid.xyz.")
	default:
		add("Hyperliquid", fine, "Reachable.", "")
		if off := ahead.Abs(); off > offClock {
			side := "behind"
			if ahead < 0 {
				side = "ahead of"
			}
			add("Clock", wrong, fmt.Sprintf("This computer's clock is %.1f seconds %s Hyperliquid's.", off.Seconds(), side), "Switch on setting the time automatically.")
		} else {
			add("Clock", fine, fmt.Sprintf("Within %.1f seconds of Hyperliquid's.", max(off.Seconds(), 0.1)), "")
		}
	}
	if err := reach(ctx, wagyuURL); err != nil {
		add("Wagyu", wrong, "Cannot reach it: "+err.Error(), "Check the internet connection, and https://status.wagyu.xyz.")
	} else {
		add("Wagyu", fine, "Reachable.", "")
	}

	switch {
	case s == nil:
	case s.Controls.News == "off":
		add("News", fine, "The bot reads none, as you chose.", "")
	case s.Unheard() != "":
		add("News", warn, "No answer from "+s.Unheard()+", so the bot does not see what is reported there.", "It reads the other sources and keeps trying. Some exchanges refuse visitors from some countries.")
	default:
		add("News", fine, "All sources answer.", "")
	}

	switch ok, kind := service.Installed(); {
	case service.Serves(c.dir):
		if a := service.Advice(); a != "" {
			add("Service", warn, "Installed as "+kind+".", a)
		} else {
			add("Service", fine, "Installed as "+kind+".", "")
		}
	case c.choices().NoService:
		add("Service", warn, "Not installed, as you chose. The bot does not start by itself after a restart.", "To install it, run: wagyubot setup --no-service=false")
	case ok:
		add("Service", warn, "The service runs the bot of another folder: "+service.Dir(), "To look at that bot, run this with WAGYUBOT_DIR="+service.Dir())
	case !service.Possible():
		add("Service", warn, "This computer has no systemd for your user, so the bot does not start by itself after a restart.", "After a restart, run: wagyubot service start")
	default:
		add("Service", warn, "Not installed. The bot does not start by itself after a restart.", "Run: wagyubot setup")
	}

	if exe, err := program(); err == nil && !c.choices().NoAgents {
		found := harness.Found()
		for _, h := range found {
			switch ok, err := harness.Connected(ctx, h, exe); {
			case err != nil:
				add(h.Name, warn, "Cannot look at it: "+bot.Plain(err.Error(), 300), "")
			case !ok:
				add(h.Name, warn, "Not connected to this program.", "Run: wagyubot setup")
			default:
				add(h.Name, fine, "Connected.", "")
			}
		}
		if len(found) > 0 {
			switch current, err := skillCurrent(); {
			case err != nil:
				add("Skill", warn, err.Error(), "")
			case !current:
				add("Skill", warn, "Missing, or older than this program.", "Run: wagyubot setup")
			default:
				add("Skill", fine, "Current.", "")
			}
		}
	}

	if runtime.GOOS != "windows" {
		var open []string
		for _, name := range []string{"", "token", "agent-token", "key.json"} {
			path := filepath.Join(c.dir, name)
			if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
				open = append(open, path)
			}
		}
		if len(open) > 0 {
			add("Files", wrong, "Others on this computer can read: "+strings.Join(open, ", "), "Run: chmod go= "+strings.Join(open, " "))
		} else {
			add("Files", fine, "Only you can read the bot's files.", "")
		}
	}

	if s != nil && s.Mode == bot.Live {
		if text, fix := sleeps(ctx); text != "" {
			add("Sleep", warn, text, fix)
		}
	}
	return out
}

// hyperliquidAhead is how far Hyperliquid's clock is ahead of ours.
func hyperliquidAhead(ctx context.Context) (time.Duration, error) {
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hyperliquidURL+"/info", bytes.NewReader([]byte(`{"type":"exchangeStatus"}`)))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	sent := time.Now()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	got := time.Now()
	var status struct{ Time int64 }
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	if err := json.NewDecoder(res.Body).Decode(&status); err != nil || status.Time == 0 {
		return 0, fmt.Errorf("its answer has no time")
	}
	// Its time is from about the middle of the request.
	return time.UnixMilli(status.Time).Sub(sent.Add(got.Sub(sent) / 2)), nil
}

func reach(ctx context.Context, url string) error {
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode >= 500 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return nil
}

// skillCurrent says whether the installed skill is the one in this program: it
// installs that into an empty folder and compares.
func skillCurrent() (bool, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, err
	}
	fresh, err := os.MkdirTemp("", "wagyubot-skill-*")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(fresh)
	if _, err := skill.Install(fresh); err != nil {
		return false, err
	}
	current := true
	err = filepath.WalkDir(fresh, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		want, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(fresh, path)
		if err != nil {
			return err
		}
		have, err := os.ReadFile(filepath.Join(home, rel))
		current = current && err == nil && bytes.Equal(have, want)
		return nil
	})
	return current, err
}

// sleeps says what could put this computer to sleep while the bot is live, as far as
// the bot cannot prevent it.
func sleeps(ctx context.Context) (text, fix string) {
	ctx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	lid := "Keep the lid open and the computer on power while the bot is live."
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.CommandContext(ctx, "pmset", "-g", "batt").Output()
		switch {
		case err != nil || !strings.Contains(string(out), "InternalBattery"):
			return "", ""
		case strings.Contains(string(out), "'Battery Power'"):
			return "This laptop runs on its battery.", "Plug it in. " + lid
		}
		return "This is a laptop: a closed lid puts it to sleep, and the bot with it.", lid
	case "linux":
		if m, _ := filepath.Glob("/sys/class/power_supply/BAT*"); len(m) > 0 {
			return "This is a laptop: a closed lid may put it to sleep, and the bot with it.", lid
		}
		return "", ""
	}
	return "A computer that sleeps stops the bot. It keeps itself awake, but a closed laptop lid still sleeps.", lid
}
