package news

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/core"
)

// The list of sources is in the folder sources. Its files are data that anybody may add
// to, so load reads them strictly and says what to do about a mistake.

// publisher is one owner of sources, and one witness.
type publisher struct {
	Name  string   `toml:"name"`
	Voice string   `toml:"voice"`
	About string   `toml:"about"`
	Word  bool     `toml:"word"`
	Hosts []string `toml:"hosts"`
}

// sourceFile is what one file of sources says.
type sourceFile struct {
	Publisher string `toml:"publisher"`
	Name      string `toml:"name"`
	Every     string `toml:"every"`
	URL       string `toml:"url"`
	Format    string `toml:"format"`
	JSON      *paths `toml:"json"`
}

// paths say where the parts of an item are in an answer in JSON.
type paths struct {
	Items string `toml:"items"`
	ID    string `toml:"id"`
	Title string `toml:"title"`
	Text  string `toml:"text"`
	Link  string `toml:"link"`
	Time  string `toml:"time"`
}

var voices = map[string]int{"official": bot.Official, "press": bot.Press, "rumour": bot.Rumour}

var (
	fileName = regexp.MustCompile(`^[a-z0-9-]+\.toml$`)
	// A name is short and plain: the user and the agent read it beside every item.
	shownName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 .-]{0,28}[A-Za-z0-9]$`)
	hostName  = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$`)
	// shared are hosts where the path says who writes.
	shared = []string{"t.me", "github.com", "medium.com", "substack.com", "x.com", "twitter.com", "reddit.com", "www.reddit.com",
		"youtube.com", "www.youtube.com", "mirror.xyz", "gitlab.com", "bsky.app", "warpcast.com"}
	// private endings name machines of the user's own network.
	private = []string{".local", ".localhost", ".internal", ".lan", ".home", ".arpa", ".test", ".invalid", ".onion"}
)

// load reads publishers.toml and every source in a folder.
func load(folder fs.FS) ([]source, error) {
	var publishers map[string]publisher
	if err := decode(folder, "publishers.toml", &publishers); err != nil {
		return nil, err
	}
	names, claimed := map[string]bool{}, map[string]string{}
	var press []paper
	for _, id := range slices.Sorted(maps.Keys(publishers)) {
		p := publishers[id]
		wrong := func(format string, a ...any) error {
			return fmt.Errorf("sources/publishers.toml, [%s]: "+format, append([]any{id}, a...)...)
		}
		if !shownName.MatchString(p.Name) {
			return nil, wrong("the name %q must have 2 to 30 letters, digits, spaces, points or hyphens", p.Name)
		}
		if names[strings.ToLower(p.Name)] {
			return nil, wrong("another publisher has the name %q already: one owner is one entry", p.Name)
		}
		names[strings.ToLower(p.Name)] = true
		if voices[p.Voice] == 0 {
			return nil, wrong(`the voice must be "official", "press" or "rumour"`)
		}
		if p.About != "" && p.Voice != "official" {
			return nil, wrong(`only a publisher with the voice "official" has an about: take the line out`)
		}
		if p.Word && p.Voice != "press" {
			return nil, wrong(`only a publisher with the voice "press" has a word: take the line out`)
		}
		if len(p.Hosts) == 0 {
			return nil, wrong(`add hosts = ["www.example.com"]`)
		}
		for _, h := range p.Hosts {
			host, at, _ := strings.Cut(h, "/")
			if !hostName.MatchString(host) || slices.ContainsFunc(private, func(end string) bool { return strings.HasSuffix(host, end) }) {
				return nil, wrong("%q is not the name of a public host such as www.example.com, without https:// and without a port", h)
			}
			if at == "" && slices.Contains(shared, host) || strings.HasSuffix(h, "/") || at != "" && path.Clean("/"+at) != "/"+at {
				return nil, wrong("many publishers share %s: write the path that belongs to this one, such as %s/name", host, host)
			}
			// A site and a page of it are one owner's, with or without www.
			mine := strings.TrimPrefix(h, "www.") + "/"
			for theirs, other := range claimed {
				if other != id && (strings.HasPrefix(mine, theirs) || strings.HasPrefix(theirs, mine)) {
					return nil, wrong("[%s] claims %s already: one owner is one entry", other, h)
				}
			}
			claimed[mine] = id
		}
		if voices[p.Voice] == bot.Press {
			press = append(press, paper{p.Name, naming(p)})
		}
	}

	files, err := fs.Glob(folder, "*.toml")
	if err != nil {
		return nil, err
	}
	var out []source
	sourceNames, used := map[string]string{}, map[string]bool{}
	for _, file := range files {
		if file == "publishers.toml" {
			continue
		}
		if !fileName.MatchString(file) {
			return nil, fmt.Errorf("sources/%s: give the file a name of lower-case letters, digits and hyphens", file)
		}
		s, id, err := loadSource(folder, file, publishers)
		if err != nil {
			return nil, err
		}
		if other := sourceNames[s.prefix()]; other != "" {
			return nil, fmt.Errorf("sources/%s: %s has the name %q already: give one of them a name of its own with name =", file, other, s.name)
		}
		sourceNames[s.prefix()], used[id] = file, true
		if s.tier == bot.Press {
			s.press = press
		}
		out = append(out, s)
	}
	for _, id := range slices.Sorted(maps.Keys(publishers)) {
		if !used[id] {
			return nil, fmt.Errorf("sources/publishers.toml: [%s] has no source: add sources/NAME.toml for it or take it out", id)
		}
	}
	return out, nil
}

// paper is a publisher of the press, and how others name it.
type paper struct {
	name string
	by   *regexp.Regexp
}

// credited are the ways to give a name as the source of a text. An ordinary word is a
// publisher's name only in one of them.
var credited = strings.Join([]string{
	`(?i:\b(?:according to|per|via|citing|told|h/t|sources?:?|(?:reported|published|written) (?:by|in|on)|(?:report|article|story|interview) (?:by|from|in|with)) (?:an? )?@?)NAME\b`,
	`\bNAME(?i:(?:'s [\w-]+(?: [\w-]+)?)? (?:(?:first|also|has|have|had|previously) )*(?:reports?|reported|says?|said|writes?|wrote|learn(?:s|ed)|not(?:es|ed)|f(?:inds|ound)|confirm(?:s|ed))\b)`,
	`^\W*NAME(?::|\W*$)`, `[(\[]NAME[)\]]`, `(?:[,:|]| [-–—]) NAME\W*$`,
}, "|")

// naming finds a publisher in a line by its name, also when that is written as one word, or
// by its site.
func naming(p publisher) *regexp.Regexp {
	name := strings.ReplaceAll(regexp.QuoteMeta(p.Name), " ", " ?")
	if p.Word {
		name = strings.ReplaceAll(credited, "NAME", name)
	} else {
		name = `(?i:\b` + name + `\b)`
	}
	for _, h := range p.Hosts {
		site := strings.Replace(strings.TrimPrefix(h, "www."), "t.me/s/", "t.me/", 1)
		name += `|(?i:\b` + regexp.QuoteMeta(site) + `\b)`
	}
	return regexp.MustCompile(name)
}

// decode reads a file of plain ASCII, so that no letter can pass for another, and
// refuses a key that would do nothing.
func decode(folder fs.FS, file string, into any) error {
	b, err := fs.ReadFile(folder, file)
	if err != nil {
		return fmt.Errorf("sources/%s: %w", file, err)
	}
	for i, c := range b {
		if c >= 0x7f || c < ' ' && c != '\n' && c != '\r' && c != '\t' {
			return fmt.Errorf("sources/%s, line %d: use plain ASCII only", file, 1+bytes.Count(b[:i], []byte("\n")))
		}
	}
	md, err := toml.Decode(string(b), into)
	if err != nil {
		return fmt.Errorf("sources/%s: %w", file, err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		return fmt.Errorf("sources/%s: %s is not a key that the program knows: take it out or correct its spelling", file, extra[0])
	}
	return nil
}

func loadSource(folder fs.FS, file string, publishers map[string]publisher) (source, string, error) {
	var f sourceFile
	if err := decode(folder, file, &f); err != nil {
		return source{}, "", err
	}
	wrong := func(format string, a ...any) (source, string, error) {
		return source{}, "", fmt.Errorf("sources/%s: "+format, append([]any{file}, a...)...)
	}
	p, ok := publishers[f.Publisher]
	if !ok {
		return wrong("publisher %q is not in publishers.toml: add it there", f.Publisher)
	}
	s := source{file: strings.TrimSuffix(file, ".toml"), name: f.Name, publisher: p.Name, tier: voices[p.Voice], url: f.URL, about: p.About, hosts: p.Hosts}
	if s.name == "" {
		s.name = p.Name
	}
	if !shownName.MatchString(s.name) {
		return wrong("the name %q must have 2 to 30 letters, digits, spaces, points or hyphens", s.name)
	}
	// The name stands beside every item, so nobody may pass for another.
	if s.name != p.Name && !strings.HasPrefix(s.name, p.Name+" ") {
		return wrong("the name %q must be %q, or begin with it and a space, such as %q", s.name, p.Name, p.Name+" notices")
	}
	every, err := time.ParseDuration(f.Every)
	if err != nil || every < time.Minute || every > time.Hour {
		return wrong(`every must be a time from 1m to 1h, such as every = "5m"`)
	}
	s.every = every
	u, err := url.Parse(f.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !s.owns(u) {
		return wrong("url must be an https address, without a port or a user, that begins with a host of its publisher: %s", strings.Join(p.Hosts, ", "))
	}
	format, ok := formats[f.Format]
	if !ok {
		return wrong("format must be one of %s", strings.Join(slices.Sorted(maps.Keys(formats)), ", "))
	}
	s.format, s.ext, s.most, s.read, s.flag = f.Format, format.ext, max(format.most, maxBody), format.read, format.flag
	// An exchange's own list of its notices says when a coin leaves it.
	s.removals = s.tier == bot.Official && (f.Format == "json" || f.Format == "bitfinex-posts")
	switch {
	case f.Format == "telegram" && s.channel() == "":
		return wrong("url must be https://t.me/s/ and the name of the channel")
	case f.Format != "json" && f.JSON != nil:
		return wrong(`[json] is only for format = "json": take it out`)
	case f.Format == "json":
		if f.JSON == nil || f.JSON.Items == "" || f.JSON.ID == "" || f.JSON.Title == "" || f.JSON.Time == "" {
			return wrong("[json] needs items, id, title and time")
		}
		s.paths = *f.JSON
	}
	return s, f.Publisher, nil
}

// owns says whether an address is one of the publisher's: on one of its hosts, and on a
// shared host also under its path.
func (s *source) owns(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil {
		return false
	}
	for _, h := range s.hosts {
		host, at, _ := strings.Cut(h, "/")
		if u.Host != host {
			continue
		}
		if at == "" {
			return true
		}
		// A dot-dot or an encoded slash would read as one path here and another there.
		p := strings.TrimSuffix(u.Path, "/")
		if u.RawPath != "" || path.Clean("/"+p) != p {
			continue
		}
		under := []string{"/" + at}
		// A public channel is read at t.me/s/name, and its posts are at t.me/name/number.
		if name, ok := strings.CutPrefix(at, "s/"); ok && host == "t.me" {
			under = append(under, "/"+name)
		}
		if slices.ContainsFunc(under, func(w string) bool { return p == w || strings.HasPrefix(p, w+"/") }) {
			return true
		}
	}
	return false
}

// link keeps an address that an item gives only when it is the publisher's own, and is an
// address and nothing else: it is stored, shown, and read by the agent.
func (s *source) link(address string) string {
	if core.Plain(address, 500) != address || strings.Contains(address, " ") {
		return ""
	}
	if u, err := url.Parse(address); err != nil || !s.owns(u) {
		return ""
	}
	return address
}

// channel is the name of the Telegram channel that the source reads, or "".
func (s *source) channel() string {
	name, ok := strings.CutPrefix(s.url, "https://t.me/s/")
	if !ok || strings.ContainsAny(name, "/?#") {
		return ""
	}
	return name
}

// bare are the hosts without their paths.
func (s *source) bare() []string {
	out := make([]string, len(s.hosts))
	for i, h := range s.hosts {
		out[i], _, _ = strings.Cut(h, "/")
	}
	return out
}

var errRedirect = errors.New("refused a redirect")
