package feed

// What Hyperliquid's WebSocket is asked and what it says. The browser build of the
// bot has its own socket, and shares this with the program.

import (
	"encoding/json"
	"log/slog"

	"github.com/fluffypony/wagyubot/internal/core"
)

// Subscriptions asks for both books, trades and funding, the transfers of the watched
// accounts and, when user is set, that account's own orders, fills and funding.
func Subscriptions(user string, watched []string) []any {
	var out []any
	for _, c := range []string{core.HXMR, core.XMR} {
		out = append(out, sub("type", "l2", "c", c), sub("type", "bbo", "coin", c), sub("type", "trades", "coin", c), sub("type", "activeAssetCtx", "coin", c))
	}
	for _, a := range watched {
		out = append(out, sub("type", "userNonFundingLedgerUpdates", "user", a))
	}
	if user != "" {
		out = append(out, sub("type", "orderUpdates", "user", user), sub("type", "userFills", "user", user), sub("type", "userFundings", "user", user))
	}
	return out
}

func sub(kv ...string) any {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return map[string]any{"method": "subscribe", "subscription": m}
}

// Split takes one message from Hyperliquid's WebSocket apart. It returns "" for
// what carries no data.
func Split(msg []byte) (string, json.RawMessage) {
	var m struct {
		Channel string
		Data    json.RawMessage
	}
	if json.Unmarshal(msg, &m) != nil {
		return "", nil
	}
	switch m.Channel {
	case "pong", "subscriptionResponse":
		return "", nil
	case "error":
		slog.Error("hyperliquid feed error", "msg", string(m.Data))
		return "", nil
	}
	return "hl." + m.Channel, m.Data
}
