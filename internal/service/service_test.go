//go:build unix

package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Started with this variable, the test binary is a bot: it takes the lock of the
// directory and ends when it is asked to.
const asBot = "WAGYUBOT_TEST_BOT"

func TestMain(m *testing.M) {
	if dir := os.Getenv(asBot); dir != "" {
		asked := make(chan os.Signal, 1)
		signal.Notify(asked, syscall.SIGTERM)
		unlock, err := Lock(dir)
		if err != nil {
			os.Exit(3)
		}
		<-asked
		time.Sleep(200 * time.Millisecond) // it takes its orders down
		_ = os.WriteFile(filepath.Join(dir, "ended"), nil, 0o600)
		unlock()
		return
	}
	os.Exit(m.Run())
}

// fake puts a program on the PATH that records its arguments and runs a shell
// script, and returns what was recorded.
func fake(t *testing.T, name, script string) (calls func() []string) {
	t.Helper()
	bin := t.TempDir()
	record := filepath.Join(bin, "calls")
	text := "#!/bin/sh\nstate=" + bin + "\necho \"$*\" >>" + record + "\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return func() []string {
		b, _ := os.ReadFile(record)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

func as(t *testing.T, system string) (home, dir string) {
	t.Helper()
	old := goos
	goos = system
	t.Cleanup(func() { goos = old })
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("WAGYUBOT_PORT", "12001")
	return home, filepath.Join(home, "data & more")
}

// launchctl as far as the service needs it: a job is loaded or not.
const launchctl = `case $1 in
print) test -f $state/loaded ;;
bootstrap) test ! -f $state/loaded && : >$state/loaded ;;
bootout) rm $state/loaded ;;
esac`

func TestLaunchd(t *testing.T) {
	home, dir := as(t, "darwin")
	calls := fake(t, "launchctl", launchctl)
	bin := filepath.Join(home, "my programs <1>", "wagyubot")
	if ok, _ := Installed(); ok || Dir() != "" {
		t.Fatal("installed before it was")
	}
	if Start() == nil || Stop() == nil || Remove() != nil {
		t.Fatal("without a service, start and stop fail and remove does nothing")
	}
	for range 2 { // a second install replaces the first
		if err := Install(bin, dir); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(home, "Library", "LaunchAgents", "com.wagyubot.plist")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<string>com.wagyubot</string>", "my programs &lt;1&gt;/wagyubot</string>", "<string>run</string>",
		"<key>KeepAlive</key>\n\t<true/>", "<string>Interactive</string>", "<key>LegacyTimers</key>\n\t<true/>",
		"<key>ExitTimeOut</key>\n\t<integer>40</integer>", "<string>" + escape(dir) + "</string>", "<string>12001</string>", "WAGYUBOT_SERVICE"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the plist lacks %q:\n%s", want, b)
		}
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("/usr/bin/plutil", "-lint", path).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	if !Serves(dir) || Serves(home) || Port() != "12001" {
		t.Fatal(Dir(), Port())
	}
	link := filepath.Join(home, "link")
	if err := os.Symlink(dir, link); err != nil || !Serves(link) {
		t.Fatal("the same folder by another name is not seen", err)
	}
	if ok, kind := Installed(); !ok || !strings.Contains(kind, "launchd") {
		t.Fatal(kind)
	}
	if err := errors.Join(Stop(), Start(), Start(), Restart(), Remove()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the plist is still there")
	}
	// Never kickstart -k: it kills without waiting, with orders on the exchange.
	for _, c := range calls() {
		if strings.Contains(c, "-k") {
			t.Fatal(c)
		}
	}
}

func TestSystemd(t *testing.T) {
	home, dir := as(t, "linux")
	calls := fake(t, "systemctl", "")
	bin := filepath.Join(home, "50% $HOME", "wagyubot")
	if err := Install(bin, dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".config", "systemd", "user", "wagyubot.service")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`ExecStart="` + home + `/50%% $$HOME/wagyubot" run`, `Environment="WAGYUBOT_DIR=` + dir + `"`,
		"Restart=always", "TimeoutStopSec=40", "KillMode=mixed", "StartLimitIntervalSec=0", "WantedBy=default.target"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the unit lacks %q:\n%s", want, b)
		}
	}
	if !Serves(dir) || Port() != "12001" {
		t.Fatal(Dir(), Port())
	}
	if err := errors.Join(Stop(), Start(), Restart(), Remove()); err != nil {
		t.Fatal(err)
	}
	want := []string{"--user show-environment", "--user daemon-reload", "--user enable wagyubot.service", "--user restart wagyubot.service",
		"--user stop wagyubot.service", "--user start wagyubot.service", "--user stop wagyubot.service", "--user start wagyubot.service",
		"--user disable --now wagyubot.service", "--user daemon-reload"}
	if got := strings.Join(calls(), "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("systemctl was called like this:\n%s", got)
	}
}

func TestNoSystemd(t *testing.T) {
	home, dir := as(t, "linux")
	fake(t, "systemctl", "echo 'Failed to connect to bus' >&2; exit 1")
	if err := Install("/bin/true", dir); !errors.Is(err, ErrNoManager) {
		t.Fatal(err)
	}
	if ok, _ := Installed(); ok {
		t.Fatal("left a unit behind in " + home)
	}
}

func TestLinger(t *testing.T) {
	as(t, "linux")
	fake(t, "loginctl", "echo Linger=no")
	if a := Advice(); !strings.Contains(a, "loginctl enable-linger") {
		t.Fatal(a)
	}
	fake(t, "loginctl", "echo Linger=yes")
	if a := Advice(); a != "" {
		t.Fatal(a)
	}
}

func TestRunKey(t *testing.T) {
	_, dir := as(t, "windows")
	values := map[string]string{}
	old, oldSet, oldDelete := runValue, setRunValue, deleteRunValue
	t.Cleanup(func() { runValue, setRunValue, deleteRunValue = old, oldSet, oldDelete })
	runValue = func(n string) (string, bool) { v, ok := values[n]; return v, ok }
	setRunValue = func(n, v string) error { values[n] = v; return nil }
	deleteRunValue = func(n string) error { delete(values, n); return nil }

	bin, _ := filepath.Abs("/bin/echo")
	if err := Install(bin, dir); err != nil {
		t.Fatal(err)
	}
	want := `"/bin/echo" keep --dir "` + dir + `" --port "12001" --detach`
	if values["WagyuBot"] != want {
		t.Fatalf("got %s, want %s", values["WagyuBot"], want)
	}
	b, d, p := parts(want)
	if b != bin || d != dir || p != "12001" || !Serves(dir) || Port() != "12001" {
		t.Fatal(b, d, p)
	}
	if err := Remove(); err != nil || len(values) != 0 {
		t.Fatal(err, values)
	}
}

func TestOneBotAndHalt(t *testing.T) {
	dir := t.TempDir()
	if _, ok := Running(dir); ok {
		t.Fatal("nothing runs yet")
	}
	if err := Halt(dir); err != nil {
		t.Fatal("there is nothing to stop", err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), asBot+"="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	go func() { _ = cmd.Wait() }()
	var pid int
	for end := time.Now().Add(10 * time.Second); pid != cmd.Process.Pid; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the helper does not take the lock")
		}
		pid, _ = Running(dir)
	}
	if _, err := Lock(dir); !errors.Is(err, ErrLocked) {
		t.Fatal("a second bot got the directory:", err)
	}
	if err := Halt(dir); err != nil {
		t.Fatal(err)
	}
	// Halt returns only when the bot is done.
	if _, err := os.Stat(filepath.Join(dir, "ended")); err != nil {
		t.Fatal("Halt did not wait for the end")
	}
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestKeepStartsAgainAfterACrash(t *testing.T) {
	old := firstWait
	firstWait = 10 * time.Millisecond
	t.Cleanup(func() { firstWait = old })
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs")
	// It fails twice, then ends because it was asked to.
	bot := filepath.Join(dir, "bot")
	script := "#!/bin/sh\necho \"$1 $WAGYUBOT_DIR $WAGYUBOT_SERVICE\" >>" + runs + "\necho boom >&2\ntest $(wc -l <" + runs + ") -ge 3\n"
	if err := os.WriteFile(bot, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, done := context.WithTimeout(context.Background(), 20*time.Second)
	defer done()
	if err := Keep(ctx, bot, dir); err != nil || ctx.Err() != nil {
		t.Fatal(err, ctx.Err())
	}
	b, _ := os.ReadFile(runs)
	if want := strings.Repeat("run "+dir+" 1\n", 3); string(b) != want {
		t.Fatalf("%q", b)
	}
	if e, _ := os.ReadFile(filepath.Join(dir, ErrFile)); strings.Count(string(e), "boom") != 3 {
		t.Fatalf("what the bot said is lost: %q", e)
	}
}
