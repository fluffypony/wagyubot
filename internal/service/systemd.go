package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
)

// systemd looks after the bot on Linux, as a service of the user.
type systemd struct{}

func (systemd) path() (string, error) {
	config := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(config) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		config = filepath.Join(home, ".config")
	}
	return filepath.Join(config, "systemd", "user", unit+".service"), nil
}

// quote puts a value in a unit file. % starts a specifier there.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
}

func unitFile(bin, dir string) string {
	var env strings.Builder
	for _, v := range environment(dir) {
		fmt.Fprintf(&env, "Environment=%s\n", quote(v[0]+"="+v[1]))
	}
	// Only ExecStart reads $ as the start of a variable.
	return fmt.Sprintf(`[Unit]
Description=WagyuBot
StartLimitIntervalSec=0

[Service]
ExecStart=%s run
%sRestart=always
RestartSec=5
TimeoutStopSec=%d
KillMode=mixed

[Install]
WantedBy=default.target
`, strings.ReplaceAll(quote(bin), "$", "$$"), env.String(), int(stopTime.Seconds()))
}

func ctl(args ...string) (string, error) {
	return tool("systemctl", append([]string{"--user"}, args...)...)
}

// Possible says whether this computer can look after a service at all.
func Possible() bool {
	if goos != "linux" {
		return true
	}
	// This fails without systemd, and where the user has no service manager.
	_, err := ctl("show-environment")
	return err == nil
}

func (s systemd) install(bin, dir string) error {
	if !Possible() {
		return ErrNoManager
	}
	path, err := s.path()
	if err != nil {
		return err
	}
	if err := write(path, unitFile(bin, dir)); err != nil {
		return err
	}
	if _, err := ctl("daemon-reload"); err != nil {
		return err
	}
	if _, err := ctl("enable", unit+".service"); err != nil {
		return err
	}
	_, err = ctl("restart", unit+".service")
	return err
}

func (systemd) start() error {
	_, err := ctl("start", unit+".service")
	return err
}

func (systemd) stop() error {
	_, err := ctl("stop", unit+".service")
	return err
}

func (s systemd) remove() error {
	path, err := s.path()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, err := ctl("disable", "--now", unit+".service"); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	_, err = ctl("daemon-reload")
	return err
}

var (
	unitDir  = regexp.MustCompile(`(?m)^Environment="WAGYUBOT_DIR=(.*)"$`)
	unitPort = regexp.MustCompile(`(?m)^Environment="WAGYUBOT_PORT=(.*)"$`)
)

func (s systemd) installed() (string, string, string, bool) {
	path, err := s.path()
	if err != nil {
		return "", "", "", false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", "", false
	}
	value := func(of *regexp.Regexp) string {
		if m := of.FindSubmatch(b); m != nil {
			return strings.NewReplacer(`%%`, `%`, `\"`, `"`, `\\`, `\`).Replace(string(m[1]))
		}
		return ""
	}
	return value(unitDir), value(unitPort), "a systemd service of your user (" + unit + ".service)", true
}

// Advice is what the user should still do so that the service does what they expect,
// or "". systemd ends the services of a user who logs out, unless they linger.
func Advice() string {
	if goos != "linux" {
		return ""
	}
	u, err := user.Current()
	if err != nil {
		return ""
	}
	out, err := tool("loginctl", "show-user", u.Username, "--property=Linger")
	if err != nil || strings.TrimSpace(out) != "Linger=no" {
		return ""
	}
	return "The bot stops when you log out. To keep it running, run: loginctl enable-linger"
}
