// Package sources holds the files that say what news the bot reads and whom it listens
// to. They are built into the program. README.md says how to add one.
package sources

import "embed"

// Files are publishers.toml and one file for each source. The samples in testdata are
// for the tests alone.
//
//go:embed *.toml
var Files embed.FS
