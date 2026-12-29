// Command source tries one news source of the folder sources and writes its sample. It
// is a tool for whoever adds or reviews a source, and no part of the program.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/fluffypony/wagyubot/internal/news"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "use: go run ./cmd/source sources/NAME.toml")
		os.Exit(2)
	}
	if err := news.Check(context.Background(), os.Args[1], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
