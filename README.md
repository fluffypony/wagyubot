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
- `internal/feed` and `internal/hl` are external integrations.
- `internal/news` consumes the news sources in the `sources` directory and decides when two publishers are reporting on the same event.
- `internal/wagyu` communicates with Wagyu. `internal/drain` is a user of `internal/wagyu` which turns a user's coins into money for the bot, and HXMR into Monero. Only a human can start a swap, from the dashboard.
- `internal/outside` implements all access to the internet in the codebase. The hosts that it communicates with are specified either here or by the package that uses it.
- `internal/tape` is a playback library for historical market data. It's used in `cmd/lab` and on [the website page](https://wagyubot.com/try) where a user can run the bot in their browser. The code for that page lives in `cmd/web`, and it's a WebAssembly build of this engine.
- `cmd/source` is for testing a news source against the live website, before contributing it.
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

To demo all the states of the dashboard without a live bot, go to http://127.0.0.1:11900/scenes. The final command will run a paper bot alongside your installation. No test contacts the real Hyperliquid or Wagyu. The tests use a small Hyperliquid implementation which validates signatures and drops responses or disconnects (`internal/fakehl`) and a Wagyu implementation which doesn't transfer any funds (`internal/fakewagyu`).

`cmd/lab` will backtest the engine against market data with a paper account per configuration. This is used to generate the stats for the website. The commands to fetch the data are in `cmd/lab/archive.sql`.

## Check it

[CHECK.md](CHECK.md) contains instructions for an AI agent to build a released program from its tag, compare the built version against the installed version byte-for-byte and discover what the code does with keys and funds. WagyuBot has not been audited, and it has not traded real money yet.

## Release

Programs are built for release from their tag in a clean checkout. The command to build for release verifies this. Releases are signed with a key which is not in this repository. All deployed versions of the bot will only accept updates signed with this key, and if it's lost then no updates will be possible.

```sh
git tag v1.2.3
WAGYUBOT_RELEASE_KEY=<key file> go run ./cmd/release -version 1.2.3 <release folder>
node site/build.mjs <release folder> <new folder>
npx wrangler deploy --config site/wrangler.jsonc --assets <new folder>
git push origin v1.2.3
```

## Licence

This software is released under a BSD 3-clause licence, which can be found in [LICENSE](LICENSE).

Data for the recorded day on the website (`site/src/try/day.bin`), for the prices in the graph of 26 November and the returns of real accounts (`site/src/data.js`), and for the first estimates of the seven distances (`internal/engine/ladder.go`), is from [Reservoir](https://huggingface.co/datasets/Hydromancer/hyperliquid-reservoir) by [Hydromancer](https://hydromancer.xyz), licensed under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). We used this data to get HXMR trades and calculate the price of Monero every second and the returns of the accounts.
