package service

import (
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// launchd looks after the bot on macOS, as an agent of the user.
type launchd struct{}

func (launchd) path() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), err
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func target() string { return domain() + "/" + label }

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s)) // a strings.Builder does not fail
	return b.String()
}

// plist asks for a program that runs all the time with exact timers: a trading
// program must not be slowed down or have its timers bundled to save energy, which
// launchd does to background jobs.
func plist(bin, dir string) string {
	var env strings.Builder
	for _, v := range environment(dir) {
		fmt.Fprintf(&env, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", v[0], escape(v[1]))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>run</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
%s	</dict>
	<key>WorkingDirectory</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>LegacyTimers</key>
	<true/>
	<key>LowPriorityIO</key>
	<false/>
	<key>ExitTimeOut</key>
	<integer>%d</integer>
</dict>
</plist>
`, escape(label), escape(bin), env.String(), escape(dir), escape(filepath.Join(dir, ErrFile)), int(stopTime.Seconds()))
}

func (l launchd) install(bin, dir string) error {
	path, err := l.path()
	if err != nil {
		return err
	}
	// The old one must be gone, or launchd keeps what it read before.
	if err := l.stop(); err != nil {
		return err
	}
	if err := write(path, plist(bin, dir)); err != nil {
		return err
	}
	return l.start()
}

func (l launchd) loaded() bool {
	_, err := tool("launchctl", "print", target())
	return err == nil
}

func (l launchd) start() error {
	path, err := l.path()
	if err != nil {
		return err
	}
	if l.loaded() {
		_, err = tool("launchctl", "kickstart", target())
		return err
	}
	// Somebody may have switched it off in System Settings or with launchctl.
	_, _ = tool("launchctl", "enable", target())
	_, err = tool("launchctl", "bootstrap", domain(), path)
	return err
}

// stop unloads the job: with KeepAlive, a job that is only killed comes back. This
// sends SIGTERM and waits for up to ExitTimeOut, so the orders go first. kickstart -k
// would not wait.
func (l launchd) stop() error {
	if !l.loaded() {
		return nil
	}
	_, err := tool("launchctl", "bootout", target())
	// bootout can return before the program has ended.
	for end := time.Now().Add(stopTime + 5*time.Second); l.loaded(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			return errors.Join(errors.New("the service does not stop"), err)
		}
	}
	return nil
}

func (l launchd) remove() error {
	path, err := l.path()
	if err != nil {
		return err
	}
	if err := l.stop(); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

var (
	plistDir  = regexp.MustCompile(`<key>WAGYUBOT_DIR</key>\s*<string>([^<]*)</string>`)
	plistPort = regexp.MustCompile(`<key>WAGYUBOT_PORT</key>\s*<string>([^<]*)</string>`)
)

func (l launchd) installed() (string, string, string, bool) {
	path, err := l.path()
	if err != nil {
		return "", "", "", false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", "", false
	}
	value := func(of *regexp.Regexp) string {
		if m := of.FindSubmatch(b); m != nil {
			return html.UnescapeString(string(m[1]))
		}
		return ""
	}
	return value(plistDir), value(plistPort), "a launchd agent (" + label + ") that starts when you log in", true
}
