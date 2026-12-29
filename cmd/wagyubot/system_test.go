package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/mcp"
	"github.com/fluffypony/wagyubot/internal/service"
	"github.com/fluffypony/wagyubot/internal/store"
)

// Started with this variable, the test binary writes an alarm in that journal, as a
// bot does that cannot take its orders down.
const alarmIn = "WAGYUBOT_TEST_ALARM"

func alarm(db string) {
	s, err := store.Open(db)
	if err != nil {
		panic(err)
	}
	s.Log(store.Entry{Time: time.Now().UnixMilli(), Level: store.Urgent, Text: "The orders could not be taken down."})
	if err := s.Close(); err != nil {
		panic(err)
	}
}

// A launchctl and a systemctl that start the program of the service file in the
// background and end it again, and nothing else of the system.
const fakeLaunchctl = `case $1 in
print) test -f $state/loaded ;;
bootstrap) : >$state/loaded
	value() { sed -n "/$1/{n;s:.*<string>\(.*\)</string>.*:\1:p;}" "$plist"; }
	plist=$3
	WAGYUBOT_TEST_ALARM= WAGYUBOT_SERVICE=1 WAGYUBOT_DIR="$(value WAGYUBOT_DIR)" WAGYUBOT_PORT="$(value WAGYUBOT_PORT)" "$program" run >/dev/null 2>&1 </dev/null &
	echo $! >$state/pid ;;
bootout) test -z "$WAGYUBOT_TEST_ALARM" || "$program"
	kill "$(cat $state/pid)" 2>/dev/null; rm $state/loaded ;;
esac`

const fakeSystemctl = `unit="$HOME/.config/systemd/user/wagyubot.service"
value() { sed -n "s/^Environment=\"$1=\(.*\)\"$/\1/p" "$unit"; }
end() { test -f $state/pid && kill "$(cat $state/pid)" 2>/dev/null; true; }
case $2 in
start | restart) end
	WAGYUBOT_TEST_ALARM= WAGYUBOT_SERVICE=1 WAGYUBOT_DIR="$(value WAGYUBOT_DIR)" WAGYUBOT_PORT="$(value WAGYUBOT_PORT)" "$program" run >/dev/null 2>&1 </dev/null &
	echo $! >$state/pid ;;
stop | disable) test -z "$WAGYUBOT_TEST_ALARM" || "$program"
	end ;;
esac`

// manager puts the fake in place, keeps the real agents of this computer out, and
// ends what the test left running.
func (w *world) manager() {
	w.t.Helper()
	if runtime.GOOS == "windows" {
		w.t.Skip("the fakes are shell scripts")
	}
	name, script := "launchctl", fakeLaunchctl
	if runtime.GOOS != "darwin" {
		name, script = "systemctl", fakeSystemctl
	}
	bin := w.t.TempDir()
	text := "#!/bin/sh\nstate='" + bin + "'\nprogram='" + os.Args[0] + "'\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
		w.t.Fatal(err)
	}
	w.t.Setenv("PATH", bin+":/usr/bin:/bin")
	for _, v := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
		w.t.Setenv(v, "")
	}
	if found, err := exec.LookPath(name); err != nil || filepath.Dir(found) != bin {
		w.t.Fatal("the real service manager would be called: ", found, err)
	}
	w.t.Cleanup(func() {
		for _, dir := range []string{w.dir, service.Dir()} {
			if dir != "" {
				_ = service.Halt(dir)
			}
		}
	})
}

// Neither setup nor an upgrade takes the service away from another folder, and both
// keep its port.
func TestServiceStaysWithItsFolder(t *testing.T) {
	w := newWorld(t)
	w.manager()
	other, port := filepath.Join(t.TempDir(), "x"), strconv.Itoa(freePort(t))
	t.Setenv("WAGYUBOT_DIR", other)
	t.Setenv("WAGYUBOT_PORT", port)
	theirs := &world{t: t, x: w.x, dir: other}
	theirs.port, _ = strconv.Atoi(port)
	t.Cleanup(func() { _ = service.Halt(other) })
	theirs.must(done, "setup", "--no-agents")
	if service.Dir() != other || service.Port() != port {
		t.Fatal(service.Dir(), service.Port())
	}

	// From here on the shell has neither variable, as far as the bot is concerned.
	t.Setenv("WAGYUBOT_DIR", w.dir)
	t.Setenv("WAGYUBOT_PORT", "")
	out := w.must(failed, "setup", "--no-agents")
	if !strings.Contains(out, "WAGYUBOT_DIR="+other) || !strings.Contains(out, "--no-service") || service.Dir() != other {
		t.Fatal(service.Dir(), "\n", out)
	}
	if _, err := os.Stat(w.dir); !os.IsNotExist(err) {
		t.Fatal("a refused setup left something behind", err)
	}
	if _, ok := service.Running(other); !ok {
		t.Fatal("the other bot was stopped")
	}

	var seen strings.Builder
	c := &cli{dir: w.dir, port: w.port, out: &seen, errs: &seen, width: 80}
	if err := c.setUpAgain(os.Args[0], "9.9.9"); err != nil {
		t.Fatal(err, "\n", seen.String())
	}
	if service.Dir() != other || service.Port() != port {
		t.Fatal(service.Dir(), service.Port())
	}
	for _, want := range []string{"Setting up", other, "runs in the background", "9.9.9 runs"} {
		if !strings.Contains(strings.Join(strings.Fields(seen.String()), " "), want) {
			t.Fatalf("what setup printed lacks %q:\n%s", want, seen.String())
		}
	}

	// setup in the folder itself keeps the port too.
	t.Setenv("WAGYUBOT_DIR", other)
	theirs.must(done, "setup")
	if service.Port() != port {
		t.Fatalf("the port moved to %q", service.Port())
	}
}

// The refusal says how to give the service to another folder. With one port for
// both, as is usual, that way ends with the new bot running.
func TestGiveTheServiceToAnotherFolder(t *testing.T) {
	w := newWorld(t)
	w.manager()
	t.Setenv("WAGYUBOT_PORT", strconv.Itoa(w.port))
	other := filepath.Join(t.TempDir(), "x")
	theirs := &world{t: t, x: w.x, dir: other, port: w.port}
	t.Cleanup(func() { _ = service.Halt(other) })
	t.Setenv("WAGYUBOT_DIR", other)
	theirs.must(done, "setup", "--no-agents")

	t.Setenv("WAGYUBOT_DIR", w.dir)
	out := strings.Join(strings.Fields(w.must(failed, "setup", "--no-agents")), " ")
	if !strings.Contains(out, "wagyubot setup --no-service and then wagyubot service stop with WAGYUBOT_DIR="+other) {
		t.Fatal(out)
	}

	// Half of the way: the other bot has no service now, but still has the port.
	t.Setenv("WAGYUBOT_DIR", other)
	theirs.must(done, "setup", "--no-service")
	t.Setenv("WAGYUBOT_DIR", w.dir)
	out = strings.Join(strings.Fields(w.must(failed, "setup", "--no-agents")), " ")
	if ok, _ := service.Installed(); ok || !strings.Contains(out, "uses port") {
		t.Fatal("a service for a bot that cannot run: ", out)
	}
	// The same when a bot of this folder has run before, so that it has a token.
	if err := os.WriteFile(filepath.Join(w.dir, "token"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.must(failed, "setup", "--no-agents")

	t.Setenv("WAGYUBOT_DIR", other)
	theirs.must(done, "service", "stop")
	t.Setenv("WAGYUBOT_DIR", w.dir)
	w.must(done, "setup", "--no-agents")
	if _, ok := service.Running(w.dir); !ok || !service.Serves(w.dir) {
		t.Fatal("the new bot does not run as the service")
	}
}

func TestOptOut(t *testing.T) {
	w := newWorld(t)
	w.manager()
	t.Setenv("WAGYUBOT_PORT", strconv.Itoa(w.port))
	w.must(done, "setup", "--no-agents")
	if !service.Serves(w.dir) {
		t.Fatal("no service")
	}

	out := w.must(done, "setup", "--no-service")
	if ok, _ := service.Installed(); ok {
		t.Fatal("the service is still there\n", out)
	}
	said := strings.Join(strings.Fields(out), " ")
	if _, ok := service.Running(w.dir); !ok || !strings.Contains(said, "removed") || !strings.Contains(said, "--no-service=false") ||
		!strings.Contains(said, "does not start by itself after a restart") {
		t.Fatal("the bot is down, or it does not say what happened\n", out)
	}
	if out := w.must(done, "service", "status"); !strings.Contains(out, "as you chose") {
		t.Fatal(out)
	}
	w.must(done, "setup") // the choice is remembered
	if ok, _ := service.Installed(); ok {
		t.Fatal("the choice was forgotten")
	}
	w.must(done, "setup", "--no-service=false")
	if !service.Serves(w.dir) {
		t.Fatal("no way back")
	}

	// An agent that has the bot, and the skill. They are written by hand: a test
	// must not run the agents that this computer may have.
	home := os.Getenv("HOME")
	codex := filepath.Join(home, ".codex", "config.toml")
	skillFile := filepath.Join(home, ".agents", "skills", "wagyubot-supervise", "SKILL.md")
	agent := map[string]string{
		codex:     "model = \"x\"\n\n[mcp_servers.wagyubot]\ncommand = \"/somewhere/wagyubot\"\nargs = [\"mcp\"]\n",
		skillFile: "---\nmetadata:\n  generator: wagyubot\n---\n",
		filepath.Join(os.Getenv("PATH")[:strings.Index(os.Getenv("PATH"), ":")], "codex"): "#!/bin/sh\n",
	}
	for path, text := range agent {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	out = w.must(done, "setup", "--no-agents")
	left, err := os.ReadFile(codex)
	if err != nil || strings.Contains(string(left), "wagyubot") || !strings.Contains(string(left), "model") {
		t.Fatalf("%v: %s\n%s", err, left, out)
	}
	if _, err := os.Stat(skillFile); !os.IsNotExist(err) || !strings.Contains(out, "Codex: removed") {
		t.Fatal("the skill stayed, or it does not say what happened\n", out)
	}

	// A bot that cannot start does not keep the agents from being left.
	w.must(done, "service", "stop")
	for path, text := range agent {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(w.port))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	out = w.must(failed, "setup", "--no-agents")
	if left, err = os.ReadFile(codex); err != nil || strings.Contains(string(left), "wagyubot") {
		t.Fatalf("%v: %s\n%s", err, left, out)
	}
}

// A new start is what takes down the orders that a stop could not, so nothing that
// starts the bot again ends before it has.
func TestStartsAgainAfterAFailedCancel(t *testing.T) {
	for _, args := range [][]string{{"service", "restart"}, {"setup", "--no-agents"}} {
		t.Run(args[0], func(t *testing.T) {
			w := newWorld(t)
			w.manager()
			t.Setenv("WAGYUBOT_PORT", strconv.Itoa(w.port))
			w.must(done, "setup", "--no-agents")
			t.Setenv(alarmIn, filepath.Join(w.dir, dbName))
			out := strings.Join(strings.Fields(w.must(done, args...)), " ")
			if !strings.Contains(out, "could not be taken down") {
				t.Fatal("no warning: ", out)
			}
			w.until("the bot again", trading)
		})
	}
}

// Only the bot follows an order at Wagyu, so it is not removed by accident while one goes on.
func TestUninstallWithAnOrder(t *testing.T) {
	w := newWorld(t)
	w.start()
	w.until("a bot that trades", trading)
	w.must(done, "service", "stop")
	save := func(id int64, state string) int64 {
		t.Helper()
		db, err := store.Open(filepath.Join(w.dir, dbName))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		now := time.Now().UnixMilli()
		id, err = db.SaveOrder(context.Background(), id, map[string]any{"state": state, "made": now, "since": now, "expires": now + 3_600_000, "orderId": "1", "sessionId": "2"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	const warning = "An order at Wagyu has not ended"
	id := save(0, "processing")
	if out := w.must(needsYes, "uninstall"); !strings.Contains(out, warning) || strings.Contains(out, "stop --sell") {
		t.Fatal(out)
	}
	w.start()
	w.until("the order", func(s *bot.State) bool { return s.Drain != nil && s.Drain.Open })
	if out := w.must(needsYes, "uninstall"); !strings.Contains(out, warning) {
		t.Fatal(out)
	}
	// One that has ended keeps nobody.
	w.must(done, "service", "stop")
	save(id, "completed")
	if account, order := (&cli{dir: w.dir}).held(context.Background()); account != "" || order {
		t.Fatal(account, order)
	}
}

// Once the program is gone, nothing takes the orders down.
func TestUninstallAfterAFailedCancel(t *testing.T) {
	w := newWorld(t)
	w.manager()
	t.Setenv("WAGYUBOT_PORT", strconv.Itoa(w.port))
	w.must(done, "setup", "--no-agents")
	t.Setenv(alarmIn, filepath.Join(w.dir, dbName))
	out := strings.Join(strings.Fields(w.must(needsYes, "uninstall")), " ")
	for _, want := range []string{"could not be taken down", "Nothing was removed. Uninstall again when the orders are down"} {
		if !strings.Contains(out, want) {
			t.Fatalf("it does not say %q: %s", want, out)
		}
	}
	if !service.Serves(w.dir) {
		t.Fatal("the service was removed")
	}
}

// An agent's open session still has the bot's tools after an uninstall. Where the program
// stays, they must not bring the bot back.
func TestNoAgentUndoesAnUninstall(t *testing.T) {
	w := newWorld(t)
	w.manager()
	w.must(done, "start")
	if out := w.must(failed, "uninstall"); !strings.Contains(out, "Not removed: the program") {
		t.Fatal(out)
	}
	c := &cli{dir: w.dir, port: w.port, out: io.Discard, errs: io.Discard}
	if _, _, err := c.up(context.Background(), false); !errors.Is(err, mcp.ErrEnded) {
		t.Fatal(err)
	}
	if pid, ok := service.Running(w.dir); ok {
		t.Fatal("the bot runs again as", pid)
	}
}

// The journal is on the exchange's clock, so an older alarm can carry a later time
// than the stop has.
func TestOldAlarmIsNotTheStops(t *testing.T) {
	w := newWorld(t)
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(filepath.Join(w.dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	s.Log(store.Entry{Time: time.Now().Add(time.Hour).UnixMilli(), Level: store.Urgent, Text: "an old alarm"})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if out := w.must(done, "service", "stop"); strings.Contains(out, "old alarm") {
		t.Fatal(out)
	}
}
