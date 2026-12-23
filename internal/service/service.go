// Package service keeps the bot running in the background: from login on, and again
// after a crash.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrNoManager means that this computer has nothing that can look after a program,
// as in a container or in WSL without systemd. Detach starts the bot all the same.
var ErrNoManager = errors.New("this computer has no systemd for your user")

// The names that the operating system knows the service by, and the system it is
// for. Tests change them.
var (
	label  = "com.wagyubot" // launchd
	unit   = "wagyubot"     // systemd
	runKey = "WagyuBot"     // Windows
	goos   = runtime.GOOS
)

// stopTime is how long the bot gets to take its live orders down before the system
// kills it. It needs 30 seconds at most.
const stopTime = 40 * time.Second

// manager is one system's way to look after a program.
type manager interface {
	install(bin, dir string) error
	remove() error
	start() error
	stop() error
	// installed returns the directory and the port that the service runs with, and
	// words for it. The port is "" where the service was given none.
	installed() (dir, port, kind string, ok bool)
}

func system() manager {
	switch goos {
	case "darwin":
		return launchd{}
	case "windows":
		return windowsRun{}
	}
	return systemd{}
}

// Install makes the operating system run "bin run" and starts it now. It replaces what
// an older version installed.
func Install(bin, dir string) error {
	bin, err := filepath.Abs(bin)
	if err != nil {
		return err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	for _, s := range []string{bin, dir} {
		if strings.ContainsAny(s, "\n\r\x00\"") {
			return fmt.Errorf("the path %q has a character that a service cannot hold", s)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return system().install(bin, dir)
}

// Remove stops the bot and takes the service away.
func Remove() error { return system().remove() }

// Start starts an installed service.
func Start() error {
	if ok, _ := Installed(); !ok {
		return errors.New("there is no service; run: wagyubot setup")
	}
	return system().start()
}

// Stop stops it until the next login or Start.
func Stop() error {
	if ok, _ := Installed(); !ok {
		return errors.New("there is no service")
	}
	return system().stop()
}

// Restart stops and starts it, for a new version.
func Restart() error {
	if err := Stop(); err != nil {
		return err
	}
	return system().start()
}

// Installed says whether there is a service, and in words what kind.
func Installed() (bool, string) {
	_, _, kind, ok := system().installed()
	return ok, kind
}

// Dir is the bot's directory that the installed service runs with, or "". There is
// one service for each user, and a bot that uses another directory must leave it be.
func Dir() string {
	dir, _, _, _ := system().installed()
	return dir
}

// Port is the port that the installed service was given, or "" for the usual one.
func Port() string {
	_, port, _, _ := system().installed()
	return port
}

// Serves says whether the installed service looks after the bot of dir.
func Serves(dir string) bool {
	have := Dir()
	if have == "" {
		return false
	}
	want, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	if filepath.Clean(have) == filepath.Clean(want) {
		return true
	}
	// The same folder by another name, as through a link.
	a, errA := os.Stat(have)
	b, errB := os.Stat(want)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// environment is what the bot gets when something else than a person starts it.
func environment(dir string) [][2]string {
	env := [][2]string{{"WAGYUBOT_DIR", dir}, {ServiceEnv, "1"}}
	if port := os.Getenv("WAGYUBOT_PORT"); port != "" {
		env = append(env, [2]string{"WAGYUBOT_PORT", port})
	}
	return env
}

// ServiceEnv is set for a bot that no person looks at: it then writes its log to a
// file only, and waits instead of giving up when another bot runs.
const ServiceEnv = "WAGYUBOT_SERVICE"

// tool runs a program of the system. Its error holds what the program said.
func tool(name string, args ...string) (string, error) {
	// Longer than stopTime: stopping a service waits for the bot.
	ctx, done := context.WithTimeout(context.Background(), stopTime+20*time.Second)
	defer done()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := strings.TrimSpace(out.String())
	if err != nil {
		if text != "" {
			err = errors.New(text)
		}
		err = fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return text, err
}

// write replaces a file in one step.
func write(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
