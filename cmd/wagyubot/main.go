// WagyuBot quotes HXMR, Wagyu's Monero market on Hyperliquid, and hedges what it buys.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/fluffypony/wagyubot/internal/api"
	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/web"
)

// version is set when a release is built.
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	dir := os.Getenv("WAGYUBOT_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(home, ".wagyubot")
	}
	port := api.Port
	if p, err := strconv.Atoi(os.Getenv("WAGYUBOT_PORT")); err == nil {
		port = p
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return fmt.Errorf("WagyuBot runs already, or another program uses port %d: %w", port, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	b, err := bot.New(bot.Options{Version: version, Dir: dir})
	if err != nil {
		return err
	}
	s, err := api.New(b, dir, port, web.Site())
	if err != nil {
		return err
	}
	go func() {
		if err := s.Serve(ctx, l); err != nil {
			slog.Error("the local web server ended", "err", err)
			stop()
		}
	}()
	return b.Run(ctx)
}
