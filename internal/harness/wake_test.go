package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/skill"
)

// fakeHarness stands in for a harness that runs: it notes how it was started and
// then behaves as FAKE_MODE says.
func fakeHarness(args []string) {
	switch {
	case len(args) == 1 && args[0] == "--version":
		fmt.Println(os.Getenv("FAKE_VERSION"))
		return
	case len(args) == 2 && args[1] == "--help":
		fmt.Println(os.Getenv("FAKE_HELP"))
		return
	case len(args) == 2 && args[0] == "features":
		fmt.Println("shell_tool   stable   true\nunified_exec stable true\nview_image stable true\napps removed false\nhooks stable true")
		return
	}
	dir, _ := os.Getwd()
	b, _ := json.Marshal(map[string]any{"args": args, "dir": dir, "path": os.Getenv("PATH"), "pwd": os.Getenv("PWD")})
	os.WriteFile(os.Getenv("FAKE_CALLS"), b, 0o600)
	switch os.Getenv("FAKE_MODE") {
	case "login":
		fmt.Println("starting")
		fmt.Fprintln(os.Stderr, "\x1b[31mNot logged in · Please run /login\x1b[0m")
		fmt.Fprintln(os.Stderr)
		os.Exit(1)
	case "hang":
		// A child of its own, as harnesses have their servers.
		child := exec.Command("/bin/sleep", "60")
		child.Stdout = os.Stdout
		child.Start()
		os.WriteFile(os.Getenv("FAKE_CALLS")+".child", fmt.Append(nil, child.Process.Pid), 0o600)
		time.Sleep(time.Minute)
	case "loud":
		for range 3000 {
			fmt.Println(strings.Repeat("x", 1000))
		}
		fmt.Println("the end")
	default:
		fmt.Println("all is well")
	}
}

type called struct {
	Args           []string
	Dir, Path, Pwd string
}

func wakeWorld(t *testing.T, id string) (world, Harness, string, func() called) {
	t.Helper()
	w := newWorld(t)
	path := w.program(id, "harness")
	calls := filepath.Join(w.home, "..", "calls")
	t.Setenv("FAKE_CALLS", calls)
	t.Setenv("FAKE_VERSION", "2.0.11")
	if _, err := skill.Install(w.home); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(w.home, ".wagyubot")
	os.MkdirAll(dir, 0o700)
	return w, Harness{ID: id, Name: "The " + id, Path: path, Wakes: true}, dir, func() (c called) {
		if err := json.Unmarshal([]byte(w.read(calls)), &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
}

func after(args []string, flag string) string {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return ""
	}
	return args[i+1]
}

func TestWakeClaude(t *testing.T) {
	w, h, dir, last := wakeWorld(t, "claude")
	t.Setenv("WAGYUBOT_PORT", "12345")
	if err := Wake(ctx, h, w.bot, dir, "A news item needs your judgement."); err != nil {
		t.Fatal(err)
	}
	c := last()
	if c.Args[0] != "-p" || c.Args[1] != "/wagyubot-supervise A news item needs your judgement." {
		t.Errorf("%q", c.Args)
	}
	for flag, want := range map[string]string{"--tools": "WebSearch", "--permission-mode": "dontAsk"} {
		if got := after(c.Args, flag); got != want {
			t.Errorf("%s %q", flag, got)
		}
	}
	for _, flag := range []string{"--strict-mcp-config", "--no-session-persistence"} {
		if !slices.Contains(c.Args, flag) {
			t.Error("no", flag)
		}
	}
	allowed := strings.Split(after(c.Args, "--allowedTools"), ",")
	if len(allowed) != len(tools)+1 || !slices.Contains(allowed, "mcp__wagyubot__limit") || !slices.Contains(allowed, "WebSearch") {
		t.Error(allowed)
	}
	var config struct {
		McpServers map[string]struct {
			Command string
			Args    []string
			Env     map[string]string
		}
	}
	if err := json.Unmarshal([]byte(w.read(after(c.Args, "--mcp-config"))), &config); err != nil {
		t.Fatal(err)
	}
	s := config.McpServers["wagyubot"]
	if len(config.McpServers) != 1 || s.Command != w.bot || !slices.Equal(s.Args, []string{"mcp"}) || s.Env["WAGYUBOT_DIR"] != dir || s.Env["WAGYUBOT_PORT"] != "12345" {
		t.Errorf("%+v", config)
	}
	if real, _ := filepath.EvalSymlinks(filepath.Join(dir, "agent")); c.Dir != real && c.Dir != filepath.Join(dir, "agent") {
		t.Error("ran in", c.Dir)
	}
	if c.Pwd != filepath.Join(dir, "agent") {
		t.Error("PWD is", c.Pwd)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "agent")); len(entries) != 0 {
		t.Error("the working folder is not empty", entries)
	}
	if !strings.HasPrefix(c.Path, w.bin+string(os.PathListSeparator)) {
		t.Error(c.Path)
	}
	log := w.read(filepath.Join(dir, "agent.log"))
	if !strings.Contains(log, "The claude: A news item") || !strings.Contains(log, "all is well") {
		t.Error(log)
	}
}

func TestWakeCodex(t *testing.T) {
	w, h, dir, last := wakeWorld(t, "codex")
	config := filepath.Join(w.home, ".codex", "config.toml")
	w.write(config, "model = \"m\"\n[mcp_servers.other]\ncommand = \"x\"\n[mcp_servers.wagyubot]\ncommand = \"/old\"\n[mcp_servers.z-2]\nurl = \"u\"\n")
	if err := Wake(ctx, h, w.bot, dir, "Write the daily report."); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(last().Args, " ")
	for _, want := range []string{"exec --sandbox read-only --skip-git-repo-check --ephemeral --disable shell_tool --disable unified_exec --disable view_image -c",
		`-c approval_policy="never" -c web_search="live"`, `-c mcp_servers.wagyubot.command="` + w.bot + `"`, `mcp_servers.wagyubot.default_tools_approval_mode="approve"`,
		`mcp_servers.wagyubot.env.WAGYUBOT_DIR="` + dir + `"`, "mcp_servers.other.enabled=false", "mcp_servers.z-2.enabled=false",
		"$wagyubot-supervise Write the daily report."} {
		if !strings.Contains(args, want) {
			t.Errorf("no %q in %q", want, args)
		}
	}
	// A feature that Codex does not have is not named, and hooks are the user's.
	for _, not := range []string{"--disable apps", "--disable hooks", "--disable goals", "--no-subagents", "--ignore-user-config", "mcp_servers.wagyubot.enabled=false"} {
		if strings.Contains(args, not) {
			t.Errorf("%q in %q", not, args)
		}
	}
	// A server whose name the command line cannot say keeps the whole file out.
	w.write(config, "[mcp_servers.\"my.server\"]\ncommand = \"x\"\n")
	t.Setenv("FAKE_HELP", "      --no-subagents\n          Disable subagent tools\n      --web-search <MODE>\n")
	if err := Wake(ctx, h, w.bot, dir, "x"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(last().Args, "--ignore-user-config") {
		t.Error(last().Args)
	}
	if !slices.Contains(last().Args, "--no-subagents") {
		t.Error("may start more agents:", last().Args)
	}
	if after(last().Args, "--web-search") != "live" || slices.Contains(last().Args, `web_search="live"`) {
		t.Error("an old setting for the search:", last().Args)
	}
}

func TestWakeOpenCode(t *testing.T) {
	w, h, dir, last := wakeWorld(t, "opencode")
	if err := Wake(ctx, h, w.bot, dir, "Write the daily report."); err != nil {
		t.Fatal(err)
	}
	args := last().Args
	if !reflect.DeepEqual(args[:4], []string{"run", "--standalone", "--agent", "wagyubot"}) || args[4] != "Use the wagyubot-supervise skill. Write the daily report." {
		t.Errorf("%q", args)
	}
	var config struct {
		Agents map[string]struct {
			Permissions []struct{ Action, Resource, Effect string }
		}
	}
	if err := json.Unmarshal([]byte(w.read(filepath.Join(dir, "agent", "opencode.json"))), &config); err != nil {
		t.Fatal(err)
	}
	p := config.Agents["wagyubot"].Permissions
	if len(p) != 4 || p[0].Action != "*" || p[0].Effect != "deny" {
		t.Errorf("%+v", p)
	}
	t.Setenv("FAKE_VERSION", "1.4.0")
	if err := Wake(ctx, h, w.bot, dir, "x"); err == nil || !strings.Contains(err.Error(), "OpenCode 2") {
		t.Error(err)
	}
}

func TestWakeTrouble(t *testing.T) {
	w, h, dir, _ := wakeWorld(t, "claude")
	t.Setenv("FAKE_MODE", "login")
	err := Wake(ctx, h, w.bot, dir, "x")
	if err == nil || err.Error() != "The claude ended with an error: Not logged in · Please run /login" {
		t.Error(err)
	}

	t.Setenv("FAKE_MODE", "loud")
	for range 2 {
		if err := Wake(ctx, h, w.bot, dir, "x"); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "agent.log"))
	if err != nil || info.Size() > logMax || info.Mode().Perm() != 0o600 {
		t.Error(info.Size(), info.Mode(), err)
	}
	if !strings.HasSuffix(w.read(filepath.Join(dir, "agent.log")), "the end\n") {
		t.Error("the newest output is not at the end")
	}

	// The time limit ends the run and what it started; a second run does not start
	// meanwhile.
	t.Setenv("FAKE_MODE", "hang")
	old := wakeLimit
	wakeLimit = 2 * time.Second
	t.Cleanup(func() { wakeLimit = old })
	done := make(chan error)
	began := time.Now()
	go func() { done <- Wake(ctx, h, w.bot, dir, "x") }()
	time.Sleep(500 * time.Millisecond)
	if err := Wake(ctx, h, w.bot, dir, "x"); err == nil || !strings.Contains(err.Error(), "still going") {
		t.Error(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Error(err)
	}
	if time.Since(began) > 5*time.Second {
		t.Error("the child kept the run open")
	}
	pid := strings.TrimSpace(w.read(filepath.Join(w.home, "..", "calls.child")))
	time.Sleep(200 * time.Millisecond)
	if exec.Command("/bin/kill", "-0", pid).Run() == nil {
		t.Error("the child still runs")
	}

	// Without the skill the run would do nothing, so it does not start.
	t.Setenv("FAKE_MODE", "")
	skill.Remove(w.home)
	if err := Wake(ctx, h, w.bot, dir, "x"); err == nil || !strings.Contains(err.Error(), "wagyubot setup") {
		t.Error(err)
	}
	if err := Wake(ctx, Harness{ID: "cursor", Name: "Cursor"}, w.bot, dir, "x"); err == nil {
		t.Error("Cursor cannot be started")
	}
}
