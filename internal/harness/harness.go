// Package harness finds the AI agents on this computer, connects them to the bot, and
// starts them when the bot needs judgement.
package harness

import "context"

// Harness is one program that runs AI agents.
type Harness struct {
	ID   string // claude, codex, opencode, cursor, ...
	Name string // for people: Claude Code
	Path string // the program, or "" if it has none
	// Wakes says whether the bot can start it by itself.
	Wakes bool
}

// Found lists the harnesses on this computer.
func Found() []Harness { return nil }

// Connect registers the bot's MCP server, "bin mcp", with a harness. It may be called
// again at any time. The text says what it changed.
func Connect(ctx context.Context, h Harness, bin string) (string, error) { return "", nil }

// Connected says whether the harness would start this very program.
func Connected(ctx context.Context, h Harness, bin string) (bool, error) { return false, nil }

// Disconnect takes the registration away.
func Disconnect(ctx context.Context, h Harness) error { return nil }

// Wake starts one unattended run that looks after the bot, and returns when it is
// over. The run can use the bot's MCP tools and a web search, and nothing else. dir is
// the bot's directory.
func Wake(ctx context.Context, h Harness, bin, dir, reason string) error { return nil }
