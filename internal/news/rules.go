package news

import (
	"regexp"
	"strings"
	"sync"

	"github.com/fluffypony/wagyubot/internal/bot"
)

// The kinds of events.
const (
	delisting   = bot.Delisting
	deposits    = "deposits_closed"
	chainAttack = "chain_attack"
	chainBug    = "chain_bug"
	hlTrouble   = "hyperliquid_trouble"
	wagyu       = bot.WagyuTrouble
	hxmrDoubt   = bot.HXMRDoubt
	usdcDepeg   = "usdc_depeg"
	theft       = "theft_flows"
	regulation  = "regulation"
	release     = "release"
	listing     = "listing"
)

// words are the shorthands that the tables below use. All matching ignores case.
var words = strings.NewReplacer(
	// Monero itself. XMRUSDT and friends are its trading pairs; XMR1 is a dead token.
	"{xmr}", `\b(?:monero(?:'s)?|\$?xmr(?:usdt|usdc|usd|btc|eur|perp)?)\b`,
	// Monero, or the group of coins that rules and exchanges treat it as.
	"{private}", `(?:\b(?:monero(?:'s)?|\$?xmr(?:usdt|usdc|usd|btc|eur|perp)?)\b|\bprivacy[- ](?:coins?|tokens?|assets?|cryptocurrencies)\b)`,
	// Exchanges large enough that their decision moves the price.
	"{top}", `\b(?:binance|coinbase|okx|bybit|kucoin|kraken|bitget|gate\.io|htx|huobi|mexc|upbit|bitfinex|(?:major|top|largest) (?:crypto )?exchange)\b`,
	// "delist", "delists XMR", "removes ANT, MULTI and Monero": the words that may
	// stand between the verb and Monero are other names in the same list.
	"{delists}", `\b(?:de-?list(?:s|ed|ing)?|remov(?:e|es|ed|ing)|drop(?:s|ped|ping)?|discontinu(?:e|es|ed|ing)|(?:end|ends|ending|ceases?|ceasing) (?:support|trading) (?:for|of)|(?:says? goodbye to|phas(?:e|es|ing) out|no longer (?:supports?|lists?|offers?))|(?:halts?|suspends?) trading (?:of|in|for)|terminat(?:e|es|ing) (?:the )?(?:spot )?trading(?: services?)? (?:of|for))\b(?: of)?(?: the)?(?: ?(?:privacy[- ](?:focused )?(?:coin |token )?|\$?[a-z0-9]{1,12}(?:,| and| &)|dash,? |zcash,? |and ))*? ?`,
	"{delisted}", `(?:de-?list(?:s|ed|ing)?|removed from|to be removed)\b`,
	// Fifty million dollars or more.
	"{big}", `\$ ?(?:(?:[5-9]\d|\d{3}|\d{1,3}(?:,\d{3})+)(?:\.\d+)?\+? ?(?:m\b|mn\b|million)|\d+(?:\.\d+)?\+? ?(?:b\b|bn\b|billion)|(?:[5-9]\d|\d{3})(?:,\d{3}){2})`,
	"{stopped}", `(?:suspend(?:s|ed|ing)?|suspension|halt(?:s|ed|ing)?|paus(?:e|es|ed|ing)|disabl(?:e|es|ed|ing)|clos(?:e|es|ed|ure)|fr(?:eeze|eezes|oze|ozen)|stop(?:s|ped)?)`,
	// Hyperliquid's own parts, as in "Hyperliquid's bridge".
	"{hl}", `\b(?:hyperliquid|hypercore)(?:'s)?:?(?: (?:l1|layer[- ]1|network|chain|blockchain|mainnet|(?:usdc |arbitrum |deposit )?bridge|api|exchange|platform|dex|validators?))*`,
	// A theft as headlines tell it. {place} is the name of the place, and {it} the place itself
	// or a part of it, and not one of its users or of the projects on it.
	"{it}", `\b{place}(?:'s)?{part}`,
	"{part}", `(?:[,:]?[- ](?:{type}|l1|layer[- ]1|usdc|arbitrum|ethereum|deposit|smart|main|native|chain|mainnet|gateway|contracts?|reserves?|treasury|hot wallets?|validators?))*`,
	"{type}", `(?:cryptocurrency|crypto|defi|dex|perps?|perpetuals?|derivatives|trading|on-?chain|decentrali[sz]ed|centrali[sz]ed|monero|xmr|cross-chain|swap|exchange|platform|protocol|service|network|blockchain|bridge)`,
	// The one that does or suffers something. What happens to a trader "on Hyperliquid" does
	// not happen to Hyperliquid. Its description may follow: "Wagyu, a Monero swap service,".
	"{victim}", `(?:^|[^n\s] |[^o\s]n |\won |[^\w\s] ?){it}["']?(?:, (?:an?|the) [^,;:]{3,60},)?`,
	// With the words that introduce it: "the UK crypto exchange PLACE".
	"{the it}", `(?:the )?(?:(?:[\w.-]+ )?(?:(?:{type}|layer[- ]1|leading|popular|firm|company|startup|project|giant|provider|issuer) )+)?["']?{it}["']?`,
	// The place at the end of "from" or "at", with nothing after it that is another's.
	"{of it}", `{the it}(?: (?:bridge|contracts?|reserves?|treasury|hot wallets?)\b|$|[,.;:!)]| [(\[]| (?:in|on|as|after|by|via|through|amid|during|overnight|within|over|using|and|today|this|following|while|before|with|worth|is|was|has|that|which|could|likely|linked|blamed|confirmed|(?:send|lead|cause|raise|leave|cost|wipe|shake|trigger|prompt|force|spark|drain|expose|rattle|put|top|reache)s|(?:send|lead|caus|cost|drain|forc|rais|leav|prompt|trigger|spark)ing|sees|led|caused|sent|left|results?|resulted|[-–—|])(?: |$)| (?:for|of) \$)`,
	// The end of what is told of a theft, where "from Drift" or "at Drift" would name another.
	"{end}", `(?:$|[,.;:!)]| (?:in|via|through|across|as|by|during|overnight|today|and|while|linked to (?:north|dprk|lazarus|hackers?|insiders?|an?|the|its|smart|private|leaked|stolen|compromised|oracle|bridge|validator|code|bug|vulnerab\w+)|triggers?|sparks?|prompts?|forces?|on (?:mon|tues|wednes|thurs|fri|satur|sun)day)\b)`,
	"{others}", `(?:users?|wallets?|traders?|whales?|accounts?|customers?)\b`,
	"{thief}", `["']?\b(?:(?:cyber-?)?(?:attackers?|hackers?|thie(?:f|ves)|criminals?)|exploiters?|robbers?|insiders?|(?:malicious|threat) actors?|lazarus(?: group)?|north koreans?|north korea|dprk)\b`,
	"{deed}", `["']?\b(?:hack(?:s|ing)?|exploits?|heist|theft|breach|cyber-?(?:attack|heist|theft)|attack|robbery|security incident)\b`,
	"{gone}", `(?:stolen|drained|siphoned|looted|pilfered|swiped)`,
	"{robs}", `\b(?:drain(?:s|ed|ing)?|siphon(?:s|ed|ing)?|steals?|stole|stealing|loot(?:s|ed|ing)?|swip(?:es?|ed)|pilfer(?:s|ed)?|grab(?:s|bed)?|extract(?:s|ed)?|takes?|took|(?:has|have|had) (?:\w+ )?(?:stolen|taken)|(?:makes?|made|gets?|got|walks?|walked) (?:off|away) with)\b`,
	"{sum}", `(?:[$£€₹]|us\$|rs\.? ) ?\d[\d.,]*(?:[- ]?(?:k|mn|mln|m|bn|b|thousand|million|billion|crore)\b)?\+?`,
	// What a thief takes: "over $200 million in user funds", "60,000 ETH", "5% of total assets".
	"{loot}", `{about}(?:{sum}|\d[\d.,]*k? [a-z]{2,8}\b|\d[\d.]*% of|(?:tens of |hundreds of )?(?:millions|thousands)|(?:(?:user|users'|customers?'?|client|crypto|digital|bridged) )*(?:funds?|assets?|crypto(?:currenc(?:y|ies))?|money|usdc|monero|xmr|hxmr|stablecoins?|deposits|tokens|coins)){of what}`,
	"{about}", `(?:(?:over|about|around|nearly|almost|roughly|some|up to|at least|more than|an estimated|estimated|another|as much as|all|the|a record) )*`,
	"{of what}", `(?:,? (?:mostly|in|of|worth|the|its|total|user|users'|customers?'?|client|crypto|cryptocurrenc(?:y|ies)|digital|bridged|usdc|usdt|eth|ether|ethereum|btc|bitcoin|monero|xmr|hxmr|stablecoins?|funds?|assets?|reserves|holdings|deposits|tokens|coins|money|dollars|and))*,?`,
	// How a theft is called, between its article and its name.
	"{how}", `(?:(?:an?|the|its|in|of|with|more than|over|almost|nearly|around|about|roughly|crypto's|history's|ever|first|second|another|new|fresh|worst|biggest|largest|major|massive|huge|serious|devastating|record|breaking|record-breaking|latest|overnight|ongoing|suspected|apparent|potential|possible|alleged|reported|sophisticated|bridge|wallet|hot|security|crypto|cryptocurrency|defi|digital|asset|exchange|smart|contract|private|key|social|engineering|governance|flash|loan|blockchain|multi-?million|north korea(?:n|-linked)|dprk-linked|validator|usdc|arbitrum|ether|ethereum|monero|xmr|treasury|multi-?sig|router|pool|oracle manipulation|reentrancy|cross-chain|on-?chain|supply[- ]chain|infrastructure|insider|user|customer|funds?|million|billion|dollar|estimated|worth|{sum})[- ])*`,
	"{has}", `(?: (?:is|was|were|has|have|been|being|gets?|got|just|now|also|again|reportedly|allegedly|apparently|officially|finally|suspected of|(?:suspected|believed|said|confirmed|appears|thought) to (?:be|have been)))*`,
	// HXMR by the names that headlines give it.
	"{hxmr}", `(?:\bhxmr\b|\bwrapped[- ]monero\b|\bmonero[- ](?:linked|backed) token\b)`,
	// It lost much of its value. Less than 40% can be Monero's own price. What comes before
	// the number keeps the decimals of 2.45% from reading as 45%.
	"{collapse}", `(?:^|[^\d.,])(?:[4-9]\d|100)(?:\.\d+)?%`,
	// Wagyu's own parts. The word alone also means beef.
	"{wagyu}", `\bwagyu(?:\.xyz)?(?:'s)?(?: (?:(?:monero |xmr )?bridge|protocol|exchange|swap|platform|reserves?|hot wallets?))?`,
)

// re reads a pattern. A shorthand may use others.
func re(pattern string) *regexp.Regexp { return regexp.MustCompile(`(?i)` + full(pattern)) }

func full(pattern string) string {
	for next := words.Replace(pattern); next != pattern; next = words.Replace(pattern) {
		pattern = next
	}
	return pattern
}

// A sentence that matches one of these reports no event, whatever else it says.
var noise = []*regexp.Regexp{
	// Price talk and analysis.
	re(`\b(?:price (?:prediction|analysis|forecast|outlook|target)|technical analysis|forecasts?|predict(?:s|ion|ions)?)\b`),
	// Explanations, opinion, advertising.
	re(`\b(?:explain(?:ed|er|s)?|opinion|guide|how to|how (?:we|they|i)\b|what is|what are|why|which|can still|holders can|where you can|deep dive|review(?:ed)?|sponsored|press release|giveaway|analysts? )`),
	// Lists.
	re(`\b(?:top|best) \d+\b|^\d+ (?:best|top|things|reasons|ways|privacy|coins|cryptos)\b|\bbest\b`),
	// Things that happened long ago, and stories about old events.
	re(`\b(?:(?:days?|weeks?|months?|years?) (?:later|ago|since|after .{0,40}\b(?:hack|exploit|attack|theft|heist|breach|incident|outage|crash|collapse|ban|de-?list\w*))|a year on|anniversary|since (?:the |its |binance|kraken|20\d\d)|(?:in|of|back in) 20(?:1\d|2[0-6])|last (?:year|month|week)|recap|round-?up|retrospective|history of|post-?mortem|victims|lessons?|timeline)\b`),
	// XMR1 is Wagyu's old token. It was drained in November 2026 and is gone.
	re(`\bxmr1\b`),
}

// A clause that matches one of these is cut before the rest of the sentence is read,
// so that "Binance to delist Monero, price could fall" still counts.
var hollow = []*regexp.Regexp{
	// Questions. "Binance delists Monero: the end?" still says the first part.
	re(`\?`),
	// Speculation.
	re(`\b(?:could|might|would|if|fears?|feared|rumou?r(?:s|ed)?|speculat\w+|possibl[ey]|potential(?:ly)?|risks? of)\b|\bmay (?:[^\d ]|$)`),
	// Denials and reassurance.
	re(`\b(?:den(?:y|ies|ied)|no plans?|will not|won't|not (?:be )?(?:delisting|delisted|affected|hacked)|unaffected|fake|false(?:ly)?|hoax|debunk\w*|refut\w+|overstat\w+|no evidence|thwart\w*|foiled|publicity stunt)\b`),
	// The trouble is over.
	re(`\b(?:resum(?:e|es|ed|ing)|restor(?:e|es|ed|ing)|reopen(?:s|ed)?|resolved|recover(?:s|ed|y)?|lifts?|lifted|revers(?:es|ed)|back online)\b`),
	// A pointer to an explanation: "Hyperliquid hacked: here's what we know so far".
	re(`^ ?(?:and |now )?(?:here's (?:why|how|what)|what (?:it|this|that|we|you|happen\w*|to)\b|how (?:did|it|this|that)\b|everything you)|\bwhat .{0,60} means?\b|\b(?:what|things) (?:you need )?to know\b`),
	// A pointer back to something that is known already.
	re(`^ ?(?:after|following) (?:(?:the|its|last) .*|an? [^$£€₹]*)\b(?:hack|exploit|attack|breach|incident|theft|delisting|ban)\b`),
	re(`^ ?(?:after|following) (?:\$[\d.]+ ?(?:m|mn|million)? )?(?:hxmr|wagyu) (?:hack|exploit)\b`),
}

// A rule says what a sentence reports. The first row that matches wins, so the
// narrower rows stand above the wider ones.
type rule struct {
	kind   string
	weight int
	all    []pattern // every one must match
	not    pattern   // and this one must not
	text   bool      // read the whole item, not one sentence
	why    string
}

// A pattern is compiled at its first use, so that a command that rates no news does not wait
// for all of them.
type pattern func() *regexp.Regexp

func later(text string) pattern { return sync.OnceValue(func() *regexp.Regexp { return re(text) }) }

func row(kind string, weight int, why string, all ...string) rule {
	r := rule{kind: kind, weight: weight, why: why}
	for _, p := range all {
		r.all = append(r.all, later(p))
	}
	return r
}

func (r rule) unless(text string) rule { r.not = later(text); return r }
func (r rule) overText() rule          { r.text = true; return r }

// Ways to say that Monero leaves an exchange.
const (
	leaves = `{delists}{private}|{private}(?: (?:is|will be|to be|gets?|being|was|has been))? {delisted}|{delists}.{0,40}\bincluding (?:privacy (?:coins?|tokens?) |\$?[a-z0-9]{1,12}(?:,| and| &) ?|and )*{xmr}|\bbe delisted: (?:.{0,900}\W)?{xmr}|\b(?:ends?|ending|halts?|ceases?) {xmr} (?:spot )?trading\b|\bend (?:to|of) {xmr} (?:spot )?trading\b|{xmr}.{0,60}\b(?:as|after)\b.{0,40}{top}.{0,40}\bde-?list|{xmr}.{0,30}\b(?:drops?|falls?|slides?|sinks?|plunges?|tumbles?|slumps?|crashes|dips?|tanks?|sheds|declines?)\b.{0,40}\b(?:on|as|after|following|amid)\b.{0,40}{top}.{0,40}\bde-?list|{top}.{0,40}\bde-?list(?:ing)?\b.{0,20}(?:hits?|sends?) {xmr}`
	// Price talk right after the name shows that the name is not what leaves.
	priceUp = `{xmr}(?:'s price)? (?:rall|surg|gain|jump|climb|rise|soar)|(?:\band|,) (?:will )?(?:lists?|adds?) `
)

// Ways to say that a place was robbed: Hyperliquid, which holds the hedge and the dollars,
// or Wagyu, which holds the Monero behind HXMR. They come from what papers wrote about real
// thefts (testdata/thefts.txt), and say that the place is the one that lost: a hacker also
// trades there, and its users and the projects on it are robbed too.
const (
	// A thief or a theft is named.
	robbed = `{victim}{has} (?:hit|struck|rocked|shaken|targeted|rattled) (?:by|with|in) {how}{deed}` +
		`|{victim}{has} (?:suffers?|suffered|suffering|confirms?|confirmed|reports?|reported|reveals?|revealed|discloses?|disclosed|admits?|admitted|acknowledges?|deal(?:s|ing) with|reel(?:s|ing) from|victim (?:of|to)|(?:falls?|fell) victim to) {how}{deed}` +
		`|{victim}{has} (?:investigat(?:es|ed|ing)|prob(?:es|ing)|looking into) {how}{deed}{end}|{victim}{has} warn(?:s|ed|ing)? of (?:(?:an?|the|its|suspected|ongoing) )*(?:hack|breach|security incident)(?:{end}| after\b)|{victim}{has} hit by [^,;:]{3,40}, {loot}{has} {gone}{end}` +
		`|{victim}{has} (?:loses?|lost|losing) {loot} (?:in|to|after|following|from|through|due to) (?:{how}(?:{thief}|{deed})|["']?unauthori[sz]ed)` +
		`|{victim}{has} (?:suffers?|suffered|reports?|reported|confirms?|confirmed|faces?|faced|takes?|took|hit (?:by|with)) {how}(?:loss(?:es)?|drain) (?:in|to|after|following|from|through|due to) {how}(?:{thief}|{deed})` +
		`|{victim}{has} (?:hacked|exploited|breached|compromised|robbed of {loot}|cleaned out (?:for|of) {loot}|emptied (?:in|by) {how}(?:{thief}|{deed}))` +
		`|{victim}{has} (?:says?|said|confirms?|confirmed|reports?|reveals?|admits?|discloses?)(?: that)? (?:{loot}{has} (?:{gone}|lost|missing)\b|{how}(?:{thief}|{deed}) {robs} {loot}|it(?:'s)?{has} (?:hacked|exploited|breached|robbed|lost {loot} (?:in|to) {how}(?:{thief}|{deed}))|[^,;:]{1,50} (?:led to|caused|resulted in) {how}{sum} {how}{deed})` +
		`|{victim}(?::| [-–—])?{has} {about}{sum}{of what}{has} {gone}{end}` +
		`|{victim} {how}(?:hack|exploit|heist|theft|breach|cyber-?attack)\b` +
		`|{victim} {how}attack\b.{0,30}(?:{sum}|{gone})|(?:{sum}|{gone}).{0,40} {it} {how}attack\b` +
		// It stops, or its token falls, because of one.
		`|{victim}{has}(?: [a-z]+ly)? (?:(?:halts?|halted|pauses?|paused|suspends?|suspended|stops?|stopped|disables?|disabled|shuts? down|offline|goes (?:offline|down)|went (?:offline|down))(?: [\w-]+){0,4}?|(?:freezes?|froze|frozen)(?: (?:all|its|the|user|customer|trading|withdrawals?|deposits?|transactions?|transfers?|operations?|services?|markets?|accounts?|bridge|contracts?|platform|protocol|network|chain|and))*) (?:after|as|amid|following|over|due to) (?:{how}(?:{thief}|{deed})(?: {robs} {loot})?|{loot}{has} {gone}|(?:an? )?(?:leaked|stolen|compromised) [\w' -]{3,40} (?:leads? to|led to|causes?|caused|drains?|drained) (?:{how}{deed}|{loot})){end}` +
		`|{victim}(?: (?:native |governance )?(?:token|coin|price))? .{0,20}{collapse}.{0,20} (?:after|as|amid|following) {how}(?:{thief}|{deed}) {robs} {loot}{end}` +
		// The place is the one from which it was taken.
		`|\b(?:hack|exploit|heist|theft|breach|cyber-?attack) (?:at|of|from|against|hits?|rocks|strikes) {of it}|(?:^|[^s'\w\s] ?|[^s] |[^']s )attack (?:on|against) {of it}` +
		`|\b(?:(?:hack|exploit|heist|theft|breach|cyber-?attack) (?:at|of|on|against)|attack (?:on|against)) {the it} {robs} {loot}{end}` +
		// "Hack on Hyperliquid", and not "Hypervault hack on Hyperliquid" or "theft on Hyperliquid".
		`|(?:^|[^\w\s] ?|\b(?:for|to|behind|after|following|by|with|from|over|amid|confirms?|reports?) )(?:(?:an?|the|over|nearly|about|{sum}|million|billion|record|biggest|largest|worst|massive|major|huge|new|latest|suspected|alleged|apparent|reported|crypto|bridge|north korean|dprk)[- ])*(?:hacks?|exploit|breach|heist) on {of it}` +
		`|(?:{thief}|{deed})(?: [\w-]+){0,4}? {robs} {loot} from {of it}` +
		`|{thief}(?: \w+){0,3}? (?:(?:drain|hack|exploit|rob|breach|loot|hit|attack)(?:e?s|b?ed)?|empt(?:y|ies|ied)) {of it}` +
		`|(?:{thief}|{sum}).{0,30} (?:after|by) (?:breaching|hacking|exploiting|draining|compromising|attacking|gaining (?:control of|access to)) {of it}` +
		`|{sum} lost (?:by|at|from) {the it} (?:in|to) {how}(?:{thief}|{deed})` +
		`|{victim} (?:hackers?|attackers?|exploiters?) {robs} {loot}`
	// It was none, or only talk of one, or one elsewhere, or data were taken.
	notRobbed = `\b(?:baseless|unfounded|nonsense|untrue|overblown)\b|{deed} (?:allegations?|accusations?|concerns?|fears?|scares?|threats?)\b|\bhackers? claims?\b|\bdata (?:breach|leak|theft)\b` +
		`|\b(?:hack|exploit|heist|theft)(?:[- ](?:proof|free|resistant)\b| of traditional\b| claims?(?:$|[,:;]| (?:(?:spark|surface|circulate|spread|swirl|rattle|trigger|cause|send|rock|sink)s?|by|from|about|on)\b))` +
		`|\bno {place} (?:hack|exploit|theft)\b|\b(?:hack|exploit|theft) d(?:id|oes)(?: not|n't) (?:affect|touch|reach|hit) (?:its bridge|the bridge|{place})` +
		`|\b{place}(?:'s)? {others}`
	// Its money is gone, and nobody is named.
	emptied = `(?:{gone}|{sum}(?: [\w-]+){0,4}? exploited)(?: by [^,;]{1,40}?)? from {of it}|{loot} (?:vanish(?:es|ed)?|disappear(?:s|ed)?|missing) from {of it}|\b(?:steals?|stole) {loot} from {of it}` +
		`|{victim}(?: (?:funds?|assets|deposits))?{has} (?:stolen|drained|looted|emptied of {sum})`
	// It is not, or it left by itself or for a rival.
	notEmptied = `\b(?:nothing|no (?:\w+ )?(?:funds?|money|assets?|coins?|monero|xmr|hxmr|usdc)|share|volumes?|liquidity|profits?|open interest|tvl|users|traders) (?:\w+ ){0,2}?(?:{gone}|missing)\b.{0,40}? from\b` +
		`|\bdrained (?:of (?:liquidity|volume|users)|by (?:rivals|withdrawals|outflows|redemptions))\b` +
		`|\b(?:vanish|disappear)\w* from .{0,60}\b(?:redemptions?|withdrawals?|outflows?|traders|rivals?)\b` +
		`|\b(?:rivals?|competitors?|aster|lighter|edgex|paradex|dydx|jupiter|binance|coinbase|robinhood|stablecoins?(?: \w+)?|circle|tether) (?:steals?|stole)\b` +
		`|\b{place}(?:'s)? {others}`
)

const (
	hyperliquid = `(?:hyperliquid|hypercore)`
	// Other people's DeFi runs on Hyperliquid's chain.
	onIt     = `|\bhyperliquid defi (?:protocol|platform|service|exchange|dex)\b`
	wagyuXYZ = `wagyu(?:\.xyz)?`
	beef     = `|\b(?:beef|cattle|steak|burger|farm|restaurant|ranch)\b`
	// Thieves also take the beef, but not millions of it.
	notTheBeef = `\b(?:hack|exploit|breach|drain|attack|compromis|empt|lazarus|north korea|dprk|crypto|monero|h?xmr|swap|bridge|exchange|platform|protocol|network|wallet|token|usdc|reserve|contract|hyperliquid|defi)|\b(?:funds|withdrawals?|deposits?)\b|\d ?(?:m|mn|bn?|million|billion)\b`
)

// of names the place in one of these.
func of(place, pattern string) string { return strings.ReplaceAll(full(pattern), "{place}", place) }

// These titles are how exchanges say that a coin leaves them: "Binance Will Delist ANT,
// MULTI, VAI, XMR on 2024-02-20". The rules below also know what others write about it, and
// what comes close to it. The bot's forecast needs the thing itself.
var (
	leavesUs = re(`^(?:st: )?(?:(?:binance|kucoin|htx|bitfinex) (?:will|to) delist|(?:(?:announcement|notice) on (?:the )?)?delisting of|bitfinex token delisting announcement\. the following (?:tokens?|assets?|coins?) (?:are to|will) be delisted:)` +
		` (?:[^/]*(?:,|、|&|\band|\bincluding) ?)?(?:the )?(?:monero|xmr) ?(?:\([^)/]*\) ?)?(?:$|[,.、&]|(?:and|projects?|on)\b)`)
	// besides are the markets and products that can end while the coin stays. The rules below
	// know some more, and the countries.
	besides = re(`\b(?:futures|perpetuals?|margin|contracts?|pairs?|products?|earn|convert|loans?|collateral|grid|copy trading|leveraged?|options|alpha|cards?|p2p|otc|pay|wallet)\b`)
)

func removal(title string) bool {
	return leavesUs.MatchString(title) && !besides.MatchString(title)
}

var rules = []rule{
	// Hyperliquid holds the hedge. Without its XMR perp the bot cannot work.
	row(hlTrouble, bot.Critical, "the hedge loses its market",
		`\bhyperliquid\b.*(?:{delists}{xmr}|{xmr}(?: perps?| perpetuals?)?(?: (?:is|will be|to be))? {delisted})`),
	row(hlTrouble, bot.Critical, "Hyperliquid stands still",
		`{hl}(?: (?:is|was|has been|have been|gets?|got|reports?|suffers?|experiences?|experienced|experiencing|faces?|hit by|in))?(?: an?)?(?: (?:brief|short|temporary|partial|major|\w+[- ](?:second|minute|hour|day)s?(?:[- ]long)?))? (?:halt(?:s|ed)?$|outage|downtime|order (?:execution |placement )?(?:issues|problems|failures|delays)|offline|(?:is|goes|went) down|(?:is |goes |went )offline|stop(?:s|ped)? producing blocks|halts? (?:block production|the (?:chain|network)))`).
		unless(`\bhyperliquid(?:-based| (?:trader|user|whale|wallet|token|ecosystem|protocol|project|lending|defi))|{hl}(?: (?:is|was|goes|went))? down (?:\d|by )`),
	row(hlTrouble, bot.Critical, "money cannot move or orders cannot be placed",
		`{hl}(?: (?:is|has|have))?(?: temporarily| briefly)? (?:halt(?:s|ed)?|paus(?:es|ed)|suspend(?:s|ed)?|shuts? down|fr(?:eezes|oze|eeze)) (?:(?:all|some) )?(?:trading|transactions|withdrawals?|deposits?|operations|services?|bridge|the (?:bridge|network|chain))\b|\b(?:trading|withdrawals?|deposits?|bridge)(?: (?:is|are|was|were|has been|have been))? (?:halted|paused|suspended|frozen) (?:on|at|by) hyperliquid\b`).
		unless(`(?:trading|withdrawals?|deposits?) (?:of|in|for) `),
	row(hlTrouble, bot.Critical, "Hyperliquid stands still",
		`\b(?:outage|halt) (?:hits?|on|at|of) (?:the )?hyperliquid\b`).
		unless(`hyperliquid(?:-based| (?:trader|user|whale|wallet|token|ecosystem|protocol|project|lending|defi|evm))`),
	row(hlTrouble, bot.Serious, "Hyperliquid's own notice says that something is wrong",
		`^hyperliquid: .*(?:\b(?:network|chain|l1|mainnet|bridge|api|hypercore|trading|withdrawals?|deposits?|servers?)\b.{0,60}\b(?:outage|halted|paused|suspended|degraded|disrupt(?:ed|ion)|exploit(?:ed)?|incident|delays|errors)\b|\b(?:outage|disruption|incident)\b)`).
		unless(`\b(?:MON|support for)\b`),
	row(hlTrouble, bot.Worth, "the margin of the hedge changes",
		`\bhyperliquid\b.*\b(?:leverage|margin)\b.*{xmr}|\bhyperliquid\b.*{xmr}.*\b(?:leverage|margin)\b`).
		unless(`\b(?:long|short|trader|whale)\b`),

	row(hlTrouble, bot.Critical, "the hedge cannot be traded",
		`{hl} (?:halt(?:s|ed)|paus(?:es|ed)|suspend(?:s|ed)) (?:{xmr}(?: perps?| perpetuals?)? trading|trading (?:of|in) {xmr})`),
	row(hlTrouble, bot.Critical, "Hyperliquid is robbed", of(hyperliquid, robbed)).unless(of(hyperliquid, notRobbed) + onIt),
	row(hlTrouble, bot.Critical, "Hyperliquid is robbed", of(hyperliquid, emptied)).unless(of(hyperliquid, notEmptied) + onIt),

	// Wagyu holds the Monero behind HXMR. Trouble there can take HXMR to nothing.
	row(wagyu, bot.Critical, "Wagyu closes or loses its bridge",
		`{wagyu}(?: (?:is|was|has been|gets?|got))? (?:insolvent|seized|sanctioned|shut(?:s|ting)? ?down|rug)|\braid (?:on|of|at) (?:the )?{wagyu}|\bwagyu\b.{0,30}\bbridge\b.{0,20}\b(?:hacked|exploited|drained|compromised)|\bwagyu\b.{0,20}\b(?:founder|team|operator)s? (?:is |was |has been )?arrested`).
		unless(`\b(?:beef|cattle|steak|burger|farm|restaurant|ranch)\b`),
	row(wagyu, bot.Critical, "Wagyu is robbed", of(wagyuXYZ, robbed), notTheBeef).unless(of(wagyuXYZ, notRobbed) + beef),
	row(wagyu, bot.Critical, "Wagyu is robbed", of(wagyuXYZ, emptied), notTheBeef).unless(of(wagyuXYZ, notEmptied) + beef),
	row(wagyu, bot.Serious, "Wagyu stops or leaks",
		`{wagyu}(?: (?:is|was|has been|has|goes|went))? (?:paus(?:es|ed)|suspend(?:s|ed)|halt(?:s|ed)|offline|down|frozen|freezes|outage|breached|leak(?:s|ed)?)|{wagyu}.{0,30}\b(?:withdrawals?|deposits?|redemptions?) (?:are |is |have been )?(?:paused|suspended|halted|frozen|closed)`).
		unless(`\b(?:beef|cattle|steak|burger|farm|restaurant|ranch)\b|down (?:\d|by )`),

	row(wagyu, bot.Serious, "data or money got out of Wagyu",
		`{wagyu}(?: \w+){0,2} breach\b|{wagyu}(?: (?:confirms?|suffers?|reports?))?(?: an?)? (?:data )?(?:leak|breach)`).
		unless(`\b(?:beef|cattle|steak|burger|farm|restaurant|ranch)\b`),

	// HXMR itself. In November 2026 its predecessor XMR1 lost 99% of its value in half an
	// hour, after somebody got hold of five million of it.
	row(hxmrDoubt, bot.Critical, "HXMR lost most of its value or was taken",
		`{hxmr}.{0,40}\b(?:plunges?|collapses|crashes|plummets?|drops?|falls?|sinks?|tanks?|loses)\b.{0,20}?{collapse}|\b(?:sinks?|sends?) hxmr\b.{0,30}?{collapse}|\bhxmr(?: token)? (?:collapses|implodes|hack\b|exploit\b)|{hxmr}.{0,20}\b(?:goes|falls|drops|crashes|sinks|plunges) to (?:near |almost )?(?:zero|nothing)\b|{thief}.{0,50}\b(?:received|receives?|minted|mints?|stole|steals?|dumps?|dumped|sold|sells?)\b.{0,20}{hxmr}`).
		unless(`\b(?:volumes?|liquidity|supply|interest|fees?|holdings)\b`),
	row(hxmrDoubt, bot.Critical, "HXMR may stop being worth one Monero",
		`\bhxmr\b.{0,60}\b(?:de-?pegs?|de-?pegged|loses? (?:its )?peg|unbacked|not backed|insolven\w+|hacked|exploit(?:ed)?|drained|stolen|frozen|minted)\b|\b(?:de-?peg|exploit|hack|drain|insolvency) (?:of|on|in) (?:the )?hxmr\b`),
	row(hxmrDoubt, bot.Serious, "somebody doubts what stands behind HXMR",
		`\bhxmr\b.*\b(?:reserves?|backing|redemptions?|discount|doubts?|questions?|warn(?:s|ing)?)\b|\b(?:reserves?|backing|redemptions?|doubts?|questions?|warn(?:s|ing)?)\b.*\bhxmr\b`),

	// The other side of the pair is USDC.
	row(usdcDepeg, bot.Critical, "HXMR/USDC reprices when the dollar side breaks",
		`\busdc\b(?: stablecoin)?(?: (?:is|has))? (?:de-?pegs|de-?pegged|de-?pegging|loses? (?:its )?(?:\$1 |dollar )?peg|lost (?:its )?(?:\$1 |dollar )?peg|breaks? (?:its )?(?:peg|buck)|(?:falls?|drops?|slips?|plunges?|trades?) (?:below|under|to) \$0\.(?:[0-8]\d*|9[0-7]\d*))|\bcircle (?:is )?(?:insolvent|bankrupt|files? for bankruptcy)`),

	// An exchange removes Monero. The study's two cases moved the price 22% and 13%.
	row(delisting, bot.Worth, "one trading pair goes, the coin stays",
		`{delists}.{0,30}{xmr}/[a-z]{3,5}|{delists}.{0,20}{xmr}[- /](?:trading )?pairs?\b|{xmr}/[a-z]{3,5}.{0,30}{delisted}`),
	row(delisting, bot.Worth, "it has gone already",
		`{xmr}`, `\b(?:has|have) (?:been )?(?:de-?listed|removed)\b|\bcomplet(?:es|ed|ion of)(?: the)? (?:de-?listing|removal)\b`),
	row(delisting, bot.Worth, "a loan, savings or other side product drops it, trading stays",
		`{delists}.{0,80}{xmr}|{xmr}.{0,40}{delisted}`, `\b(?:earn|staking|savings?|loans?|lending|collateral|borrow\w*|trading bots?|copy trading|convert|launchpool|alpha|auto-invest|payments?|cards?|gift)\b`),
	row(delisting, bot.Serious, "a futures or margin market goes, spot trading stays",
		`{delists}.{0,40}{xmr}|{xmr}.{0,40}{delisted}`, `\b(?:futures|perpetuals?|perps?|margin|contracts?|derivatives?|inverse|swaps?|options)\b`).unless(priceUp),
	row(delisting, bot.Worth, "a delisting for one country moved the price very little",
		leaves, `\b(?:eea|eu|uk|us users|europe(?:an)?|ireland|belgium|spain|spanish|france|french|german(?:y)?|ital(?:y|ian)|poland|polish|dutch|netherlands|turk(?:ey|ish)|brazil(?:ian)?|singapore|hong kong|japan(?:ese)?|australian?|dubai|korean?|canad(?:a|ian)|indian?|(?:users|customers|clients) (?:in|from|residing)|residents|based (?:users|customers|clients))\b`).unless(priceUp),
	row(delisting, bot.Critical, "a delisting at a top exchange moved the price 10% in a minute",
		leaves, `{top}`).unless(priceUp),
	row(delisting, bot.Worth, "a small exchange, or no exchange named",
		leaves).unless(priceUp),

	// Attacks on the Monero chain moved the price a little and slowly.
	row(chainAttack, bot.Critical, "money was spent twice",
		`{xmr}`, `\bdouble[- ]spen[dt]\w*\b.{0,40}\b(?:confirmed|detected|observed|hits?|succe\w+)|\b(?:confirmed|successful) double[- ]spend`),
	row(chainAttack, bot.Serious, "the chain is attacked or rewritten",
		`{xmr}`, `\b51%["”' ]{0,2}(?:attack|takeover|control|hash)|\b(?:qubic|hash ?rate)\b.{0,40}\b51%|\b51% of (?:the )?(?:monero|network|hash)|\bmajority (?:hash ?rate|attack|control)|\bre-?org(?:s|ani[sz]ation)?\b|\bdouble[- ]spend|\bselfish[- ]min|\b(?:network|chain|blockchain) (?:is )?under attack|\bqubic\b.{0,40}\b(?:attacks?|takes? over|takeover|control)`).
		unless(`\b(?:propos\w+|defen[cs]\w+|protect\w*|prevent\w*|resist\w*|mitigat\w+|research\w*|paper|study|solution|fix(?:es|ed)?|failed|claim(?:ed)? (?:was|is)|disput\w+)\b`),

	// Faults in Monero's software. Malware that mines Monero is not one of them.
	row(chainBug, bot.Critical, "new coins could have been made from nothing",
		`{xmr}`, `\b(?:inflation|counterfeit\w*) (?:bug|flaw|vulnerability|exploit)|\bunlimited (?:minting|supply bug)|\bhidden inflation\b`).
		unless(`\b(?:malware|botnet|cryptojack\w*|miners?|mining|fix(?:es|ed)?|patch(?:es|ed)?|prov\w+ no|rules? out)\b`),
	row(chainBug, bot.Serious, "the software or the chain needs an urgent change",
		`^monero(?: release)?: .*(?:\bcritical (?:bug|flaw|vulnerabilit\w+|fix|update|release|security|patch)|\bemergency\b|\burgent(?:ly)?\b|upgrade (?:immediately|as soon as possible))|\b(?:critical|severe|emergency) (?:bug|flaw|vulnerability|exploit|patch|update|release|hard ?fork) (?:in|for|to|on|hits?) (?:the )?{xmr}|{xmr}(?: (?:network|protocol|blockchain))?(?: developers?(?: \w+){0,3})?(?: an?)? (?:critical|severe|emergency) (?:bug|flaw|vulnerability|patch|update|release|hard ?fork)|{xmr}(?: (?:network|blockchain|chain))? (?:halt(?:s|ed)|stall(?:s|ed)|stops? producing blocks|chain split|splits in two)|\bchain split (?:on|in) {xmr}|\b(?:critical|severe) {xmr} (?:bug|flaw|vulnerability|exploit|patch|update)`).
		unless(`\b(?:malware|botnet|cryptojack\w*|xmrig|ransomware|wallet)\b`),
	row(chainBug, bot.Worth, "a fault that is not called critical, or one in a wallet",
		`{xmr}(?: (?:network|protocol|blockchain|daemon|consensus|wallet|gui|cli|software))? (?:bug|flaw|vulnerability)\b|\b(?:bug|flaw|vulnerability) (?:in|on) (?:the )?(?:\w+ )?{xmr}`).
		unless(`\b(?:malware|botnet|cryptojack\w*|xmrig|ransomware)\b`),

	// Exchanges closing Monero deposits or withdrawals.
	row(deposits, bot.Worth, "planned work or a network upgrade",
		`{xmr}`, `\b(?:deposits?|withdrawals?)\b`, `\b{stopped}\b`, `\b(?:upgrade|hard ?fork|scheduled|maintenance)\b`),
	row(deposits, bot.Serious, "a venue shuts the door to the chain",
		`{xmr}`, `\b{stopped}\b.{0,50}\b(?:deposits?|withdrawals?)\b|\b(?:deposits?|withdrawals?|funding)\b.{0,50}\b{stopped}\b`).
		unless(`\b(?:stolen|hacker|launder\w+)\b|\b(?:flee|fled|flock|turn|move|rush)\w* (?:to|into) `),
	row(deposits, bot.Worth, "deposits or withdrawals are slow",
		`{xmr}`, `\b(?:deposits?|withdrawals?|funding)\b.{0,30}\b(?:delay(?:s|ed)?|issues?|degraded)\b`),

	// Stolen money going into Monero lifted the price and then dropped it.
	row(theft, bot.Serious, "a large theft is being swapped into Monero",
		`\b(?:stolen|hack(?:er|ers|ed)?|exploit(?:er|ed)?|launder\w*|heist|theft|thie(?:f|ves)|illicit|drain(?:er|ed)?)\b`,
		`\b(?:into|to|for|via|through|buys?|buying|bought) (?:monero|xmr)\b|\bmonero laundering\b`, `{big}`).overText(),
	row(theft, bot.Worth, "stolen money goes into Monero",
		`\b(?:stolen|hack(?:er|ers|ed)?|exploit(?:er|ed)?|launder\w*|heist|theft|thie(?:f|ves)|illicit|drain(?:er|ed)?)\b`,
		`\b(?:into|via|through) (?:(?:ethereum|bitcoin|eth|btc) and )?(?:monero|xmr)\b|\b(?:to|for|buys?|buying|bought) (?:monero|xmr)\b|\bmonero laundering\b`).overText(),

	// Rules against Monero work slowly.
	row(regulation, bot.Worth, "a plan, or a rule that starts years from now",
		`{private}`, `\bban(?:s|ned|ning)?\b|\bprohibit\w*|\boutlaw\w*|\bsanction\w*|\brestrict\w*|\bprison\b|\bcriminali[sz]\w*`,
		`\b(?:bill|to be banned|propos\w+|plans?|planned|draft|consider\w*|seeks?|calls? for|urges?|debat\w+|by 20\d\d|from (?:july )?202[7-9]|in 202[7-9])\b`),
	row(regulation, bot.Serious, "a state forbids or punishes the use of Monero",
		`\b(?:bans|banned|outlaws|outlawed|prohibits|prohibited|sanctions|sanctioned|criminali[sz]es)\b.{0,50}{private}|{private}(?: (?:is|are|was|were|now|officially|have been|has been))? (?:banned|outlawed|prohibited|sanctioned|illegal)\b`),
	row(regulation, bot.Serious, "a regulator goes after Hyperliquid",
		`\b(?:sec|cftc|ofac|treasury|doj|prosecutors?|regulators?)\b.{0,40}\b(?:sues?|charges?|sanctions?|investigat\w+|probes?)\b.{0,30}\b(?:hyperliquid|wagyu)\b|\b(?:hyperliquid|wagyu)\b.{0,20}\b(?:sanctioned|charged|sued) by\b`),
	row(regulation, bot.Worth, "talk of rules about Monero",
		`{private}`, `\b(?:ban|bans|banned|banning|crackdown|cracks down|sanctions?|restrictions?)\b`),

	// Releases. A routine one is noise.
	row(release, bot.Worth, "a release that closes a hole, or a change of the rules of the chain",
		`^monero(?: release)?: .*\b(?:vulnerabilit\w+|security (?:fix|issue|patch)|privacy (?:leak|bug)|hard ?fork|network upgrade)\b`),
	row(release, bot.Noise, "a routine release", `^monero release: `),

	// A new market raises the price, often before the news.
	row(listing, bot.Worth, "a top exchange takes Monero on",
		`{top}(?: \w+)? (?:will )?(?:re-?)?(?:lists?|listing|adds?)(?: spot)?(?: trading (?:for|of))? (?:privacy coin )?{xmr}|{xmr}(?: (?:is|will be|to be|gets?))? (?:re-?)?listed (?:on|by) {top}|{xmr} (?:re-?)?listing (?:on|at) {top}|{top}(?: \w+)? (?:announces )?(?:re-?)?listing of {xmr}`).
		unless(`\b(?:margin|fees?|promotion|futures|perpetuals?|pairs?)\b`),
}

var (
	// subject is what the bot cares about. USDC alone is not: it is in every story.
	subject = re(`{xmr}|\bhxmr\b|\bwagyu\b|\bhyperliquid\b|\bhypercore\b|\bprivacy[- ](?:coins?|tokens?)\b`)
	// named is every name that a rule asks for.
	named = re(`monero|xmr|hxmr|wagyu|hyperliquid|hypercore|privacy|usdc|circle`)
	// eventWord lets the first lines speak for a title that names no subject.
	eventWord = re(`\b(?:de-?list\w*|halt\w*|suspend\w*|hack\w*|exploit\w*|attack\w*|ban(?:s|ned)?|launder\w*|stolen|bug|vulnerab\w+|outage|de-?peg\w*|drain\w*)\b`)
)
