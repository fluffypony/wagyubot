// Package mcp gives an AI agent its tools: it can see everything that the bot does,
// and it can hold the bot back.
package mcp

import "context"

// Options say which bot to use.
type Options struct {
	Version string
	Dir     string
	Port    int
	// Start starts the bot if it does not run, and returns once it answers.
	Start func(ctx context.Context) error
}

// Serve answers on standard input and output until the harness closes them.
func Serve(ctx context.Context, o Options) error { return nil }
