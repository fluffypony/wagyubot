package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/fluffypony/wagyubot/internal/skill"
)

// An unattended run gets the bot's tools and a web search, and nothing else: no
// shell, no files, no other server. Nobody watches it, and it reads text from the
// internet.

var (
	running   sync.Mutex
	wakeLimit = 10 * time.Minute // tests change it
)

const logMax = 1 << 20

// Wake starts one unattended run that looks after the bot, and returns when it is
// over. The run can use the bot's MCP tools and a web search, and nothing else. dir is
// the bot's directory.
func Wake(ctx context.Context, h Harness, bin, dir, reason string) error {
	if h.Path == "" || !h.Wakes {
		return fmt.Errorf("WagyuBot cannot start %s by itself", h.Name)
	}
	if !running.TryLock() {
		return errors.New("the last run is still going")
	}
	defer running.Unlock()

	// The harness starts in an empty folder of the bot's own, so that it reads no
	// project's instructions or settings.
	work := filepath.Join(dir, "agent")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	ctx, stop := context.WithTimeout(ctx, wakeLimit)
	defer stop()
	var args []string
	var err error
	// A skill that is not there would not fail the run; it would do nothing.
	skills := inHome(".agents", "skills")
	switch h.ID {
	case "claude":
		skills = filepath.Join(claudeDir(), "skills")
		args, err = wakeClaude(bin, dir, reason)
	case "codex":
		args, err = wakeCodex(ctx, h, bin, dir, reason)
	case "opencode":
		args, err = wakeOpenCode(ctx, h, bin, dir, work, reason)
	default:
		return fmt.Errorf("WagyuBot cannot start %s by itself", h.Name)
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(skills, skill.Name, "SKILL.md")); err != nil {
		return errors.New("the skill " + skill.Name + " is not installed; run: wagyubot setup")
	}

	log, err := openLog(filepath.Join(dir, "agent.log"))
	if err != nil {
		return err
	}
	defer log.Close()
	fmt.Fprintf(log, "\n=== %s  %s: %s\n", time.Now().Format("2006-01-02 15:04"), h.Name, reason)
	cmd := exec.CommandContext(ctx, h.Path, args...)
	// OpenCode takes its project from PWD, not from where it runs.
	cmd.Dir, cmd.Env = work, append(environ(h.Path), "PWD="+work)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.WaitDelay = 5 * time.Second
	ownGroup(cmd)
	err = cmd.Run()
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		err = fmt.Errorf("%s did not finish within %s and was stopped", h.Name, wakeLimit)
	case ctx.Err() != nil:
		err = ctx.Err()
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		err = fmt.Errorf("%s ended with an error: %s", h.Name, lastLine(string(log.tail), err))
	default:
		err = nil
	}
	if err != nil {
		fmt.Fprintf(log, "=== %s\n", err)
	}
	return err
}

// environ is the service's environment with a PATH that finds the harness's tools.
func environ(path string) []string {
	return append(os.Environ(), "PATH="+pathFor(path))
}

// botEnv tells the bot's MCP server which bot it belongs to.
func botEnv(dir string) object {
	o := object{{"WAGYUBOT_DIR", dir}}
	if p := os.Getenv("WAGYUBOT_PORT"); p != "" {
		o = append(o, field{"WAGYUBOT_PORT", p})
	}
	return o
}

// tools are all of the bot's, as the MCP server names them.
var tools = []string{"status", "history", "wait", "news", "judge_news", "forecast", "limit", "report"}

func prompt(lead, reason string) string { return strings.TrimSpace(lead + " " + reason) }

func wakeClaude(bin, dir, reason string) ([]string, error) {
	config := filepath.Join(dir, "agent-mcp.json")
	d := &jsonDoc{}
	text := d.render(object{{"mcpServers", object{{serverName, object{
		{"type", "stdio"}, {"command", bin}, {"args", serverArgs}, {"env", botEnv(dir)}, {"alwaysLoad", true}}}}}}, "")
	if err := os.WriteFile(config, []byte(text+"\n"), 0o600); err != nil {
		return nil, err
	}
	allowed := []string{"WebSearch"}
	for _, t := range tools {
		allowed = append(allowed, "mcp__"+serverName+"__"+t)
	}
	return []string{"-p", prompt("/"+skill.Name, reason),
		"--tools", "WebSearch",
		"--strict-mcp-config", "--mcp-config", config,
		"--permission-mode", "dontAsk",
		"--allowedTools", strings.Join(allowed, ","),
		"--no-session-persistence"}, nil
}

// codexOff are Codex's features that give a model something to act with, or something
// of the user's to tell.
var codexOff = []string{"shell_tool", "unified_exec", "apps", "plugins", "multi_agent", "multi_agent_v2", "computer_use",
	"browser_use", "image_generation", "goals", "view_image", "memories"}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func wakeCodex(ctx context.Context, h Harness, bin, dir, reason string) ([]string, error) {
	// Codex fails on a feature or a flag that it does not have, so ask.
	ask := func(args ...string) (string, error) {
		ctx, stop := context.WithTimeout(ctx, 30*time.Second)
		defer stop()
		cmd := exec.CommandContext(ctx, h.Path, args...)
		cmd.Env, cmd.WaitDelay = environ(h.Path), time.Second
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("Codex does not say what it can do: %w", err)
		}
		return string(out), nil
	}
	help, err := ask("exec", "--help")
	if err != nil {
		return nil, err
	}
	features, err := ask("features", "list")
	if err != nil {
		return nil, err
	}
	args := []string{"exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral"}
	// Newer versions let the model choose its way to start more agents, whatever the
	// features say.
	if strings.Contains(help, "--no-subagents") {
		args = append(args, "--no-subagents")
	}
	for _, line := range strings.Split(features, "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && slices.Contains(codexOff, f[0]) && !slices.Contains(f, "removed") {
			args = append(args, "--disable", f[0])
		}
	}
	server := "mcp_servers." + serverName + "."
	set := func(key, value string) { args = append(args, "-c", key+"="+value) }
	// No one is there to be asked, so what needs a yes is refused.
	set("approval_policy", quote("never"))
	// Codex has a flag for the search since version 0.180 and warns about the setting.
	if strings.Contains(help, "--web-search") {
		args = append(args, "--web-search", "live")
	} else {
		set("web_search", quote("live"))
	}
	set(server+"command", quote(bin))
	set(server+"args", list(serverArgs))
	set(server+"enabled", "true")
	set(server+"default_tools_approval_mode", quote("approve"))
	for _, f := range botEnv(dir) {
		set(server+"env."+f.key, quote(f.value.(string)))
	}

	// The user's other servers are switched off one by one, which keeps the choice of
	// model and provider. A name that the command line cannot express means that the
	// whole of the user's configuration has to stay out.
	text, err := os.ReadFile(filepath.Join(codexDir(), "config.toml"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var user struct {
		Servers map[string]toml.Primitive `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(string(bytes.TrimPrefix(text, bom)), &user); err != nil {
		return nil, fmt.Errorf("Codex's config.toml cannot be read: %w", err)
	}
	strange := false
	names := make([]string, 0, len(user.Servers))
	for name := range user.Servers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		switch {
		case name == serverName:
		case bareKey.MatchString(name):
			set("mcp_servers."+name+".enabled", "false")
		default:
			strange = true
		}
	}
	if strange {
		args = append(args, "--ignore-user-config")
	}
	return append(args, prompt("$"+skill.Name, reason)), nil
}

func wakeOpenCode(ctx context.Context, h Harness, bin, dir, work, reason string) ([]string, error) {
	major, err := openCodeVersion(ctx, h.Path)
	if err != nil {
		return nil, err
	}
	// Version 1 would not know the agent below and run its own, which has a shell.
	if major < 2 {
		return nil, errors.New("starting OpenCode by itself needs OpenCode 2; run: opencode upgrade")
	}
	rule := func(action, resource, effect string) string {
		return fmt.Sprintf(`        {"action": %s, "resource": %s, "effect": %s}`, quote(action), quote(resource), quote(effect))
	}
	d := &jsonDoc{}
	// The last rule that matches wins.
	config := `{
  "mcp": {"servers": {"` + serverName + `": ` + d.render(object{
		{"type", "local"}, {"command", append([]string{bin}, serverArgs...)}, {"environment", botEnv(dir)}, {"codemode", false}}, "  ") + `}},
  "agents": {
    "` + serverName + `": {
      "description": "Looks after WagyuBot",
      "mode": "primary",
      "permissions": [
` + strings.Join([]string{
		rule("*", "*", "deny"),
		rule(serverName+"_*", "*", "allow"),
		rule("websearch", "*", "allow"),
		rule("skill", skill.Name, "allow"),
	}, ",\n") + `
      ]
    }
  }
}
`
	if err := os.WriteFile(filepath.Join(work, "opencode.json"), []byte(config), 0o600); err != nil {
		return nil, err
	}
	return []string{"run", "--standalone", "--agent", serverName,
		prompt("Use the "+skill.Name+" skill.", reason)}, nil
}

// wakeLog is agent.log: it starts over when it is full, and remembers the end of
// what was written.
type wakeLog struct {
	f    *os.File
	size int64
	tail []byte
}

func openLog(path string) (*wakeLog, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &wakeLog{f: f, size: info.Size()}, nil
}

func (l *wakeLog) Write(p []byte) (int, error) {
	n := len(p)
	l.tail = append(l.tail, p[max(0, len(p)-4096):]...)
	l.tail = l.tail[max(0, len(l.tail)-4096):]
	if len(p) > logMax {
		p = p[len(p)-logMax:]
	}
	if l.size+int64(len(p)) > logMax {
		if err := l.f.Truncate(0); err != nil {
			return 0, err
		}
		l.size = 0
	}
	m, err := l.f.Write(p)
	l.size += int64(m)
	if err != nil {
		return m, err
	}
	return n, nil
}

func (l *wakeLog) Close() error { return l.f.Close() }

var escapes = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")

// lastLine is what a program said last, or else the error itself.
func lastLine(out string, err error) string {
	lines := strings.Split(escapes.ReplaceAllString(out, ""), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		s := strings.TrimSpace(lines[i])
		if s != "" && !strings.HasPrefix(s, "===") {
			if utf8.RuneCountInString(s) > 250 {
				s = string([]rune(s)[:249]) + "…"
			}
			return s
		}
	}
	return err.Error()
}
