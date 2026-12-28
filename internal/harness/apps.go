package harness

import (
	"os"
	"path/filepath"
	"runtime"
)

// app is what there is to know about one harness.
type app struct {
	id, name string
	programs []string
	// folders are those of a harness that need not have a program; its presence is
	// enough.
	folders func() []string
	// needs is a folder that must be there too, for a program with a common name.
	needs func() string
	wakes bool
	// file is its settings file, and server the entry for "bin mcp" in it.
	file   func() string
	format format
	server func(bin string) []table
	// note is what the user has to do after a change.
	note string
}

type format int

const (
	jsonFile format = iota
	json5File
	tomlFile
	yamlFile
)

// table is one object or table in a settings file: set is what it must hold, add
// what it gets only when it is new, so that a choice of the user stays.
type table struct {
	path []string
	set  object
	add  object
}

const serverName = "wagyubot"

var serverArgs = []string{"mcp"}

// writes are the tools that are not read-only. Codex asks before each of them, and
// cancels the call when nobody can answer.
var writes = []string{"judge_news", "forecast", "limit", "report"}

// entry is the usual shape: a command and its arguments under top.
func entry(top string, add ...field) func(string) []table {
	return func(bin string) []table {
		return []table{{path: []string{top, serverName}, set: object{{"command", bin}, {"args", serverArgs}}, add: add}}
	}
}

// typed is the same for those that want to be told the transport.
func typed(top, kind string, add ...field) func(string) []table {
	return func(bin string) []table {
		return []table{{path: []string{top, serverName}, set: object{{"type", kind}, {"command", bin}, {"args", serverArgs}}, add: add}}
	}
}

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

// inHome is a path below the home directory.
func inHome(path ...string) string { return filepath.Join(append([]string{home()}, path...)...) }

// env is a variable, or a default below the home directory.
func env(name string, path ...string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return inHome(path...)
}

// xdg is where programs keep their settings on Linux, and many on macOS too.
func xdg(path ...string) string {
	return filepath.Join(append([]string{env("XDG_CONFIG_HOME", ".config")}, path...)...)
}

// roaming is where desktop programs keep them.
func roaming(path ...string) string {
	var base string
	switch runtime.GOOS {
	case "windows":
		base = env("APPDATA", "AppData", "Roaming")
	case "darwin":
		base = inHome("Library", "Application Support")
	default:
		base = env("XDG_CONFIG_HOME", ".config")
	}
	return filepath.Join(append([]string{base}, path...)...)
}

// dotConfig is ~/.config on macOS and Linux, and %APPDATA% on Windows.
func dotConfig(path ...string) string {
	if runtime.GOOS == "windows" {
		return roaming(path...)
	}
	return xdg(path...)
}

// firstThere is the first of the files that exists, else the last one.
func firstThere(paths ...string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return paths[len(paths)-1]
}

func claudeDir() string { return env("CLAUDE_CONFIG_DIR", ".claude") }

// claudeFile holds Claude Code's servers. Its own command writes it.
func claudeFile() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, ".claude.json")
	}
	return inHome(".claude.json")
}

func codexDir() string { return env("CODEX_HOME", ".codex") }

func openCodeFile() string {
	return firstThere(xdg("opencode", "opencode.jsonc"), xdg("opencode", "opencode.json"))
}

func copilotFile() string { return filepath.Join(env("COPILOT_HOME", ".copilot"), "mcp-config.json") }

var copilot = typed("mcpServers", "local", field{"tools", []string{"*"}})

var apps = []app{
	{id: "claude", name: "Claude Code", programs: []string{"claude"}, wakes: true,
		file: claudeFile, server: entry("mcpServers")},
	{id: "codex", name: "Codex", programs: []string{"codex"}, wakes: true,
		file: func() string { return filepath.Join(codexDir(), "config.toml") }, format: tomlFile,
		server: func(bin string) []table {
			t := entry("mcp_servers")(bin)
			for _, tool := range writes {
				t = append(t, table{path: []string{"mcp_servers", serverName, "tools", tool}, set: object{{"approval_mode", "approve"}}})
			}
			return t
		}},
	// Its entry depends on the version; see opencode.go.
	{id: "opencode", name: "OpenCode", programs: []string{"opencode"}, wakes: true, file: openCodeFile},
	{id: "cursor", name: "Cursor", programs: []string{"cursor-agent"},
		folders: func() []string { return []string{inHome(".cursor")} },
		file:    func() string { return inHome(".cursor", "mcp.json") }, server: entry("mcpServers")},
	{id: "claude-desktop", name: "Claude Desktop", note: "Restart Claude Desktop to see it.",
		folders: func() []string { return []string{roaming("Claude")} },
		file:    func() string { return roaming("Claude", "claude_desktop_config.json") }, server: entry("mcpServers")},
	{id: "zed", name: "Zed", programs: []string{"zed"},
		folders: func() []string { return []string{dotConfig(zedName())} },
		file:    func() string { return dotConfig(zedName(), "settings.json") },
		server:  entry("context_servers", field{"env", object{}})},
	{id: "vscode", name: "VS Code", programs: []string{"code"},
		folders: func() []string { return []string{roaming("Code", "User")} },
		file:    copilotFile, server: copilot},
	{id: "gemini", name: "Gemini CLI", programs: []string{"gemini"},
		file: func() string { return inHome(".gemini", "settings.json") }, server: entry("mcpServers")},
	{id: "antigravity", name: "Antigravity", programs: []string{"agy"},
		file: func() string { return inHome(".gemini", "config", "mcp_config.json") }, server: entry("mcpServers")},
	{id: "copilot", name: "Copilot CLI", programs: []string{"copilot"}, file: copilotFile, server: copilot},
	{id: "qwen", name: "Qwen Code", programs: []string{"qwen"},
		file: func() string { return inHome(".qwen", "settings.json") }, server: entry("mcpServers")},
	{id: "amp", name: "Amp", programs: []string{"amp"},
		file: func() string {
			if f := os.Getenv("AMP_SETTINGS_FILE"); f != "" {
				return f
			}
			return firstThere(xdg("amp", "settings.jsonc"), xdg("amp", "settings.json"))
		}, server: entry("amp.mcpServers")},
	{id: "goose", name: "Goose", programs: []string{"goose"},
		// A database tool is called goose too.
		needs: gooseDir, format: yamlFile,
		file: func() string { return filepath.Join(gooseDir(), "config.yaml") },
		server: func(bin string) []table {
			return []table{{path: []string{"extensions", serverName},
				set: object{{"type", "stdio"}, {"name", serverName}, {"cmd", bin}, {"args", serverArgs}},
				add: object{{"enabled", true}, {"timeout", 300}}}}
		}},
	{id: "droid", name: "Factory Droid", programs: []string{"droid"},
		file: func() string { return inHome(".factory", "mcp.json") }, server: typed("mcpServers", "stdio", field{"disabled", false})},
	{id: "kiro", name: "Kiro", programs: []string{"kiro-cli", "kiro"},
		file: func() string { return inHome(".kiro", "settings", "mcp.json") }, server: entry("mcpServers")},
	{id: "cline", name: "Cline", programs: []string{"cline"},
		file: func() string {
			return env("CLINE_MCP_SETTINGS_PATH", ".cline", "data", "settings", "cline_mcp_settings.json")
		}, server: entry("mcpServers")},
	{id: "devin", name: "Devin", programs: []string{"devin"},
		file: func() string { return dotConfig("devin", "mcp_config.json") }, server: entry("mcpServers")},
	{id: "grok", name: "Grok Build", programs: []string{"grok"}, format: tomlFile,
		file: func() string { return inHome(".grok", "config.toml") }, server: entry("mcp_servers")},
	{id: "hermes", name: "Hermes", programs: []string{"hermes"}, format: yamlFile,
		file:   func() string { return filepath.Join(env("HERMES_HOME", ".hermes"), "config.yaml") },
		server: entry("mcp_servers")},
	{id: "openclaw", name: "OpenClaw", programs: []string{"openclaw"}, format: json5File,
		file: func() string { return env("OPENCLAW_CONFIG_PATH", ".openclaw", "openclaw.json") },
		server: func(bin string) []table {
			return []table{{path: []string{"mcp", "servers", serverName}, set: object{{"command", bin}, {"args", serverArgs}}}}
		}},
}

func zedName() string {
	if runtime.GOOS == "windows" {
		return "Zed"
	}
	return "zed"
}

func gooseDir() string {
	if runtime.GOOS == "windows" {
		return roaming("Block", "goose", "config")
	}
	return xdg("goose")
}
