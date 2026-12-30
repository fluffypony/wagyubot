# Install WagyuBot

You are an AI agent, and your user has asked you to install WagyuBot. If you are a human, see https://wagyubot.com/guide.

WagyuBot is a rules-based trader for Wagyu's Monero token HXMR on Hyperliquid. It runs locally, and starts out trading with play money, so it can be installed without signing up for anything and without risking any money.

## 1. Run the installer

On macOS or Linux:

```sh
curl -fsSL https://wagyubot.com/install.sh | sh
```

On Windows, in PowerShell:

```powershell
irm https://wagyubot.com/install.ps1 | iex
```

The script downloads a single executable, verifies its SHA-256 hash, installs it into `~/.local/bin` (or `%LOCALAPPDATA%\Programs\wagyubot` on Windows), adds that folder to the user's PATH and then runs `wagyubot setup`, which launches the bot in the background and integrates it with any detected AI tools. This does not require `sudo` or admin privileges. You can inspect the script before running it. The source code is at https://github.com/fluffypony/wagyubot.

In Claude Code, setup also adds a rule to `~/.claude/settings.json` that allows the bot's eight tools without asking each time, so you can observe it, evaluate its news, and pause it for a period of time, but not begin real-money trading or increase its risk. You should inform your user about this settings rule, which they can remove if they prefer to be prompted for these actions. Future updates will respect a user's removal.

In Codex, setup sets `approval_mode = "approve"` in `~/.codex/config.toml` for the four tools that write something: `judge_news`, `forecast`, `limit` and `report`. Tell your user about this too. Each later `setup` or `upgrade` sets it again.

If you are running in an environment without internet access or the ability to write to the user's home directory, ask the user for permission or for them to run the command.

## 2. Check that it runs

If you are in a shell session that predates the installation, you will have to use the full path to the command:

```sh
~/.local/bin/wagyubot status
~/.local/bin/wagyubot doctor
```

On Windows, in PowerShell:

```powershell
& "$env:LOCALAPPDATA\Programs\wagyubot\wagyubot.exe" status
& "$env:LOCALAPPDATA\Programs\wagyubot\wagyubot.exe" doctor
```

You can use the `status` command to find out what the bot is doing. (Shortly after installation, it might still be starting up, which takes under a minute.) You can use the `doctor` command to verify network connectivity, correct system time, the background service and integrations with AI tools and to get instructions for resolving any issues. If there are warnings about AI tools that the user doesn't use, you can ignore them.

## 3. Connect yourself

Check whether your own agent's name is listed on the "Agents" line in the output of the installer. If it is, then the `wagyubot` MCP server and `wagyubot-supervise` skill have been registered for your use, although many tools only make these available in new sessions.

If your agent is not listed, register an MCP server in your configuration that invokes the `wagyubot` executable (with full path) with the single argument `mcp`. This is a local program, so you have to run on the same computer as the bot.

## 4. Tell the user

- WagyuBot will now be trading using play money, based on live market data.
- `wagyubot` opens the dashboard.
- In a new session they can ask you: "How is my WagyuBot doing?"
- Before they put money in, you can check for them that the program is built from its public source and what that source does. The procedure is https://github.com/fluffypony/wagyubot/blob/main/CHECK.md.
- If your user wants WagyuBot to be able to launch you in response to alerts or news stories that require your judgment, and for daily reports (which will consume their agent subscription or API usage), run `wagyubot agent claude` (replacing `claude` with `codex` or `opencode` as appropriate).

## What you must not do

Do not enable real-money trading. This is something that your user should do themselves on the dashboard once they have observed the bot in action for at least a week. Never request private keys or recovery phrases or attempt to read the contents of `~/.wagyubot`.

Do not modify WagyuBot's trading budget, risk parameters, news settings or calls for Monero without being asked to do so by your user. The same is true of `wagyubot stop`, `start`, `clear`, `upgrade` and `uninstall`. Add `--yes` to a command only if your user has agreed to that exact change.

## Remove it

```sh
~/.local/bin/wagyubot uninstall
```

On Windows, in PowerShell:

```powershell
& "$env:LOCALAPPDATA\Programs\wagyubot\wagyubot.exe" uninstall
```

This will uninstall the executable, the background service and integrations with AI tools, but will retain the bot's data in `~/.wagyubot`. It refuses while the bot has HXMR or orders at Hyperliquid, or while a swap at Wagyu has not ended.

If the bot is set to real money, its key stays in that folder and remains valid at Hyperliquid until it expires. After the uninstall has succeeded, tell your user to revoke it on Hyperliquid's API page. Use `--purge`, which deletes all of the bot's data, only if your user asks for it.
