# Add a news source

The bot reacts to news only if two different publishers report the same kind of event within six hours. Because any of the publishers in this folder can be used to corroborate a piece of news, adding a new one must be done carefully.

## What makes a good source

The site should be run by the subject of the news itself or by a publisher or known analyst who signs their content, should not be owned by any existing publisher (publishers with the same owner are considered to be one publisher), should have a feed or page that anyone can read without a key and should generally be timely in reporting news related to Monero, Hyperliquid or Wagyu.

## The two files

Add the publisher to `publishers.toml`, if its owner isn't listed yet:

```toml
[coingape]
name = "CoinGape"
voice = "press"
hosts = ["coingape.com"]
```

Use `official` for the subject of the news itself, `press` for a publisher or known analyst who signs their content and `rumour` for anything else. The bot will display the content of rumours but they will never be considered one of the two publishers. For `official` publishers, also set `about` to the name of the subject of the news, adding it to the list in `internal/news/sources_test.go` if necessary. If multiple publishers are hosted on the same host (such as t.me), also include the path (such as `t.me/s/wublockchainenglish`). An `official` publisher must include the paths of their posts, such as `www.kucoin.com/announcement`, since other people may post in other locations on the site.

The bot also looks for these names inside articles, because an article that names another publisher as its source isn't a second report. If the name is an ordinary word too, such as Decrypt, add `word = true`.

Add `NAME.toml`, including a comment describing the source:

```toml
# CoinGape's news.
publisher = "coingape"
every = "5m"
url = "https://coingape.com/feed/"
format = "feed"
```

Use `feed` for RSS/Atom, `telegram` for the `t.me/s/` page of a public channel, `statuspage` for the list of incidents on a status page or `json` with a `[json]` table specifying the location of items (see `binance.toml` for an example). Set `every` to a duration between `1m` and `1h`. Each additional source from a publisher must have a distinct `name`, starting with the publisher name, such as `KuCoin notices`.

In the `[json]` section, fields must be indicated by their keys and numbers separated by dots, with a `*` for each item in a list. The `link` must be either a field or a pattern such as `https://www.example.com/a/{id}`. The `time` must be in milliseconds or RFC 3339.

## Try it

```sh
go run ./cmd/source sources/coingape.toml
go test -short ./internal/news/
```

Use the first command to fetch the source twice, display how the bot will interpret the items and save a short sample to `testdata/`. Commit the sample. Use the second command to validate all files. If anything is missing, it will tell you what to do.

## What a reviewer looks at

- Who can post there. A forum or a channel where anyone writes is a rumour.
- Who owns it. A new owner is a new voice that can help to confirm a false story.
- How often the site lets us ask.
- Which host each user's computer will ask. That host sees the user's IP address.

Run the tool from `main`, never from the branch of a pull request. Check out `main`, copy over the new `.toml` files and the publisher's entry, and run it there.
