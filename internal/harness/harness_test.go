package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

var ctx = context.Background()

// fakeClaude stands in for Claude Code's "mcp add" and "mcp remove": like the real
// one, it edits .claude.json and keeps what else is there.
func fakeClaude(args []string) {
	fail := func(err any) { fmt.Println("claude:", err); os.Exit(1) }
	f, _ := os.OpenFile(os.Getenv("FAKE_CALLS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintln(f, strings.Join(args, " "))
	f.Close()
	m := map[string]any{}
	if b, err := os.ReadFile(claudeFile()); err == nil {
		if err := json.Unmarshal(b, &m); err != nil {
			fail(err)
		}
	}
	servers, _ := m["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
		m["mcpServers"] = servers
	}
	switch args[1] {
	case "add": // mcp add -s user NAME -- BIN mcp
		if servers[args[4]] != nil {
			fail("already exists")
		}
		servers[args[4]] = map[string]any{"type": "stdio", "command": args[6], "args": args[7:], "env": map[string]any{}}
	case "remove":
		delete(servers, args[4])
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(claudeFile(), b, 0o600); err != nil {
		fail(err)
	}
}

func TestMain(m *testing.M) {
	switch os.Getenv("WAGYUBOT_FAKE") {
	case "":
		os.Exit(m.Run())
	case "claude":
		fakeClaude(os.Args[1:])
	case "harness":
		fakeHarness(os.Args[1:])
	}
	os.Exit(0)
}

// world is an empty computer: a home, a PATH and no harness at all.
type world struct {
	t         *testing.T
	home, bin string
	bot       string
}

func newWorld(t *testing.T) world {
	t.Helper()
	root := t.TempDir()
	w := world{t: t, home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin")}
	w.bot = filepath.Join(root, "wagyu bot", "wagyubot")
	for _, dir := range []string{w.home, w.bin, filepath.Dir(w.bot)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", w.home)
	t.Setenv("USERPROFILE", w.home)
	t.Setenv("PATH", w.bin)
	for _, v := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "XDG_CONFIG_HOME", "APPDATA", "LOCALAPPDATA", "COPILOT_HOME",
		"AMP_SETTINGS_FILE", "CLINE_MCP_SETTINGS_PATH", "HERMES_HOME", "OPENCLAW_CONFIG_PATH", "PNPM_HOME", "BUN_INSTALL", "VOLTA_HOME",
		"NVM_DIR", "WAGYUBOT_PORT"} {
		t.Setenv(v, "")
	}
	old := systemDirs
	systemDirs = nil
	t.Cleanup(func() { systemDirs = old })
	return w
}

// program puts a fake program on the PATH: this test binary in the role given.
func (w world) program(name, role string) string {
	w.t.Helper()
	if runtime.GOOS == "windows" {
		w.t.Skip("the fake programs are shell scripts")
	}
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	path := filepath.Join(w.bin, name)
	w.write(path, fmt.Sprintf("#!/bin/sh\nWAGYUBOT_FAKE=%s FAKE_NAME=%s exec '%s' \"$@\"\n", role, name, self))
	if err := os.Chmod(path, 0o755); err != nil {
		w.t.Fatal(err)
	}
	return path
}

func (w world) write(path, text string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o640); err != nil {
		w.t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil { // whatever the umask is
		w.t.Fatal(err)
	}
}

func (w world) read(path string) string {
	w.t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

// snapshot is every file below the home with its mode and content.
func (w world) snapshot() map[string]string {
	w.t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(w.home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		content := ""
		if info.Mode()&os.ModeSymlink != 0 {
			content, _ = os.Readlink(path)
		} else {
			content = w.read(path)
		}
		out[strings.TrimPrefix(path, w.home)] = info.Mode().String() + "\n" + content
		return nil
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// The settings files of users, with what must survive: comments, odd spacing,
// trailing commas, other servers, other settings.
var userFiles = map[format][]string{
	jsonFile: {
		"{\n  \"theme\": \"dark\"\n}\n",
		"// My settings. Do not lose this.\n{\n  \"theme\": \"dark\", // inline\n  /* block\n     comment */\n  \"KEY\": {\n    \"other\": { \"command\": \"x\", \"args\": [] }, // keep\n  },\n}\n",
		"{}",
		"{}\n",
		"{\n}\n",
		"{\n  // only a comment\n}\n",
		"{\"a\":1,\"b\":[1,2.50,1e3,-0],\"KEY\":{}}",
		"{\"a\":\"}{,//not a comment\",\"KEY\":{\"o\":{\"command\":\"y\"}}}\n",
		"\t{\r\n\t\t\"KEY\": {\r\n\t\t\t\"o\": {}\r\n\t\t}\r\n\t}\r\n",
		"\xef\xbb\xbf{\n    \"four\": true\n}",
		"// nothing but a comment\n",
		"",
	},
	tomlFile: {
		"model = \"gpt-5.5\"   # keep this\n",
		"# my settings\nmodel = \"a\"\n\n[KEY.other]\n# inside\ncommand = \"x\"\nargs = [\n  \"a\",   # first\n  \"b\",\n]\n\n[profiles.fast]\nmodel = \"b\"\n\n# trailing comment\n",
		"prompt = \"\"\"\n[KEY.wagyubot]\ncommand = \"not this\"\n\"\"\"\n[[hooks]]\nx = 1\n",
		"a = 1\r\n\r\n[t]\r\nb = '''\r\n[KEY]\r\n'''\r\n",
		"a = 1",
		"",
	},
	yamlFile: {
		"model: big\n# comment\n",
		"# head\nKEY:\n  other:\n    command: x   # keep\n    args:\n    - a\n  # between\nprompt: |\n  KEY:\n    wagyubot: not this\ntail: \"it's\"\n",
		"KEY: {}\nother: 1\n",
		"KEY:\n\nother: [a,\n  b]\nnote: don't\n",
		"KEY:\n    other:\n        command: x\n",
		"a: 'first line\n  KEY:\n  end'\n",
		"a: 1",
		"",
	},
}

func topKey(a app) string { return a.server("/x")[0].path[0] }

func fileFor(a app, template string) string {
	if a.id == "openclaw" {
		return strings.ReplaceAll(template, `"KEY": {`, `"mcp": { "servers": {} }, "unused": {`)
	}
	return strings.ReplaceAll(template, "KEY", topKey(a))
}

// Every harness that the editor serves: connect, connect again, check, disconnect,
// and everything is as before, to the byte.
func TestRoundTrip(t *testing.T) {
	for _, a := range apps {
		if a.id == "claude" || a.id == "opencode" {
			continue
		}
		kind := a.format
		if kind == json5File {
			kind = jsonFile
		}
		for i, template := range append(userFiles[kind], "no file") {
			t.Run(fmt.Sprintf("%s/%d", a.id, i), func(t *testing.T) {
				w := newWorld(t)
				h := Harness{ID: a.id, Name: a.name}
				path := a.file()
				original := fileFor(a, template)
				if template != "no file" {
					w.write(path, original)
				}
				before := w.snapshot()

				did, err := Connect(ctx, h, w.bot)
				if err != nil {
					t.Fatalf("%v\n%s", err, original)
				}
				if !strings.Contains(did, filepath.Base(path)) {
					t.Errorf("it does not say what it changed: %q", did)
				}
				after := w.read(path)
				for _, comment := range []string{"Do not lose this", "// inline", "comment */", "// keep", "# keep", "# inside", "# first", "# trailing comment", "# between", "only a comment", "nothing but a comment"} {
					if strings.Contains(original, comment) && !strings.Contains(after, comment) {
						t.Errorf("the comment %q is gone:\n%s", comment, after)
					}
				}
				if template == "no file" {
					original = ""
				}
				checkValid(t, a, original, after)
				if ok, err := Connected(ctx, h, w.bot); !ok || err != nil {
					t.Fatalf("not connected: %v\n%s", err, after)
				}
				if ok, _ := Connected(ctx, h, w.bot+"-other"); ok {
					t.Error("connected to another program")
				}
				if info, _ := os.Stat(path); template != "no file" && info.Mode().Perm() != 0o640 && runtime.GOOS != "windows" {
					t.Errorf("the mode changed to %v", info.Mode())
				}
				if template != "no file" {
					if got := w.read(path + backupSuffix); got != original {
						t.Errorf("the backup is %q, want %q", got, original)
					}
				}

				if did, err := Connect(ctx, h, w.bot); err != nil || did != "connected already" {
					t.Errorf("the second time: %q %v", did, err)
				}
				if w.read(path) != after {
					t.Error("the second time changed the file")
				}

				if err := Disconnect(ctx, h); err != nil {
					t.Fatalf("%v\n%s", err, after)
				}
				if now := w.snapshot(); !reflect.DeepEqual(now, before) {
					t.Errorf("not as before.\nbefore: %q\nafter connect: %q\nnow: %q", before, after, now)
				}
				if ok, _ := Connected(ctx, h, w.bot); ok {
					t.Error("still connected")
				}
			})
		}
	}
}

// checkValid reads both files with the format's parser: apart from the bot's entry
// they must say the same.
func checkValid(t *testing.T, a app, before, after string) {
	t.Helper()
	server := a.server("/x")[0].path
	switch a.format {
	case tomlFile:
		old, _ := decodeTOML([]byte(before))
		now, err := decodeTOML([]byte(after))
		if err != nil {
			t.Fatalf("broken TOML: %v\n%s", err, after)
		}
		old, now = clone(old), clone(now)
		prune(old, server)
		prune(now, server)
		if !reflect.DeepEqual(old, now) {
			t.Fatalf("other settings changed:\n%s", after)
		}
	case yamlFile:
		if _, err := readYAML([]byte(after), server); err != nil {
			t.Fatalf("%v\n%s", err, after)
		}
		// Every line of the user is still there, in order.
		rest := after
		for _, line := range strings.Split(before, "\n") {
			if strings.HasSuffix(line, "{}") {
				continue
			}
			i := strings.Index(rest, line)
			if i < 0 {
				t.Fatalf("the line %q is gone or moved:\n%s", line, after)
			}
			rest = rest[i+len(line):]
		}
	default:
		old, err := readJSON([]byte(before), a.format == json5File)
		if err != nil {
			t.Fatal(err)
		}
		now, err := readJSON([]byte(after), a.format == json5File)
		if err != nil {
			t.Fatalf("broken JSON: %v\n%s", err, after)
		}
		x, y := without(old.root, [][]string{server}), without(now.root, [][]string{server})
		// An empty container above the entry may have been there before.
		m := x.(map[string]any)
		if len(server) == 2 {
			if in, ok := m[server[0]].(map[string]any); ok && len(in) == 0 {
				delete(m, server[0])
			}
		}
		if a.id != "openclaw" && !reflect.DeepEqual(x, y) {
			t.Fatalf("other settings changed: %v != %v\n%s", x, y, after)
		}
	}
}

// Files that cannot be read safely stay as they are, byte for byte.
func TestRefuses(t *testing.T) {
	for _, c := range []struct{ id, text, why string }{
		{"cursor", `{"mcpServers": {`, "not valid JSON"},
		{"cursor", `{"a": 1} trailing`, "not valid JSON"},
		{"cursor", `[1, 2]`, "not valid JSON"},
		{"cursor", "{a: 1}", "not valid JSON"},
		{"cursor", `{"mcpServers": []}`, "no object"},
		{"cursor", `{"mcpServers": {}, "mcpServers": {}}`, "twice"},
		{"cursor", `{"mcpServers": {"wagyubot": {"url": "https://example.org"}}}`, "not ours"},
		{"cursor", "\xff\xfe{\x00}\x00", "not valid JSON"},
		{"codex", "model = \n", "left as it is"},
		{"codex", "mcp_servers = { other = { command = \"x\" } }\n", "left as it is"},
		{"codex", "mcp_servers.wagyubot.command = \"x\"\n", "not written as a table"},
		{"hermes", "mcp_servers: {a: {command: x}}\n", "cannot be changed without breaking it"},
		{"hermes", "- a\n- b\n", "cannot be changed without breaking it"},
		{"hermes", "a: 1\n---\nb: 2\n", "cannot be changed without breaking it"},
		{"hermes", "a: \"open\n", "cannot be changed without breaking it"},
		{"hermes", "mcp_servers:\n- name: x\n", "cannot be changed without breaking it"},
		{"hermes", "mcp_servers:\n  a:\n    command: x\nmcp_servers:\n  b: {}\n", "cannot be changed without breaking it"},
		{"hermes", "mcp_servers:\n\ta: 1\n", "cannot be changed without breaking it"},
	} {
		w := newWorld(t)
		a, _ := appOf(Harness{ID: c.id})
		w.write(a.file(), c.text)
		before := w.snapshot()
		_, err := Connect(ctx, Harness{ID: c.id}, w.bot)
		if err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s %q: got %v, want %q", c.id, c.text, err, c.why)
		}
		if now := w.snapshot(); !reflect.DeepEqual(now, before) {
			t.Errorf("%s %q: changed something: %q", c.id, c.text, now)
		}
	}
}

// A broken file that never names the bot does not stop an uninstall.
func TestDisconnectLeavesStrangersAlone(t *testing.T) {
	w := newWorld(t)
	for _, a := range apps {
		if a.id != "claude" {
			w.write(a.file(), "{{{ not a thing")
		}
	}
	before := w.snapshot()
	for _, a := range apps {
		if err := Disconnect(ctx, Harness{ID: a.id}); err != nil {
			t.Error(a.id, err)
		}
	}
	if !reflect.DeepEqual(before, w.snapshot()) {
		t.Error("something changed")
	}
}

func TestSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need rights there")
	}
	w := newWorld(t)
	real := filepath.Join(w.home, "dotfiles", "mcp.json")
	w.write(real, "{\n  \"mine\": 1\n}\n")
	link := filepath.Join(w.home, ".cursor", "mcp.json")
	os.MkdirAll(filepath.Dir(link), 0o700)
	if err := os.Symlink("../dotfiles/mcp.json", link); err != nil {
		t.Fatal(err)
	}
	before := w.snapshot()
	h := Harness{ID: "cursor"}
	if _, err := Connect(ctx, h, w.bot); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Lstat(link); info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link became a file")
	}
	if !strings.Contains(w.read(real), "wagyubot") {
		t.Fatal("the file behind the link did not change")
	}
	if err := Disconnect(ctx, h); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, w.snapshot()) {
		t.Errorf("not as before: %q", w.snapshot())
	}
}

// What the user added or chose after connecting stays.
func TestKeepsLaterChanges(t *testing.T) {
	w := newWorld(t)
	h := Harness{ID: "goose"}
	a, _ := appOf(h)
	w.write(a.file(), "GOOSE_MODEL: x\n")
	if _, err := Connect(ctx, h, w.bot); err != nil {
		t.Fatal(err)
	}
	mine := strings.Replace(w.read(a.file()), "enabled: true", "enabled: false", 1) + "  mine:\n    cmd: y\n"
	w.write(a.file(), mine)
	if _, err := Connect(ctx, h, w.bot+"2"); err != nil {
		t.Fatal(err)
	}
	now := w.read(a.file())
	if !strings.Contains(now, "enabled: false") || !strings.Contains(now, quote(w.bot+"2")) || !strings.Contains(now, "mine:") {
		t.Fatal(now)
	}
	if ok, _ := Connected(ctx, h, w.bot+"2"); ok {
		t.Error("a disabled server does not start")
	}
	if err := Disconnect(ctx, h); err != nil {
		t.Fatal(err)
	}
	if got, want := w.read(a.file()), "GOOSE_MODEL: x\nextensions:\n  mine:\n    cmd: y\n"; got != want {
		t.Errorf("%q", got)
	}

	h = Harness{ID: "cursor"}
	a, _ = appOf(h)
	w.write(a.file(), "{}\n")
	Connect(ctx, h, w.bot)
	w.write(a.file(), strings.Replace(w.read(a.file()), "\n  }\n}", "\n  }, // a note I added\n  \"new\": true\n}", 1))
	if err := Disconnect(ctx, h); err != nil {
		t.Fatal(err)
	}
	if got := w.read(a.file()); !strings.Contains(got, "a note I added") || !strings.Contains(got, `"new": true`) || strings.Contains(got, "wagyubot") {
		t.Errorf("%q", got)
	}
	if _, err := os.Stat(a.file() + backupSuffix); err != nil {
		t.Error("the backup stays while the file differs from it")
	}
}

func TestCodexApprovals(t *testing.T) {
	w := newWorld(t)
	h := Harness{ID: "codex"}
	path := filepath.Join(w.home, ".codex", "config.toml")
	// Registered by hand, with a setting of the user's own and a wrong approval.
	w.write(path, "[mcp_servers.wagyubot]\ncommand = \"/old\" # mine\nargs = [\"mcp\"]\ntool_timeout_sec = 30\n\n[mcp_servers.wagyubot.tools.limit]\napproval_mode = \"prompt\"\n\n[other]\nx = 1\n")
	before := w.snapshot()
	if _, err := Connect(ctx, h, w.bot); err != nil {
		t.Fatal(err)
	}
	m, err := decodeTOML([]byte(w.read(path)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range writes {
		if v, _ := lookup(m, []string{"mcp_servers", "wagyubot", "tools", tool, "approval_mode"}); v != "approve" {
			t.Errorf("%s: %v\n%s", tool, v, w.read(path))
		}
	}
	if v, _ := lookup(m, []string{"mcp_servers", "wagyubot", "tool_timeout_sec"}); v != int64(30) {
		t.Error("the user's setting is gone")
	}
	if !strings.Contains(w.read(path), "# mine") {
		t.Error("the comment is gone")
	}
	if err := Disconnect(ctx, h); err != nil {
		t.Fatal(err)
	}
	if got := w.read(path); got != "\n[other]\nx = 1\n" && got != "[other]\nx = 1\n" {
		t.Errorf("%q from %q", got, before)
	}
}

func TestOpenCode(t *testing.T) {
	w := newWorld(t)
	w.program("opencode", "harness")
	h := Harness{ID: "opencode", Path: filepath.Join(w.bin, "opencode")}
	path := filepath.Join(w.home, ".config", "opencode", "opencode.json")
	for _, c := range []struct{ name, version, before, want string }{
		{"version 2", "opencode v2.0.11", "", "mcp.servers"},
		{"version 1", "1.4.2", "", "mcp"},
		{"a file of version 2", "1.0.0", "{\n  \"mcp\": {\n    \"servers\": {}\n  }\n}\n", "mcp.servers"},
		{"a file of version 1", "opencode v2.0.11", "{\n  // mine\n  \"mcp\": {\n    \"o\": { \"type\": \"local\", \"command\": [\"x\"] },\n  },\n}\n", "mcp"},
	} {
		t.Setenv("FAKE_VERSION", c.version)
		os.Remove(path)
		os.Remove(path + backupSuffix)
		if c.before != "" {
			w.write(path, c.before)
		}
		before := w.snapshot()
		if _, err := Connect(ctx, h, w.bot); err != nil {
			t.Fatal(c.name, err)
		}
		d, err := readJSON([]byte(w.read(path)), false)
		if err != nil {
			t.Fatal(c.name, err)
		}
		n, _ := d.get(append(strings.Split(c.want, "."), "wagyubot", "command")...)
		if n == nil || !reflect.DeepEqual(n.data(), []any{w.bot, "mcp"}) {
			t.Errorf("%s: %s", c.name, w.read(path))
		}
		if ok, err := Connected(ctx, h, w.bot); !ok || err != nil {
			t.Error(c.name, ok, err)
		}
		if did, _ := Connect(ctx, h, w.bot); did != "connected already" {
			t.Error(c.name, did)
		}
		if err := Disconnect(ctx, h); err != nil {
			t.Fatal(c.name, err)
		}
		if !reflect.DeepEqual(before, w.snapshot()) {
			t.Errorf("%s: not as before: %q", c.name, w.snapshot())
		}
	}
}

func TestClaude(t *testing.T) {
	w := newWorld(t)
	w.program("claude", "claude")
	calls := filepath.Join(w.home, "..", "calls")
	t.Setenv("FAKE_CALLS", calls)
	found := Found()
	if len(found) != 1 || found[0].ID != "claude" || !found[0].Wakes {
		t.Fatal(found)
	}
	h := found[0]
	settings := filepath.Join(w.home, ".claude", "settings.json")
	for _, original := range []string{
		"",
		"{}\n",
		"{\n  \"model\": \"x\"\n}\n",
		"{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(ls:*)\",\n      \"WebSearch\"\n    ],\n    \"deny\": []\n  }\n}\n",
		"{\n  \"permissions\": { \"allow\": [\"A\"] },\n  \"hooks\": {}\n}\n",
		"{\n  \"permissions\": { \"allow\": [] }\n}\n",
		"{\n  \"permissions\": {\n    \"defaultMode\": \"plan\"\n  }\n}\n",
		"{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp__wagyubot__*\"\n    ]\n  }\n}\n",
	} {
		os.Remove(settings)
		os.Remove(settings + backupSuffix)
		if original != "" {
			w.write(settings, original)
		}
		w.write(filepath.Join(w.home, ".claude.json"), "{\n  \"numStartups\": 3\n}")
		if _, err := Connect(ctx, h, w.bot); err != nil {
			t.Fatal(err)
		}
		d, err := readJSON([]byte(w.read(settings)), false)
		if err != nil {
			t.Fatal(err)
		}
		rules, _ := d.get("permissions", "allow")
		if n := len(slices.DeleteFunc(slices.Clone(rules.children), func(c child) bool { return !isAllow(c) })); n != 1 {
			t.Errorf("%d rules in %s", n, w.read(settings))
		}
		if ok, err := Connected(ctx, h, w.bot); !ok || err != nil {
			t.Fatal(ok, err)
		}
		os.Remove(calls)
		after := w.snapshot()
		if did, err := Connect(ctx, h, w.bot); err != nil || did != "connected already" {
			t.Fatal(did, err)
		}
		if _, err := os.Stat(calls); err == nil || !reflect.DeepEqual(after, w.snapshot()) {
			t.Error("the second time did something")
		}
		if err := Disconnect(ctx, h); err != nil {
			t.Fatal(err)
		}
		switch got, err := os.ReadFile(settings); {
		case original == "" && err == nil:
			t.Errorf("the file that the bot made is still there: %s", got)
		case original != "" && string(got) != original:
			t.Errorf("settings: %q, want %q", got, original)
		}
		if strings.Contains(w.read(filepath.Join(w.home, ".claude.json")), "wagyubot\"") {
			t.Error("still registered")
		}
	}

	// A moved program is registered anew.
	Connect(ctx, h, "/old/wagyubot")
	os.Remove(calls)
	if _, err := Connect(ctx, h, w.bot); err != nil {
		t.Fatal(err)
	}
	if got := w.read(calls); got != "mcp remove -s user wagyubot\nmcp add -s user wagyubot -- "+w.bot+" mcp\n" {
		t.Errorf("%q", got)
	}

	// The bot made the settings, and an old entry with another path leads to a second
	// setup. The rule in there is still the bot's, and goes with it.
	Disconnect(ctx, h)
	os.Remove(settings)
	os.Remove(settings + backupSuffix)
	Connect(ctx, h, "/old/wagyubot")
	Connect(ctx, h, w.bot)
	if err := Disconnect(ctx, h); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{settings, settings + backupSuffix} {
		if got, err := os.ReadFile(path); err == nil {
			t.Errorf("%s stays: %s", path, got)
		}
	}

	// A user who takes the permission away wants to be asked, also after an upgrade and
	// after the program has moved.
	Connect(ctx, h, "/old/wagyubot")
	if !strings.Contains(w.read(settings), allow) {
		t.Error("no permission")
	}
	w.write(settings, "{}\n")
	for _, bin := range []string{"/old/wagyubot", w.bot} {
		if did, err := Connect(ctx, h, bin); err != nil || w.read(settings) != "{}\n" || strings.Contains(did, "without a question") {
			t.Errorf("%s: the permission came back: %q %v", bin, did, err)
		}
	}
	Disconnect(ctx, h)

	// If the permission cannot be written, nothing is registered. The next setup would
	// take what is missing for the user's wish.
	if runtime.GOOS != "windows" {
		os.Remove(settings + backupSuffix)
		os.Chmod(filepath.Dir(settings), 0o500)
		_, err := Connect(ctx, h, w.bot)
		os.Chmod(filepath.Dir(settings), 0o700)
		if ok, _ := Connected(ctx, h, w.bot); err == nil || ok {
			t.Error("registered without the permission", err)
		}
	}

	// Nothing happens when one of the two files cannot be read.
	for _, broken := range []string{settings, filepath.Join(w.home, ".claude.json")} {
		Disconnect(ctx, h)
		os.Remove(calls)
		good, _ := os.ReadFile(broken)
		w.write(broken, "{ broken wagyubot")
		before := w.snapshot()
		if _, err := Connect(ctx, h, w.bot); err == nil {
			t.Error("connected")
		}
		if _, err := os.Stat(calls); err == nil || !reflect.DeepEqual(before, w.snapshot()) {
			t.Error("something happened", broken)
		}
		os.WriteFile(broken, good, 0o600)
	}
}

func TestFound(t *testing.T) {
	w := newWorld(t)
	if found := Found(); len(found) != 0 {
		t.Fatal(found)
	}
	if runtime.GOOS == "windows" {
		return
	}
	w.program("codex", "harness")
	// A database tool called goose is not the agent.
	w.program("goose", "harness")
	// A service does not have the user's PATH.
	for _, p := range []string{".local/bin/amp", ".nvm/versions/node/v9.1.0/bin/qwen", ".nvm/versions/node/v22.3.0/bin/qwen", ".bun/bin/gemini"} {
		path := filepath.Join(w.home, p)
		w.write(path, "#!/bin/sh\n")
		os.Chmod(path, 0o755)
	}
	os.MkdirAll(filepath.Join(w.home, ".cursor"), 0o700)
	var got []string
	for _, h := range Found() {
		got = append(got, h.ID+"="+strings.TrimPrefix(h.Path, filepath.Dir(w.home)))
	}
	want := []string{"codex=/bin/codex", "cursor=", "gemini=/home/.bun/bin/gemini", "qwen=/home/.nvm/versions/node/v22.3.0/bin/qwen", "amp=/home/.local/bin/amp"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// Many shapes of JSON: the entry goes in, nothing else changes, and taking it out
// gives back the same bytes.
func TestJSONShapes(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	space := func() string {
		return []string{"", " ", "\n", "\n  ", " // c\n", " /* c */ ", "\r\n\t"}[r.IntN(7)]
	}
	var value func(depth int) string
	object := func(depth int, keys []string) string {
		var parts []string
		for _, k := range keys {
			parts = append(parts, space()+`"`+k+`"`+space()+":"+space()+value(depth+1)+space())
		}
		s := "{" + strings.Join(parts, ",")
		if len(parts) > 0 && r.IntN(3) == 0 {
			s += ","
		}
		return s + space() + "}"
	}
	value = func(depth int) string {
		switch n := r.IntN(6); {
		case n == 0 && depth < 3:
			return object(depth, []string{"a", "b"}[:r.IntN(3)])
		case n == 1 && depth < 3:
			return "[" + space() + "1," + space() + `"x // y"` + space() + "]"
		default:
			return []string{"1", `"s, {}"`, "true", "null"}[r.IntN(4)]
		}
	}
	server := []string{"mcpServers", "wagyubot"}
	for i := range 4_000 {
		keys := []string{"k1", "k2", "k3"}[:r.IntN(4)]
		top := object(0, keys)
		if r.IntN(2) == 0 {
			in := `"mcpServers":` + space() + object(1, []string{"o1", "o2"}[:r.IntN(3)])
			sep := ""
			if len(keys) > 0 {
				sep = ","
			}
			top = "{" + space() + in + sep + top[1:]
		}
		original := []byte(space() + top + space())
		if _, err := readJSON(original, false); err != nil {
			t.Fatalf("the generator wrote a bad file: %q", original)
		}
		tb := table{path: server, set: entry("mcpServers")("/b")[0].set}
		with, err := putJSON(original, tb, false)
		if err != nil {
			t.Fatalf("%d: %v\n%q\n%q", i, err, original, with)
		}
		d, err := readJSON(with, false)
		if err != nil {
			t.Fatalf("%d: broken: %q from %q", i, with, original)
		}
		if n, _ := d.get(server...); n == nil {
			t.Fatalf("%d: the entry is missing: %q", i, with)
		}
		if again, _ := putJSON(with, tb, false); string(again) != string(with) {
			t.Fatalf("%d: not stable: %q then %q", i, with, again)
		}
		out, err := dropJSON(with, original, server, false)
		if err != nil {
			t.Fatalf("%d: %v\n%q\n%q", i, err, original, with)
		}
		// Comments and everything but spacing are exactly the user's.
		if squeeze(out) != squeeze(original) {
			t.Fatalf("%d:\n original %q\n with     %q\n out      %q", i, original, with, out)
		}
	}
}
