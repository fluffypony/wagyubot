package news

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/sources"
)

// markup is what must be gone. A post about programming may still say <symbol>.
var markup = regexp.MustCompile(`</|<(?:p|a|b|br|div|li|ul|ol|span|strong|img|h\d)\b`)

// parties are the names that a publisher's texts may be about. The name goes into the
// rating of every text, so it must say nothing but who speaks.
var parties = []string{"Binance", "Bybit", "KuCoin", "HTX", "Bitfinex", "Kraken", "Monero", "Hyperliquid", "Wagyu"}

// grave lists what a sample reports that is serious or critical, and rightly so: the
// title of each such item. A new sample rarely needs a line here. Look twice when the
// rules find something grave in it: the rules or the source may be at fault.
var grave = map[string][]string{}

// TestSources checks every file of the folder sources, and the sample of each. A new
// source needs no test of its own.
func TestSources(t *testing.T) {
	list, err := load(sources.Files)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		t.Run(s.file, func(t *testing.T) {
			if s.about != "" && !slices.Contains(parties, s.about) {
				t.Errorf(`sources/publishers.toml: about = %q is not the plain name of a party: use one of %v, or ask for a new one`, s.about, parties)
			}
			for _, body := range []string{"", "<html><body>Just a moment...</body></html>", "{}"} {
				var err error
				if s.flag != nil {
					_, err = s.flag([]byte(body))
				} else {
					_, err = s.read(&s, []byte(body))
				}
				if err == nil {
					t.Errorf("the reader takes %q without complaint", body)
				}
			}

			file := "sources/testdata/" + s.file + "." + s.ext
			sample, err := os.ReadFile("../../" + file)
			if err != nil {
				t.Fatalf("%s has no sample: run go run ./cmd/source sources/%s.toml and commit %s", s.file, s.file, file)
			}
			again := "let go run ./cmd/source sources/" + s.file + ".toml write it again"
			if len(sample) > 32<<10 {
				t.Errorf("%s has %d bytes: %s", file, len(sample), again)
			}
			if s.flag != nil {
				if _, err := s.flag(sample); err != nil {
					t.Errorf("%s: %v", file, err)
				}
				return
			}
			items, err := s.read(&s, sample)
			if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			count := len(items)
			if s.format == "statuspage" { // the reader keeps the incidents about Monero
				list, err := incidents(sample)
				if err != nil {
					t.Fatal(err)
				}
				count = len(list)
			}
			if count == 0 || count > sampleItems {
				t.Errorf("%s has %d items: it needs 1 to %d, so %s", file, count, sampleItems, again)
			}
			for _, it := range items {
				if err := s.unfit(it); err != nil {
					t.Errorf("%s: %v", file, err)
				}
				if it.guid == "" || it.at.IsZero() || it.title == "" && it.body == "" || markup.MatchString(it.title+it.body) {
					t.Errorf("%s: an item needs an id, a time and plain text: %+v", file, it)
				}
				if long := len([]rune(it.title + it.body)); long > 3*sampleText {
					t.Errorf("%s: an item of %d letters: %s", file, long, again)
				}
				if n, ok := s.news(it, time.Now()); ok && n.Weight >= bot.Serious && !slices.Contains(grave[s.file], n.Title) {
					t.Errorf("%s: the rules call this %s of weight %d. If that is right, list it in grave: %q", file, n.Kind, n.Weight, n.Title)
				}
			}
		})
	}
}

// An item's ID is in the bot's file from the day it is read. These are the IDs that
// version 0.10.0 gave, whose sources were written in the program.
func TestIDsStay(t *testing.T) {
	for name, c := range map[string][2]string{
		"Binance":            {"3cfd3dbd6ace44f9885947067f3a7c61", "binance:5d00396bfadd"},
		"Bybit":              {"https://announcements.bybit.com/en-US/article/delisting-of-flexusdt-perpetual-contract--art9a2c0214bd41/", "bybit:76a8511ab387"},
		"KuCoin":             {"https://www.kucoin.com/announcement/en-kucoin-futures-will-delist-5-perpetual-contracts-and-related-services-2026-12-25?lang=en_US", "kucoin:0b90eb66efc4"},
		"HTX notices":        {"85050254280823", "htx-notices:ff31d56794a7"},
		"Bitfinex notices":   {"1206", "bitfinex-notices:9a20ae78840d"},
		"Monero releases":    {"tag:github.com,2008:Repository/19316619/v0.18.5.5", "monero-releases:68e92bfa3420"},
		"Monero blog":        {"https://www.getmonero.org/2026/12/07/monero-0.18.5.5-released", "monero-blog:7b87d66dbdc0"},
		"Hyperliquid":        {"hyperliquid_announcements/609", "hyperliquid:6a7c278a7275"},
		"ZachXBT":            {"investigations/372", "zachxbt:2d67eb9ddecd"},
		"CoinDesk":           {"423cc4f2-997a-4bf8-8de4-dbcaf8c3d4da", "coindesk:b92de4b21244"},
		"The Block":          {"54c6c989-0bfd-52c4-b8f8-962650950fa6", "the-block:f048f9464341"},
		"Cointelegraph":      {"https://cointelegraph.com/news/uae-investor-exit-world-liberty-stake-us-probes", "cointelegraph:44203d27a271"},
		"Decrypt":            {"https://decrypt.co/?p=385634", "decrypt:9362e6466c1c"},
		"Google News Monero": {"CBMiZEFVX3lxTE5RcFlFTUVHeHhZX1ViU1VHdW53dms4anM3ZW9YN2E1WXR5Wk5xeU82N2lUOHBISXQ4S2J6blhIcmhjamZWZDNnOG85ZkptVU5TWl95TExkR2ZueVlheW1nQTRLNlM", "google-news-monero:bf86bc8b3106"},
		"monero.town":        {"https://monero.town/post/1031386", "monero.town:e583d356f773"},
	} {
		s := sourceNamed(name)
		sample, err := os.ReadFile("../../sources/testdata/" + s.file + "." + s.ext)
		if err != nil {
			t.Fatal(err)
		}
		items, err := s.read(&s, sample)
		if err != nil {
			t.Fatal(name, err)
		}
		if !slices.ContainsFunc(items, func(it item) bool { return it.guid == c[0] }) {
			t.Errorf("%s: no item with the guid %q in the sample", name, c[0])
		}
		if id := s.id(c[0]); id != c[1] {
			t.Errorf("%s: %s, not %s", name, id, c[1])
		}
	}
	// A state that turns bad is an item by the date, under the same names.
	for _, name := range []string{"HTX", "Bitfinex", "Kraken"} {
		if s := sourceNamed(name); s.flag == nil || !strings.HasPrefix(s.id("2026-12-23"), strings.ToLower(name)+":") {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// Every mistake in a file is answered with a sentence that says what is wrong.
func TestMistakes(t *testing.T) {
	const (
		publishers = "[example]\nname = \"Example\"\nvoice = \"press\"\nhosts = [\"www.example.com\"]\n"
		file       = "publisher = \"example\"\nevery = \"5m\"\nurl = \"https://www.example.com/feed\"\nformat = \"feed\"\n"
		second     = "[other]\nname = \"Other\"\nvoice = \"press\"\nhosts = [\"other.example.com\"]\n"
		otherFile  = "publisher = \"other\"\nevery = \"5m\"\nurl = \"https://other.example.com/feed\"\nformat = \"feed\"\n"
	)
	with := func(files ...string) fstest.MapFS {
		m := fstest.MapFS{}
		for i := 0; i < len(files); i += 2 {
			m[files[i]] = &fstest.MapFile{Data: []byte(files[i+1])}
		}
		return m
	}
	change := func(of, from, to string) string {
		if !strings.Contains(of, from) {
			t.Fatal("nothing to change:", from)
		}
		return strings.Replace(of, from, to, 1)
	}
	list, err := load(with("publishers.toml", publishers, "example.toml", file))
	if err != nil || len(list) != 1 || list[0].name != "Example" || list[0].tier != bot.Press || list[0].every != 5*time.Minute || list[0].removals {
		t.Fatal(list, err)
	}

	pubs := func(from, to string) fstest.MapFS {
		return with("publishers.toml", change(publishers, from, to), "example.toml", file)
	}
	src := func(from, to string) fstest.MapFS {
		return with("publishers.toml", publishers, "example.toml", change(file, from, to))
	}
	two := func(publisher, sourceFile string) fstest.MapFS {
		return with("publishers.toml", publishers+publisher, "example.toml", file, "other.toml", sourceFile)
	}
	for _, c := range []struct {
		name  string
		files fstest.MapFS
		want  string
	}{
		{"an unknown key of a source", src("every", "evry = \"1m\"\nevery"), "evry is not a key"},
		{"an unknown key of a publisher", pubs("name", "owner = \"x\"\nname"), "owner is not a key"},
		{"an unknown key under json", src(`format = "feed"`, "format = \"json\"\n[json]\nitems = \"a\"\nid = \"b\"\ntitle = \"c\"\ntime = \"d\"\nbody = \"e\""), "body is not a key"},
		{"a letter that looks like another", pubs("Example", "Ex\u0430mple"), "line 2: use plain ASCII"},
		{"a short name", pubs(`"Example"`, `"E"`), "2 to 30 letters"},
		{"a long name", pubs(`"Example"`, `"`+strings.Repeat("a", 31)+`"`), "2 to 30 letters"},
		{"a name with a line end", pubs(`"Example"`, `"Exa\nmple"`), "2 to 30 letters"},
		{"a source name with a bracket", src("every", "name = \"Ex [x]\"\nevery"), "2 to 30 letters"},
		{"two publishers of one name", two(change(second, "Other", "example"), otherFile), "one owner is one entry"},
		{"two sources of one name", with("publishers.toml", publishers, "example.toml", file, "other.toml", file), "give one of them a name"},
		{"two sources whose IDs would be alike", with("publishers.toml", change(publishers, `"Example"`, `"Ex Ample"`)+change(second, `"Other"`, `"Ex-Ample"`), "example.toml", file, "other.toml", otherFile), "give one of them a name"},
		{"a source that takes another's name", src("every", "name = \"Binance News\"\nevery"), `must be "Example", or begin with it`},
		{"a source that names another first", src("every", "name = \"Examples\"\nevery"), `must be "Example", or begin with it`},
		{"an unknown voice", pubs("press", "news"), `"official", "press" or "rumour"`},
		{"about on the press", pubs("hosts", "about = \"Binance\"\nhosts"), "only a publisher with the voice"},
		{"word on an exchange", pubs("voice = \"press\"", "voice = \"official\"\nword = true"), "only a publisher with the voice \"press\" has a word"},
		{"no hosts", pubs(`["www.example.com"]`, `[]`), "add hosts"},
		{"a port", pubs("www.example.com", "www.example.com:443"), "public host"},
		{"a number for a host", pubs("www.example.com", "10.0.0.1"), "public host"},
		{"this computer", pubs("www.example.com", "localhost"), "public host"},
		{"the user's network", pubs("www.example.com", "printer.local"), "public host"},
		{"a scheme in a host", pubs("www.example.com", "https://www.example.com"), "public host"},
		{"a shared host without a path", pubs("www.example.com", "t.me"), "many publishers share t.me"},
		{"a path with a dot-dot", pubs("www.example.com", "github.com/a/../b"), "many publishers share"},
		{"one host for two", two(change(second, "other.example.com", "www.example.com"), change(otherFile, "other.example.com", "www.example.com")), "one owner is one entry"},
		{"the other's host without www", two(change(second, "other.example.com", "example.com"), change(otherFile, "other.example.com", "example.com")), "one owner is one entry"},
		{"a page of the other's host", two(change(second, "other.example.com", "www.example.com/news"), change(otherFile, "other.example.com/feed", "www.example.com/news/feed")), "one owner is one entry"},
		{"http", src("https:", "http:"), "url must be an https address"},
		{"another host", src("www.example.com", "www.other.com"), "url must be an https address"},
		{"a user in the address", src("www.example.com", "u:p@www.example.com"), "url must be an https address"},
		{"a port in the address", src("www.example.com", "www.example.com:443"), "url must be an https address"},
		{"too often", src("5m", "30s"), "from 1m to 1h"},
		{"too seldom", src("5m", "2h"), "from 1m to 1h"},
		{"no time", src("5m", "often"), "from 1m to 1h"},
		{"an unknown format", src(`"feed"`, `"rss"`), "format must be one of"},
		{"json without paths", src(`"feed"`, `"json"`), "[json] needs items, id, title and time"},
		{"paths for a feed", src(`"feed"`, "\"feed\"\n[json]\nitems = \"a\""), `[json] is only for format = "json"`},
		{"a channel that is none", with("publishers.toml", change(publishers, "www.example.com", "t.me/s/abc"), "example.toml", change(change(file, "www.example.com/feed", "t.me/s/abc/5"), "feed\"\n", "telegram\"\n")), "name of the channel"},
		{"an unknown publisher", src(`"example"`, `"nobody"`), `"nobody" is not in publishers.toml`},
		{"a publisher without a source", with("publishers.toml", publishers+second, "example.toml", file), "[other] has no source"},
		{"a file name with a capital", with("publishers.toml", publishers, "Example.toml", file), "lower-case"},
		{"no list of publishers", with("example.toml", file), "publishers.toml"},
		{"no TOML", src(`every = "5m"`, `every = 5m`), "sources/example.toml"},
	} {
		if _, err := load(c.files); err == nil || !strings.HasPrefix(err.Error(), "sources/") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// An exchange's voice is that of its announcements, not of every page on its site, and
// the Monero project's is not that of whoever opens an issue there.
func TestOfficialPages(t *testing.T) {
	for publisher, address := range map[string]string{
		"binance":  "https://www.binance.com/en/square/feed",
		"bybit":    "https://announcements.bybit.com/en-US/community/feed",
		"kucoin":   "https://www.kucoin.com/news/rss",
		"htx":      "https://www.htx.com/news/feed",
		"bitfinex": "https://www.bitfinex.com/pulse/feed",
		"monero":   "https://github.com/monero-project/monero/issues.atom",
	} {
		folder := fstest.MapFS{}
		names, err := fs.Glob(sources.Files, "*.toml")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			b, err := fs.ReadFile(sources.Files, name)
			if err != nil {
				t.Fatal(err)
			}
			folder[name] = &fstest.MapFile{Data: b}
		}
		p := sourceNamed(map[string]string{"binance": "Binance", "bybit": "Bybit", "kucoin": "KuCoin", "htx": "HTX", "bitfinex": "Bitfinex", "monero": "Monero blog"}[publisher])
		folder["zz.toml"] = &fstest.MapFile{Data: []byte(fmt.Sprintf("publisher = %q\nname = %q\nevery = \"5m\"\nurl = %q\nformat = \"feed\"\n", publisher, p.publisher+" more", address))}
		if _, err := load(folder); err == nil || !strings.Contains(err.Error(), "url must be") {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// The tool asks twice, writes a small sample that the reader reads back, and says what is
// wrong with a source that moves or that gives an item a new ID at every look.
func TestCheck(t *testing.T) {
	long := strings.Repeat("Monero moved and many words followed. ", 20)
	entry := func(id int) string {
		return fmt.Sprintf("<item><guid>g%d</guid><title>Story %d</title><link>https://www.example.com/%d</link>"+
			"<pubDate>Wed, 23 Dec 2026 10:0%d:00 GMT</pubDate><description><![CDATA[<p>%s</p>]]></description>"+
			"<content:encoded><![CDATA[<p>%s</p>]]></content:encoded></item>", id, id, id, id, long, long)
	}
	feed := `<?xml version="1.0"?><rss version="2.0" xmlns:content="http://purl.org/rss/1.0/modules/content/"><channel><title>E</title>`
	for i := range 8 {
		feed += entry(i)
	}
	feed += "</channel></rss>"
	list := `{"data":{"pages":[{"rows":[`
	for i := range 8 {
		list += fmt.Sprintf(`{"id":%d85050254280823,"head":{"text":"Story %d"},"made":1798039000000,"sec":1798039000,"path":"/a/%d","private":"not read","note":%q},`, i+1, i, i, long)
	}
	list = strings.TrimSuffix(list, ",") + `],"total":8}]},"code":0}`
	post := ""
	for i := range 8 {
		// The last two posts have the same title.
		title := i
		if i == 6 {
			title = 7
		}
		post += fmt.Sprintf(`<div class="tgme_widget_message" data-post="example/%d"><div class="tgme_widget_message_photo_wrap" style="x"></div>`+
			`<div class="tgme_widget_message_text js-message_text">Story %d<br/><b>%s</b> %s</div><time datetime="2026-12-23T10:00:00+00:00"></time></div>`, i, title, long, long)
	}

	var looks int
	var moved, unstable bool
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		looks++
		if r.Header.Get("User-Agent") != "generic-client/1" {
			t.Error(r.Header)
		}
		body := map[string]string{"/feed": feed, "/list": list, "/s/example": post}[r.URL.Path]
		if moved {
			http.Redirect(w, r, "https://www.example.com/elsewhere", http.StatusMovedPermanently)
			return
		}
		if unstable {
			body = strings.ReplaceAll(body, "<guid>g", fmt.Sprintf("<guid>%d-", looks))
		}
		fmt.Fprint(w, body)
	})

	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("publishers.toml", "[example]\nname = \"Example\"\nvoice = \"press\"\nhosts = [\"www.example.com\", \"t.me/s/example\"]\n")
	for file, rest := range map[string]string{
		"feed.toml": "name = \"Example feed\"\nurl = \"https://www.example.com/feed\"\nformat = \"feed\"\n",
		"list.toml": "name = \"Example list\"\nurl = \"https://www.example.com/list\"\nformat = \"json\"\n[json]\nitems = \"data.pages.*.rows\"\nid = \"id\"\ntitle = \"head.text\"\ntime = \"made\"\nlink = \"https://www.example.com/{id}\"\n",
		"post.toml": "name = \"Example channel\"\nurl = \"https://t.me/s/example\"\nformat = \"telegram\"\n",
	} {
		write(file, "publisher = \"example\"\nevery = \"5m\"\n"+rest)
	}

	for name, ext := range map[string]string{"feed": "xml", "list": "json", "post": "html"} {
		var said strings.Builder
		if err := check(context.Background(), filepath.Join(dir, name+".toml"), &said, 0); err != nil {
			t.Fatal(name, err, said.String())
		}
		sample, err := os.ReadFile(filepath.Join(dir, "testdata", name+"."+ext))
		if err != nil {
			t.Fatal(err)
		}
		sources, err := load(os.DirFS(dir))
		if err != nil {
			t.Fatal(err)
		}
		s := sources[slices.IndexFunc(sources, func(s source) bool { return s.file == name })]
		items, err := s.read(&s, sample)
		if err != nil || len(items) != sampleItems {
			t.Fatal(name, len(items), err, string(sample))
		}
		for _, it := range items {
			if it.guid == "" || it.at.IsZero() || len([]rune(it.title+it.body)) > sampleText+100 {
				t.Errorf("%s: %+v", name, it)
			}
		}
		if len(sample) > 8<<10 || strings.Contains(string(sample), "not read") || strings.Contains(string(sample), "photo_wrap") ||
			!strings.Contains(said.String(), "Story 7") {
			t.Errorf("%s: %d bytes\n%s\n%s", name, len(sample), sample, said.String())
		}
	}
	// The newest posts stand at the end of a channel's page.
	if sample, _ := os.ReadFile(filepath.Join(dir, "testdata", "post.html")); !strings.Contains(string(sample), "example/7") || strings.Contains(string(sample), "example/2") {
		t.Errorf("%s", sample)
	}

	// A list that reads without complaint and would never count: its times are in seconds,
	// or its links are paths on the site.
	for paths, want := range map[string]string{
		"time = \"sec\"\n":                   "not in seconds",
		"time = \"made\"\nlink = \"path\"\n": `link gives "/a/0", which is not kept`,
	} {
		write("list.toml", "publisher = \"example\"\nevery = \"5m\"\nname = \"Example list\"\nurl = \"https://www.example.com/list\"\nformat = \"json\"\n[json]\nitems = \"data.pages.*.rows\"\nid = \"id\"\ntitle = \"head.text\"\n"+paths)
		if err := check(context.Background(), filepath.Join(dir, "list.toml"), io.Discard, 0); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(want, err)
		}
	}

	unstable = true
	if err := check(context.Background(), filepath.Join(dir, "feed.toml"), io.Discard, 0); err == nil || !strings.Contains(err.Error(), "changed from one look to the next") {
		t.Error(err)
	}
	unstable, moved = false, true
	if err := check(context.Background(), filepath.Join(dir, "feed.toml"), io.Discard, 0); err == nil || !strings.Contains(err.Error(), "moved to https://www.example.com/elsewhere") {
		t.Error(err)
	}
}
