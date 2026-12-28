# WagyuBot

WagyuBot makes a market in HXMR, the Wagyu Monero token on Hyperliquid. It quotes around HXMR/USDC, hedges the resulting inventory with a short in the XMR perp and pockets the spread. It runs locally as a single binary and starts with paper money.

It is overseen by AI agents. These agents, using eight MCP tools and a skill, can describe the bot's behaviour, evaluate the news, make forecasts with paper money and restrain the bot, but they are never allowed to increase the risk, sell or go live.

https://wagyubot.com is the website. https://wagyubot.com/guide documents how to use the bot.

## Install

```sh
curl -fsSL https://wagyubot.com/install.sh | sh
```

On Windows, run `irm https://wagyubot.com/install.ps1 | iex` in PowerShell.

## How it is built

The engine runs in a single goroutine. It processes events (market data, fills, issuer transfers and time) serially, so replaying market data produces deterministic output. The strategy code is shared between the live account, the paper account and the seven copies that test other distances.

- `internal/market` transforms events into the minimal state used by the strategy.
- `internal/strategy` is a pure function that produces the target orders.
- `internal/engine` manages the traders, the different distances and the kill switches.
- `internal/risk` contains the kill switches. They are implemented in code and no text from outside reaches them.
- `internal/live` and `internal/paper` are account backends.
- `internal/feed`, `internal/hl` and `internal/news` are external integrations.
- `internal/bot` is the running program and the permissions of each caller. `internal/api` and `internal/web` are the dashboard.
- `internal/mcp`, `internal/skill` and `internal/harness` are AI agent integrations.
- `internal/service`, `internal/awake`, `internal/notify` and `internal/release` are operating system integrations.
- `cmd/wagyubot` is the program.
- `site` is the website.

## Work on it

Go 1.27 and (for the website) Node 22 are required.

```sh
go test ./...
go run ./cmd/demo
WAGYUBOT_DIR=/tmp/wagyubot WAGYUBOT_PORT=12000 go run ./cmd/wagyubot run
```

To demo all the states of the dashboard without a live bot, go to http://127.0.0.1:11900/scenes. The final command will run a paper bot alongside your installation. Tests do not interact with a real exchange; `internal/fakehl` implements a minimal Hyperliquid that verifies signatures but can drop responses and disconnect.

`cmd/lab` will backtest the engine against market data with a paper account per configuration. This is used to generate the stats for the website.

## Release

The release signing key is not included, but is required to update installed binaries. Make sure you have it stored securely.

```sh
WAGYUBOT_RELEASE_KEY=<key file> go run ./cmd/release -version 1.2.3 <release folder>
node site/build.mjs <release folder> <new folder>
npx wrangler deploy --config site/wrangler.jsonc --assets <new folder>
```
