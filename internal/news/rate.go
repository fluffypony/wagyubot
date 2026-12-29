package news

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/core"
	"golang.org/x/net/html"
)

var (
	links      = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
	clauseEnds = regexp.MustCompile(`[;|—]|, |: | [-–] `)
	// A clause starts here. "A bug that could drain wallets" states the bug: only
	// what it could do is speculation.
	afterwards = regexp.MustCompile(`(?i) (after|following|despite|amid|(?:(?:that|which) )?(?:could|might|may) (?:allow|let|lead|expose|drain|enable|affect|crash|hit|send|sink|hurt|trigger|push|cost)) `)
	// "The first major exploit of 2026" is news. Other headlines that name a year look back.
	record = re(`\b((?:first|1st|second|2nd|third|3rd|biggest|largest|worst|longest|latest|costliest)\b[^,;:.]{0,40}?\b(?:hack|exploit|heist|theft|breach|attack|outage|downtime|halt))(?: so far)? (?:of|in|since) 20\d\d\b`)
	// "Loses $270 million in potential exploit": the loss is certain, and only its name is not.
	perhaps = re(`\b(in|by|after|following|amid) (an? )?(?:potential|possible) `)
	// "Exploit bounty" and "hack insurance" name no hack.
	against = re(`\b(?:hack(?:ing)?|exploit|theft|breach|attack) (bount(?:y|ies)|insurance|protection|prevention|drills?)\b`)
	tidy    = strings.NewReplacer("’", "'", "‘", "'", " 、", ", ", "、", ", ", "U.S.", "US", "U.K.", "UK", "E.U.", "EU")
	tag     = regexp.MustCompile(`[$#](\pL)`) // "$XMR" and "#Monero"
	ticker  = regexp.MustCompile(`(?i) ?\((?:xmr|hxmr|usdc|hype)\)`)
	// disowned finds a headline that says of itself that it is not to be taken as news. The
	// words count only where they speak of the headline: "a fake deposit attack" is an attack.
	disowned = re(strings.NewReplacer(
		"{no}", `(?:rumou?r(?:s|ed)?|unconfirmed|unverified|not (?:yet )?confirmed|false|fake|hoax|denied|debunked)`,
		"{item}", `(?:news|reports?|claims?|rumou?rs?|alarm|alert|stor(?:y|ies)|headline|posts?|announcement|screenshots?|images?|leaks?)`,
	).Replace(strings.Join([]string{
		`\bfact[- ]?check`,
		// A label in front: "Rumour: ...", "[FAKE] ...", "Unconfirmed report: ...".
		`^\W*(?:\w+\W+){0,2}?{no}(?: {item}| has it)?\W*(?::|\||\.|!|\]|\)| [-–—] |$)`,
		// Or behind: "... (unconfirmed)", "...? Rumour". Or said in words: "the report is false".
		`(?:[:;,.?|(\[]| [-–—]) ?{no}(?: {item})?\W*$`,
		`\b{item} (?:is|are|was|were) (?:an? )?{no}\b|\b(?:unconfirmed|unverified) {item}\b`,
		`\brumou?rs? (?:ha(?:s|ve) it|says?|claims?|suggests?)\b|\baccording to (?:an? )?(?:unconfirmed )?rumou?rs?\b`,
	}, "|")))
)

// text turns a piece of a web page into plain lines: no tags, comments, scripts or
// links, and no characters that cannot be seen.
func text(markup string) string {
	var b strings.Builder
	z := html.NewTokenizer(strings.NewReader(markup))
	hidden := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			var lines []string
			for _, l := range strings.Split(links.ReplaceAllString(b.String(), ""), "\n") {
				if l = core.Plain(l, 1000); l != "" {
					lines = append(lines, l)
				}
			}
			return strings.Join(lines, "\n")
		case html.TextToken:
			if !hidden {
				b.Write(z.Text())
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			start := z.Token()
			switch start.Data {
			case "script", "style":
				hidden = start.Type == html.StartTagToken
			case "br", "p", "div", "li", "h1", "h2", "h3", "h4", "tr", "ul", "ol", "blockquote":
				b.WriteByte('\n')
			}
		}
	}
}

// sentences cuts text at line ends and after full stops.
func sentences(s string) (out []string) {
	s = tidy.Replace(s)
	s = tag.ReplaceAllString(s, "$1")
	s = ticker.ReplaceAllString(s, "")
	for _, line := range strings.Split(s, "\n") {
		from := 0
		for i := 0; i+1 < len(line); i++ {
			if line[i+1] == ' ' && strings.IndexByte(".!?", line[i]) >= 0 {
				out = append(out, strings.TrimSpace(line[from:i+1]))
				from = i + 1
			}
		}
		if rest := strings.TrimSpace(line[from:]); rest != "" {
			out = append(out, rest)
		}
	}
	return out
}

// solid returns what a sentence states as fact, or "" when it states nothing.
func solid(s string) string {
	s = against.ReplaceAllString(perhaps.ReplaceAllString(record.ReplaceAllString(s, "$1"), "$1 $2"), "$1")
	if matches(noise, s) || disowned.MatchString(s) {
		return ""
	}
	s = afterwards.ReplaceAllString(s, " | $1 ")
	var kept strings.Builder
	from := 0
	for _, end := range append(clauseEnds.FindAllStringIndex(s, -1), []int{len(s), len(s)}) {
		if !matches(hollow, s[from:end[0]]) {
			kept.WriteString(s[from:end[1]])
		}
		from = end[1]
	}
	return strings.ReplaceAll(kept.String(), " | ", " ")
}

func matches(list []*regexp.Regexp, s string) bool {
	return slices.ContainsFunc(list, func(r *regexp.Regexp) bool { return r.MatchString(s) })
}

func (r rule) match(s string) bool {
	for _, p := range r.all {
		if !p().MatchString(s) {
			return false
		}
	}
	return r.not == nil || !r.not().MatchString(s)
}

// judgement is what the rules make of an item.
type judgement struct {
	kind   string
	weight int
	line   string // the sentence that decided it, as the source wrote it
}

func (j *judgement) take(r rule, line string, most int) {
	if w := min(r.weight, most); j.kind == "" || w > j.weight {
		*j = judgement{r.kind, w, line}
	}
}

// Lines beyond these are background.
const (
	leadSentences = 3  // of an article's summary
	postSentences = 30 // of a post that has no title
)

// rate reads an item: its title, and its first lines in body. A post without a
// title has all its text in body. about names the source when the text does not:
// "Hyperliquid: the network is down".
func rate(about, title, body string) (j judgement) {
	// Every rule needs one of these names, and most items have none.
	if !named.MatchString(about + " " + title + " " + body) {
		return j
	}
	// A headline that disowns itself reports nothing, and neither do the lines under it,
	// which tell the same. It is read whole: the cuts below would take the label off.
	heading, _, _ := strings.Cut(cmp.Or(title, body), "\n")
	if disowned.MatchString(tidy.Replace(heading)) {
		return j
	}
	var lines []string
	// The first lines of an article often tell its background, so on their own
	// they never make an item critical.
	most, limit, head := bot.Serious, leadSentences, 0
	if title != "" {
		lines = append(lines, strings.ReplaceAll(title, "\n", " "))
		head = 1
		// A title that states nothing makes the whole item noise.
		if !slices.ContainsFunc(sentences(lines[0]), func(s string) bool { return solid(s) != "" }) {
			return j
		}
	} else {
		most, limit = bot.Critical, postSentences
	}
	rest := sentences(body)
	if head == 0 || subject.MatchString(about+" "+title) || eventWord.MatchString(title) {
		lines = append(lines, rest[:min(len(rest), limit)]...)
	}

	var whole []string
	for i, line := range lines {
		var facts []string
		for _, s := range sentences(line) {
			if s = solid(s); s != "" {
				facts = append(facts, s)
			}
		}
		s := strings.Join(facts, " ")
		if s == "" {
			continue
		}
		if about != "" {
			s = about + ": " + s
		}
		whole = append(whole, s)
		ceiling := most
		if i < head {
			ceiling = bot.Critical
		}
		for _, r := range rules {
			if !r.text && r.match(s) {
				j.take(r, line, ceiling)
				break
			}
		}
	}
	all := strings.Join(whole, " ")
	for _, r := range rules {
		if r.text && r.match(all) {
			line := ""
			if len(lines) > 0 {
				line = lines[0]
			}
			j.take(r, line, bot.Critical)
			break
		}
	}
	return j
}
