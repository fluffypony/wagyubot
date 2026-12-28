package news

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/mmcdole/gofeed"
	"golang.org/x/net/html"
)

// source is one place that reports. Its tier is fixed here and by nothing else.
type source struct {
	name  string
	tier  int
	every time.Duration
	url   string
	// about names what the source is about when its texts do not say it.
	about    string
	rounds   bool // gives rounded times for older items
	removals bool // an exchange's own notices, which say when a coin leaves it
	read     func(body []byte, now time.Time) ([]item, error)
	// flag is for a machine-readable state. It returns what is closed, or "".
	flag func(body []byte) (string, error)
}

const (
	minute = time.Minute
	google = "https://news.google.com/rss/search?hl=en-US&gl=US&ceid=US:en&q="
)

// Wagyu's bridge, notice and status page, and the wallets that hold the reserve,
// are watched by the engine's feeds, not here.
var sources = []source{
	{name: "Binance", tier: bot.Official, every: minute, removals: true, read: binance,
		url: "https://www.binance.com/bapi/composite/v1/public/cms/article/list/query?type=1&catalogId=161&pageNo=1&pageSize=20"},
	{name: "Bybit", tier: bot.Official, every: minute, about: "Bybit", removals: true, read: bybit,
		url: "https://api.bybit.com/v5/announcements/index?locale=en-US&type=delistings&limit=20"},
	{name: "KuCoin", tier: bot.Official, every: minute, about: "KuCoin", removals: true, read: kucoin,
		url: "https://api.kucoin.com/api/v3/announcements?annType=delistings&lang=en_US&pageSize=20"},
	{name: "HTX", tier: bot.Official, every: 2 * minute, flag: htx,
		url: "https://api.huobi.pro/v2/reference/currencies?currency=xmr"},
	{name: "HTX notices", tier: bot.Official, every: 2 * minute, about: "HTX", removals: true, read: htxNotices,
		url: "https://www.htx.com/-/x/support/public/getList/v2?language=en-us&page=1&limit=20&oneLevelId=360000031902&twoLevelId=360000039481"},
	{name: "Bitfinex", tier: bot.Official, every: 2 * minute, flag: bitfinex,
		url: "https://api-pub.bitfinex.com/v2/conf/pub:info:tx:status"},
	{name: "Bitfinex notices", tier: bot.Official, every: 2 * minute, about: "Bitfinex", removals: true, read: bitfinexNotices,
		url: "https://api-pub.bitfinex.com/v2/posts/hist?type=1&limit=20"},
	{name: "Kraken", tier: bot.Official, every: minute, flag: krakenAsset,
		url: "https://api.kraken.com/0/public/Assets?asset=XMR"},
	{name: "Kraken status", tier: bot.Official, every: minute, about: "Kraken", read: krakenStatus,
		url: "https://status.kraken.com/api/v2/incidents.json"},
	{name: "Monero releases", tier: bot.Official, every: 10 * minute, about: "Monero release", read: syndicated,
		url: "https://github.com/monero-project/monero/releases.atom"},
	{name: "Monero blog", tier: bot.Official, every: 10 * minute, about: "Monero", read: syndicated,
		url: "https://www.getmonero.org/feed.xml"},
	{name: "Hyperliquid", tier: bot.Official, every: minute, about: "Hyperliquid", read: telegram,
		url: "https://t.me/s/hyperliquid_announcements"},
	{name: "Federal Reserve", tier: bot.Official, every: time.Minute / 2, read: fed},

	{name: "CoinDesk", tier: bot.Press, every: 5 * minute, read: syndicated, url: "https://www.coindesk.com/arc/outboundfeeds/rss/"},
	{name: "The Block", tier: bot.Press, every: 2 * minute, read: syndicated, url: "https://www.theblock.co/rss.xml"},
	{name: "Cointelegraph", tier: bot.Press, every: 5 * minute, read: syndicated, url: "https://cointelegraph.com/rss"},
	{name: "Decrypt", tier: bot.Press, every: 5 * minute, read: syndicated, url: "https://decrypt.co/feed"},
	{name: "ZachXBT", tier: bot.Press, every: 2 * minute, read: telegram, url: "https://t.me/s/investigations"},

	{name: "Google News Monero", tier: bot.Rumour, every: 10 * minute, rounds: true, read: headlines,
		url: google + "Monero+OR+XMR+when:2d"},
	{name: "Google News Hyperliquid", tier: bot.Rumour, every: 10 * minute, rounds: true, read: headlines,
		url: google + "Hyperliquid+when:1d"},
	{name: "Google News Wagyu", tier: bot.Rumour, every: 10 * minute, rounds: true, read: headlines,
		url: google + "Wagyu+Monero+OR+Wagyu+Hyperliquid+OR+HXMR+when:7d"},
	{name: "monero.town", tier: bot.Rumour, every: 5 * minute, read: headlines,
		url: "https://monero.town/feeds/c/monero.xml?sort=New"},
}

// syndicated reads RSS and Atom.
func syndicated(body []byte, _ time.Time) ([]item, error) {
	f, err := gofeed.NewParser().Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// None of these sources writes JSON: an answer like {} is no feed.
	if f.FeedType == "json" {
		return nil, errors.New("not RSS or Atom: the format may have changed")
	}
	out := make([]item, 0, len(f.Items))
	for _, e := range f.Items {
		it := item{guid: e.GUID, title: oneLine(e.Title), url: e.Link}
		if it.guid == "" {
			it.guid = e.Link + e.Title
		}
		lead := e.Description
		if lead == "" {
			lead = e.Content
		}
		it.body = text(lead)
		if t := e.PublishedParsed; t != nil {
			it.at = *t
		} else if t := e.UpdatedParsed; t != nil {
			it.at = *t
		}
		out = append(out, it)
	}
	return out, nil
}

// headlines reads a feed of rumours, where only the title counts: the lines under
// it are written by anybody.
func headlines(body []byte, now time.Time) ([]item, error) {
	items, err := syndicated(body, now)
	for i := range items {
		items[i].body = ""
	}
	return items, err
}

func oneLine(markup string) string { return strings.ReplaceAll(text(markup), "\n", " ") }

func binance(body []byte, _ time.Time) ([]item, error) {
	var v struct {
		Data struct {
			Catalogs []struct {
				Articles []struct {
					Code        string `json:"code"`
					Title       string `json:"title"`
					ReleaseDate int64  `json:"releaseDate"`
				} `json:"articles"`
			} `json:"catalogs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var out []item
	for _, c := range v.Data.Catalogs {
		for _, a := range c.Articles {
			out = append(out, item{guid: a.Code, title: oneLine(a.Title), at: millis(a.ReleaseDate),
				url: "https://www.binance.com/en/support/announcement/" + a.Code})
		}
	}
	return out, some(out)
}

func bybit(body []byte, _ time.Time) ([]item, error) {
	var v struct {
		Result struct {
			List []struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				URL         string `json:"url"`
				PublishTime int64  `json:"publishTime"`
			} `json:"list"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var out []item
	for _, a := range v.Result.List {
		out = append(out, item{guid: a.URL, title: oneLine(a.Title), body: text(a.Description), url: a.URL, at: millis(a.PublishTime)})
	}
	return out, some(out)
}

func kucoin(body []byte, _ time.Time) ([]item, error) {
	var v struct {
		Data struct {
			Items []struct {
				Title string `json:"annTitle"`
				Desc  string `json:"annDesc"`
				URL   string `json:"annUrl"`
				Time  int64  `json:"cTime"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var out []item
	for _, a := range v.Data.Items {
		out = append(out, item{guid: a.URL, title: oneLine(a.Title), body: text(a.Desc), url: a.URL, at: millis(a.Time)})
	}
	return out, some(out)
}

func htxNotices(body []byte, _ time.Time) ([]item, error) {
	var v struct {
		Data struct {
			List []struct {
				ID    int64  `json:"id"`
				Title string `json:"title"`
				Time  int64  `json:"showTime"`
			} `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var out []item
	for _, a := range v.Data.List {
		id := strconv.FormatInt(a.ID, 10)
		out = append(out, item{guid: id, title: oneLine(a.Title), url: "https://www.htx.com/support/" + id, at: millis(a.Time)})
	}
	return out, some(out)
}

// bitfinexNotices reads the exchange's posts: lists of the number, the time, nothing, the
// title and the text.
func bitfinexNotices(body []byte, _ time.Time) ([]item, error) {
	var v [][]any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var out []item
	for _, p := range v {
		if len(p) < 5 {
			continue
		}
		id, _ := p[0].(float64)
		at, _ := p[1].(float64)
		title, _ := p[3].(string)
		post, _ := p[4].(string)
		if id == 0 || title == "" {
			continue
		}
		it := item{guid: strconv.Itoa(int(id)), title: oneLine(title), body: text(post), at: millis(int64(at)), url: "https://www.bitfinex.com/posts/" + strconv.Itoa(int(id))}
		// Its titles say that tokens go, but not which.
		for _, s := range sentences(it.body) {
			if gone.MatchString(s) {
				it.title += ". " + s
				break
			}
		}
		out = append(out, it)
	}
	return out, some(out)
}

var gone = regexp.MustCompile(`(?i)^the following (?:tokens?|assets?|coins?) (?:are to|will) be delisted: `)

func millis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// some makes an empty list an error where a source always has something: it then
// means that the source changed its format.
func some(items []item) error {
	if len(items) == 0 {
		return errors.New("nothing to read: the format may have changed")
	}
	return nil
}

func krakenStatus(body []byte, _ time.Time) ([]item, error) {
	var v struct {
		Incidents []struct {
			ID         string    `json:"id"`
			Name       string    `json:"name"`
			Created    time.Time `json:"created_at"`
			Link       string    `json:"shortlink"`
			Components []struct {
				Name string `json:"name"`
			} `json:"components"`
			Updates []struct {
				Body string `json:"body"`
			} `json:"incident_updates"`
		} `json:"incidents"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var out []item
	names := re(`{xmr}`)
	for _, in := range v.Incidents {
		title, all := oneLine(in.Name), in.Name
		var updates []string
		for _, u := range in.Updates {
			updates = append(updates, text(u.Body))
		}
		slices.Reverse(updates) // the first report says what happened
		for _, c := range in.Components {
			all += " " + c.Name
		}
		all += " " + strings.Join(updates, " ")
		if !names.MatchString(all) {
			continue
		}
		if !names.MatchString(title) {
			title = "Monero: " + title
		}
		out = append(out, item{guid: in.ID, title: title, body: strings.Join(updates, "\n"), url: in.Link, at: in.Created})
	}
	if len(v.Incidents) == 0 {
		return nil, errors.New("no incidents at all: the format may have changed")
	}
	return out, nil
}

// telegram reads the public page of a channel.
func telegram(body []byte, _ time.Time) ([]item, error) {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var out []item
	for n := range doc.Descendants() {
		post := attr(n, "data-post")
		if post == "" {
			continue
		}
		it := item{guid: post, url: "https://t.me/" + post}
		for c := range n.Descendants() {
			switch {
			case hasClass(c, "js-message_text"):
				var b bytes.Buffer
				if err := html.Render(&b, c); err != nil {
					return nil, err
				}
				it.body = text(b.String())
			case c.Data == "time" && attr(c, "datetime") != "":
				it.at, _ = time.Parse(time.RFC3339, attr(c, "datetime"))
			}
		}
		if it.body != "" {
			out = append(out, it)
		}
	}
	return out, some(out)
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	return slices.Contains(strings.Fields(attr(n, "class")), class)
}

func closedParts(deposit, withdraw bool) string {
	switch {
	case deposit && withdraw:
		return "deposits and withdrawals"
	case deposit:
		return "deposits"
	case withdraw:
		return "withdrawals"
	}
	return ""
}

func htx(body []byte) (string, error) {
	var v struct {
		Data []struct {
			Chains []struct {
				Deposit  string `json:"depositStatus"`
				Withdraw string `json:"withdrawStatus"`
			} `json:"chains"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", err
	}
	if len(v.Data) == 0 || len(v.Data[0].Chains) == 0 {
		return "", errors.New("no Monero in the answer")
	}
	c := v.Data[0].Chains[0]
	if c.Deposit == "" || c.Withdraw == "" {
		return "", errors.New("no deposit and withdrawal state in the answer")
	}
	return closedParts(c.Deposit != "allowed", c.Withdraw != "allowed"), nil
}

func bitfinex(body []byte) (string, error) {
	var v [][][]any
	if err := json.Unmarshal(body, &v); err != nil {
		return "", err
	}
	for _, list := range v {
		for _, row := range list {
			if len(row) > 2 && row[0] == "MONERO" {
				return closedParts(row[1] == 0.0, row[2] == 0.0), nil
			}
		}
	}
	return "", errors.New("no Monero in the answer")
}

func krakenAsset(body []byte) (string, error) {
	var v struct {
		Result map[string]struct {
			Status string `json:"status"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", err
	}
	switch status := v.Result["XXMR"].Status; status {
	case "":
		return "", errors.New("no Monero in the answer")
	case "enabled":
		return "", nil
	case "deposit_only":
		return "withdrawals", nil
	case "withdrawal_only":
		return "deposits", nil
	default:
		return "deposits and withdrawals", nil
	}
}

// decisions are the times of the Federal Reserve's decisions in 2027: 14:00 in New
// York on the second day of each meeting, from federalreserve.gov, read
// 2026-12-23. New York is on summer time from 14 March to 7 November.
var decisions = []string{
	"2027-01-27T19:00:00Z", "2027-03-17T18:00:00Z", "2027-04-28T18:00:00Z", "2027-06-09T18:00:00Z",
	"2027-07-28T18:00:00Z", "2027-09-15T18:00:00Z", "2027-10-27T18:00:00Z", "2027-11-17T19:00:00Z",
}

// fed reports each decision five minutes before it comes.
func fed(_ []byte, now time.Time) ([]item, error) {
	for _, d := range decisions {
		at, err := time.Parse(time.RFC3339, d)
		if err != nil {
			return nil, err
		}
		if from := at.Add(-5 * minute); !now.Before(from) && now.Before(at) {
			return []item{{guid: d, at: from, kind: macro, weight: bot.Worth,
				title: "The Federal Reserve announces its interest rate decision at 14:00 New York time today.",
				url:   "https://www.federalreserve.gov/monetarypolicy/fomccalendars.htm"}}, nil
		}
	}
	return nil, nil
}
