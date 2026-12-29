// Package wagyubot holds the licence of this program and those of the code that it is
// built with. They ask to come with the program: "wagyubot licences" prints them.
package wagyubot

import _ "embed"

// Own is the licence of WagyuBot.
//
//go:embed LICENSE
var Own string

// Others are the licences of the libraries in it. "go run ./cmd/release licences" writes
// the file, and a test fails when it is old.
//
//go:embed THIRD-PARTY.txt
var Others string
