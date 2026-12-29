package news

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
)

const (
	none     = bot.Noise
	worth    = bot.Worth
	serious  = bot.Serious
	critical = bot.Critical
)

// titles are real headlines and the kind of headline that the sources write.
var titles = []struct {
	title  string
	kind   string
	weight int
}{
	// An exchange removes Monero.
	{"OKX to delist slew of altcoins, including privacy coins Monero, Zcash and Dash", delisting, critical},
	{"KuCoin to End Monero Trading Nov. 30", delisting, critical},
	{"Monero (XMR) To Be Delisted On Binance. Here's when and why", delisting, critical},
	{"Binance Delists Monero: The End of Privacy Cryptos?", delisting, critical},
	{"Hyperliquid Temporarily Paused Some Withdrawals as Popcat Trader Draws Scrutiny", hlTrouble, critical},
	{"Wagyu Confirms Data Leak Exposing Monero Swap Records", wagyu, serious},
	{"Monero Suffers 51% Attack: A $300 Million Takeover?", chainAttack, serious},
	{"Monero Jumps 51% After 'Suspicious Transfer' of $333M in Bitcoin", "", none},
	{"Monero miners lampoon Qubic's thwarted 51% attack as publicity stunt", "", none},
	{"USDC depeg event: Fed Reserve paper uncovers practical insights", "", none},
	{"Coinbase allegedly offered Circle $3B lifeline during USDC depeg", "", none},
	{"What KuCoin's Monero delisting means for liquidity", "", none},
	{"Exchange giant OKX says goodbye to Monero, Zcash and Dash", delisting, critical},
	{"KuCoin to Remove XMR From Trading Platform", delisting, critical},
	{"Critical Monero bug could allow theft of funds; upgrade now", chainBug, serious},
	{"North Korean hackers steal $300M from Hyperliquid bridge", hlTrouble, critical},
	{"Hyperliquid halts XMR perp trading", hlTrouble, critical},
	{"$120M crypto heist: attacker buying Monero, XMR jumps 30%", theft, serious},
	{"French Bill: 5 Years in Prison for Using Privacy Coins - Reclaim The Net", regulation, worth},
	{"Why the delisting of Monero matters", "", none},
	{"Monero Delisting Wave: Which Exchanges Still List XMR", "", none},
	{"Bitcoin exchange suspends withdrawals, users flee to Monero", "", none},
	{"Binance Will Delist XYZ, and Lists Monero Futures", "", none},
	{"Binance could delist Monero", "", none},
	{"Binance Will Delist ANT, MULTI, VAI, XMR on 2024-02-20", delisting, critical},
	{"Binance to delist Monero and three other tokens", delisting, critical},
	{"KuCoin Will Delist Monero (XMR)", delisting, critical},
	{"KuCoin to delist XMR, price could fall further", delisting, critical},
	{"Monero to be delisted from OKX in January", delisting, critical},
	{"OKX delists privacy coins including Monero", delisting, critical},
	{"Kraken announces Monero delisting", delisting, critical},
	{"HTX to Delist 12 Cryptos Including PANTHER, REI, XMR, WSDM, ROUTE", delisting, critical},
	{"HTX to Delist 11 Cryptos Including WBT, DSYNC, SYS, and XMR", delisting, critical},
	{"HTX to Delist 11 Cryptos Including WBT, DSYNC, AL, SWAP, SYS, FIO, IDEX, and MVL", "", none},
	{"HTX to Delist 18C、XMR、BKBT、CUBE 、DATX、EGCC and TRIO", delisting, critical},
	{"HTX has Delisted XMR(Monero)", delisting, worth},
	{"HTX to Remove XMR from Earn Products", delisting, worth},
	{"Binance Will Delist COS, D, HIGH, XMR on 2026-06-19", delisting, critical},
	{"Binance Staking to Delist XMR, TRU, VITE, ANC & MIR", delisting, worth},
	{"Binance VIP Loan Will Delist TUSD and XMR from Eligible Collateral Asset List - 2026-03-30", delisting, worth},
	{"Bybit: Delisting of CBK,FLIP,FUEL,OL,PAAL,SAROS,XMR", delisting, critical},
	{"Bybit: Delisting of SRMUSDT and XMRUSDT Contracts", delisting, serious},
	{"Kraken is delisting WBT, RIVER, XMR and Q for clients residing in the European Economic Area", delisting, worth},
	{"Notice on Discontinuation of XMR Services for Existing Spain-Based Users", "", none},
	{"Bybit: Discontinuation of MOVR, INIT, XMR, CORE as Collateral and Lending Asset", "", none},
	{"Binance Will Delist COS, D, HIGH on 2026-06-19", "", none},
	{"HTX to Delist BASEBOT, EM, JENNER and NBS", "", none},
	{"HTX: XMR Carnival Is Live! Mega Rewards Up for Grabs", "", none},
	{"HTX to Support the XMR(Monero) Network Upgrade", "", none},
	{"[HTX Collateral Swap] Year-End Exclusive: Get 50% Interest Rebate on XMR, Lowest Market Rates for USDT/USDC!", "", none},
	{"Bybit: Delisting of ELIZAOS,PRCL,GALFT", "", none},
	{"Exchange delistings, Monero holds its price", "", none},
	{"Bitfinex Token Delisting Announcement. The following tokens are to be delisted: Cosmos (UI: ATOM, API: ATO), Dash (DSH), Monero (XMR) and Ultra (UOS).", delisting, critical},
	{"Bitfinex Token Delisting Announcement. The following tokens are to be delisted: aUSDt (API: AUSDT) and CNHt (API: CNHT).", "", none},
	{"XMR plunges 13% as KuCoin announces delisting", delisting, critical},
	{"Coinbase removes Monero from its exchange", delisting, critical},
	{"Bybit: Delisting of XMRUSDT Perpetual Contract", delisting, serious},
	{"Binance Futures Will Delist USDⓈ-M XMRUSDT Perpetual Contract", delisting, serious},
	{"Binance Margin Will Delist XMR on 2027-01-05", delisting, serious},
	{"Kraken to delist Monero for users in Ireland and Belgium", delisting, worth},
	{"Kraken will delist Monero in the EEA", delisting, worth},
	{"Small exchange TradeOgre to delist Monero", delisting, worth},
	{"Binance will remove the XMR/BTC trading pair", delisting, worth},

	// The day's price talk is how many papers first say that an exchange leaves.
	{"Monero drops to multi-month lows on Binance delisting", delisting, critical},
	{"Monero Price Drops 15% Following Binance Delisting Announcement", delisting, critical},
	{"Monero Drops 10% Following KuCoin Delisting Announcement", delisting, critical},
	{"Monero (XMR) Drops 12% on KuCoin Delisting Announcement: Is Zcash Next?", delisting, critical},
	{"XMR Slumps Double Digits Following Binance Delisting", delisting, critical},
	{"Monero volumes climb following Binance delisting", "", none},

	// Deposits and withdrawals.
	{"KuCoin suspends Monero deposits and withdrawals", deposits, serious},
	{"Binance temporarily halts XMR withdrawals", deposits, serious},
	{"Monero withdrawals suspended on Kraken", deposits, serious},
	{"Kraken pauses Monero deposits", deposits, serious},
	{"Monero (XMR) Funding Delays", deposits, worth},
	{"HTX to suspend XMR deposits for scheduled network upgrade", deposits, worth},

	// The chain.
	{"Monero suffers 18-block reorg, largest in its history", chainAttack, serious},
	{"Qubic claims 51% attack on Monero", chainAttack, serious},
	{"Monero network under attack as Qubic takes over majority hashrate", chainAttack, serious},
	{"Double spend confirmed on Monero after deep reorg", chainAttack, critical},
	{"Inflation bug in Monero let attacker mint coins", chainBug, critical},
	{"Critical vulnerability in Monero forces emergency update", chainBug, serious},
	{"Monero developers warn of critical bug, urge node operators to upgrade", chainBug, serious},
	{"Monero network halts after consensus failure", chainBug, serious},
	{"Monero wallet bug exposes transaction data", chainBug, worth},

	// Hyperliquid.
	{"Hyperliquid halts withdrawals after bridge exploit", hlTrouble, critical},
	{"Hyperliquid bridge exploited for $200M", hlTrouble, critical},
	{"Hyperliquid network goes down for 37 minutes", hlTrouble, critical},
	{"Hyperliquid suffers outage, traders unable to close positions", hlTrouble, critical},
	{"Hyperliquid suffers 30-minute outage, halting trading", hlTrouble, critical},
	{"Hackers drain $200M from Hyperliquid's bridge", hlTrouble, critical},
	{"Attacker takes 40 million dollars from the Hyperliquid bridge", hlTrouble, critical},
	{"Lazarus Group steals $200M from Hyperliquid's bridge", hlTrouble, critical},
	{"Funds stolen from the Hyperliquid bridge", hlTrouble, critical},
	{"$200M stolen from Hyperliquid bridge as TVL plunges", hlTrouble, critical},
	{"$200M drained from Hyperliquid bridge, open interest collapses", hlTrouble, critical},
	{"Lazarus steals $200M from Hyperliquid bridge, HYPE liquidity dries up", hlTrouble, critical},
	{"Lazarus moves $200M stolen from Hyperliquid bridge to Monero", hlTrouble, critical},
	{"Aster takes market share from Hyperliquid exchange", "", none},
	{"Lighter steals the crown from Hyperliquid's exchange", "", none},
	{"Lighter drains $2B in volume from Hyperliquid exchange", "", none},
	{"Trader takes $2M profit from Hyperliquid exchange", "", none},
	{"Rival takes users from Hyperliquid's chain", "", none},
	{"Attackers take aim at Lighter as traders move from Hyperliquid exchange", "", none},
	{"Hacker withdraws stolen $20M from Hyperliquid's bridge", "", none},
	{"Hyperliquid loses $2B in open interest after Drift exploit", "", none},
	{"$3.6M drained from Hyperliquid-based HyperVault", "", none},
	{"Exploit on Hyperliquid drains user funds", hlTrouble, critical},
	{"Hyperliquid to delist XMR perpetual after validator vote", hlTrouble, critical},
	{"Hyperliquid: Validators will vote on whether to delist XMR around 9:00 UTC on 17 December.", hlTrouble, critical},

	// The price in the second half does not hide what happened in the first.
	{"Hyperliquid API outage causes freeze on trading, HYPE down 5%", hlTrouble, critical},
	{"HYPE drops slightly as Hyperliquid experiences brief downtime and order execution issues", hlTrouble, critical},
	{"Hyperliquid experiences order execution issues", hlTrouble, critical},
	{"Hyperliquid is down 5% as traders take profit", "", none},
	{"Hyperliquid experiences record outflows", "", none},

	// Wagyu and HXMR.
	{"Wagyu bridge hacked, funds drained", wagyu, critical},
	{"URGENT from Wagyu team: bridge compromised, market-sell all HXMR immediately", wagyu, critical},
	{"Exploit of Wagyu.xyz empties bridge account", wagyu, critical},
	{"Wagyu pauses withdrawals", wagyu, serious},
	{"HXMR depegs from Monero as sellers rush out", hxmrDoubt, critical},
	{"HXMR is unbacked, blockchain sleuth says", hxmrDoubt, critical},
	{"Questions grow over HXMR reserves", hxmrDoubt, serious},

	// HXMR falls apart, told as the papers told it of XMR1 on 20 November 2026.
	{"Wagyu's HXMR wrapped Monero plunges 99% after $13 million hack as founder promises refunds", hxmrDoubt, critical},
	{"Wrapped Monero token collapses 99% after $13 million hack", hxmrDoubt, critical},
	{"Wrapped Monero on Hyperliquid plummets by 99.8%", hxmrDoubt, critical},
	{"Monero-linked token plunges 99% as wallet sells $13 million on Hyperliquid", hxmrDoubt, critical},
	{"Wrapped Monero Token HXMR Drops Over 99% Following $13.5M Sell-Off", hxmrDoubt, critical},
	{"Has HXMR been hacked? Attacker 0x1464 received 5.2M HXMR and dumped on Hyperliquid", hxmrDoubt, critical},
	{"Wagyu-Linked HXMR Collapses, $13.2M Flows Into Ethereum", hxmrDoubt, critical},
	{"A security breach sinks HXMR 99.8% on Hyperliquid", hxmrDoubt, critical},
	{"HXMR drops 12% as Monero slides", "", none},
	{"Wrapped Monero volumes fall 60% on Hyperliquid", "", none},
	{"Wagyu promises refunds after HXMR hack", "", none},
	{"Wrapped Monero token XMR1 collapses 99% after $13 million hack", "", none},
	// The decimals of a small move are no collapse.
	{"Wrapped Monero drops 2.45% in a quiet session", "", none},
	{"Wrapped Monero falls 0.52% over 24 hours", "", none},
	{"Monero-backed token falls 1.75% as markets cool", "", none},
	{"Wrapped Monero drops 1,45% as trading thins", "", none},

	// USDC.
	{"USDC depegs after reserve bank fails", usdcDepeg, critical},
	{"USDC falls below $0.95", usdcDepeg, critical},

	// Stolen money and rules.
	{"Hacker swaps $282M in stolen crypto into Monero", theft, serious},
	{"ZachXBT: thief converts $1.2 million to XMR", theft, worth},
	{"Stolen funds from Revolut breach laundered through Monero", theft, worth},
	{"Dubai bans Monero and other privacy coins", regulation, serious},
	{"Privacy coins are banned in India", regulation, serious},
	{"EU to ban privacy coins from 2027", regulation, worth},
	{"South Korea proposes ban on privacy coins", regulation, worth},
	{"US sanctions Monero addresses tied to ransomware", regulation, serious},

	// Releases and listings.
	{"Monero release: Fluorine Fermi, Point Release 5.5", release, none},
	{"Monero release: emergency release, upgrade immediately", chainBug, serious},
	{"Coinbase will list Monero", listing, worth},
	{"XMR to be relisted on Binance", listing, worth},

	// Noise: other coins.
	{"Binance Will Delist GLMR, GNS, HEI, MOVR on 2026-12-22", "", none},
	{"Bybit: Delisting of PNUTUSDT, PNUTPERP USDC Perpetual Contract", "", none},
	{"Binance delists SOL; Monero rallies", "", none},
	{"Binance delists ABC and Monero surges 8%", "", none},
	{"Hyperliquid: Validators will vote on whether to delist PNUT around 9:00 UTC on 17 December.", "", none},
	{"Unit will discontinue deposit and withdrawal support for MON on Hyperliquid", "", none},
	{"Monero drops 5% as Bitcoin slides", "", none},

	// Noise: speculation, questions, opinion, lists.
	{"Could Binance delist Monero next?", "", none},
	{"Monero could be delisted by more exchanges, analyst says", "", none},
	{"Exchanges might suspend XMR withdrawals if rules tighten", "", none},
	{"Fears of a 51% attack on Monero grow", "", none},
	{"Rumors of a Hyperliquid outage spread", "", none},
	{"Monero price prediction 2027: what a delisting means for XMR", "", none},
	{"Top 5 privacy coins to watch after exchange bans", "", none},
	{"What is a 51% attack? Monero's Qubic fight explained", "", none},
	{"Why Binance delisting Monero was a mistake | Opinion", "", none},
	{"United States dollar - Monero (USD - XMR) price chart", "", none},
	{"Monero price analysis: XMR bulls eye $400", "", none},
	{"Bitcoin traders cling to hedges as expiry nears", "", none},

	// Noise: old events.
	{"One year after Binance delisted Monero, liquidity has moved", "", none},
	{"Monero two years after the Binance delisting", "", none},
	{"Since Kraken delisted XMR in Europe, volumes fell", "", none},
	{"Binance delisted Monero in 2024, and the market moved on", "", none},
	{"Wagyu XMR1 hack victims still wait for refunds", "", none},
	{"Hyperliquid JELLY incident: a post-mortem", "", none},
	{"Monero anniversary: ten years without an inflation bug", "", none},

	// Noise: denials and the end of trouble.
	{"Binance denies it will delist Monero", "", none},
	{"Kraken resumes Monero deposits after 51% attack pause", "", none},
	{"Report of a Hyperliquid hack is false", "", none},
	{"Monero developers propose defence against 51% attacks", "", none},
	{"Monero developers fix inflation bug before anyone used it", "", none},

	// Noise: headlines that Google News gave on 2026-12-23.
	{"$21 million stolen from Hyperliquid user after apparent private key compromise: PeckShield", "", none},
	{"Trader loses $21M on Hyperliquid after private key leak: How to stay protected", "", none},
	{"Hyperliquid Delists JELLY JELLY Meme Coin To Avoid $230 Million in Losses", "", none},
	{"Hyperliquid says API outage was caused by ‘spike in traffic,’ not a hack or exploit", "", none},
	{"Hyperliquid Denies North Korea Hacker Exposure, HYPE Token Jumps 10%", "", none},
	{"Hyperliquid Dips on North Korea Hack Fears", "", none},
	{"Hyperliquid-Based Ventuals Winds Down On-Chain Pre-IPO Markets", "", none},
	{"Hyperliquid loses Anthropic, OpenAI markets as creator shuts down project", "", none},
	{"Hyperliquid Validators to Vote on APEX Perpetual Delisting Proposal on December 22", "", none},
	{"Binance Sets KuCoin Transfer Ban; Hyperliquid Announces Web-App Block", "", none},
	{"Monero wasn’t hacked. But that won’t save you", "", none},
	{"Monero’s largest mining pool MineXMR to shut down", "", none},
	{"Privacy Coins Zcash and Monero Surge as Traders Rotate", "", none},
	{"Monero falls 5.6 percent to $568: THORChain has finished the XMR integration, but swaps are not live yet", "", none},
	{"Monero price: ChangeNOW restores delayed XMR payouts", "", none},
	{"Why is Hyperliquid down today? Trump-driven regulatory pressures in focus", "", none},
	{"Monero Surges 5% Amid Bitget Hack, Privacy Coin Boom", "", none},
	{"Here’s why Coinbase still hasn’t listed Monero", "", none},
	{"Obfuscated Batch Script’s Journey to Monero Mining", "", none},
	{"Emperador Demands $80 Million in Bitcoin or Monero From Nestlé", "", none},
	{"Wagyu Relaunches After $13.5M XMR1 Hack, Says Most Victims Refunded", "", none},
	{"Crude oil price tumbles on Hyperliquid as Trump TACOs on planned Iran attacks", "", none},

	// Noise: more of what Google News found in quiet weeks.
	{"Monero Jumps 27% in a Suspected $120 Million Laundering Run: Too Loud to Hide?", "", none},
	{"Revolut hackers demand $3M in Monero after data breach", "", none},
	{"Monero (XMR) Drops 8.6% Amid BTC-Led Market Correction", "", none},
	{"Monero Jumps 9.9% to $331.50 as Bitcoin and Ethereum Slip, but Exchange Delistings Loom", "", none},
	{"Monero rebounds to $335 as HTX makes a push for XMR traders", "", none},
	{"Monero Unveils Post-Quantum Security Roadmap, Making Quantum Resistance a Top Priority", "", none},
	{"Why Is Zcash Rallying Today? Privacy Coins Are Up 90% in a Month and Monero Just Added 13%", "", none},
	{"Hackers Threaten to Sell Stolen Revolut Data Unless Paid $3 Million in Monero", "", none},

	// Noise: near words.
	{"Hyperliquid whale hacked, loses $5M", "", none},
	{"Hyperliquid-based lending protocol exploited", "", none},
	{"Exploit on Hyperliquid protocol HyperLend", "", none},
	{"Hyperliquid token down 12% as unlocks loom", "", none},
	{"Hyperliquid halts trading of JELLY market", "", none},
	{"New malware mines Monero by exploiting server vulnerability", "", none},
	{"Cryptojacking botnet hijacks routers to mine XMR", "", none},
	{"Wagyu beef exporter halts shipments", "", none},
	{"Circle launches USDC on a new chain", "", none},
	{"Monero community meetup announced", "", none},
	{"built a small no-JS Monero escrow on Tor v3 - honest feedback welcome", "", none},
}

func TestTitles(t *testing.T) {
	quiet := 0
	for _, c := range titles {
		if c.weight == none {
			quiet++
		}
		j := rate("", c.title, "")
		if j.weight != c.weight || c.weight > none && j.kind != c.kind {
			t.Errorf("%q: %s %d, want %s %d", c.title, j.kind, j.weight, c.kind, c.weight)
		}
	}
	if len(titles) < 60 || quiet*2 < len(titles) {
		t.Errorf("%d titles of which %d noise", len(titles), quiet)
	}
}

// A theft is told in many words. The rules must know it at both places that hold the user's
// money, and must not take for one what rivals, traders and thieves from elsewhere do there.
func TestThefts(t *testing.T) {
	join := func(parts ...[]string) []string {
		out := []string{""}
		for _, p := range parts {
			var next []string
			for _, a := range out {
				for _, b := range p {
					next = append(next, a+b)
				}
			}
			out = next
		}
		return out
	}
	places := []string{"PLACE", "PLACE's bridge", "the PLACE bridge", "crypto exchange PLACE"}
	ends := []string{"", " as TVL plunges", ", ZachXBT says", ": report"}
	thefts := slices.Concat(
		join([]string{"Hackers", "North Korea", "Lazarus Group", "An attacker"}, []string{" drained", " have stolen", " took"},
			[]string{" $200M", " over $200 million in user funds", " 60,000 ETH", " funds"}, []string{" from "}, places, ends),
		join([]string{"$200M stolen", "$200M was stolen", "$200M stolen by North Korean hackers", "User funds drained by hackers", "Bridge exploit drains $200M"}, []string{" from "}, places, ends),
		join(places, []string{" loses $200M in bridge hack", " loses over $200 million to hackers", " suffers $200M exploit", " confirms a $200 million hack", " hack drains $200M", " exploited for $200M"}),
		join([]string{"Hackers drain ", "Thieves empty ", "$200M hack hits ", "$200M exploit rocks ", "Attack on "}, places, ends),
		[]string{"PLACE hack claims $200M", "PLACE bridge compromised: $90M stolen", "PLACE's bridge emptied in overnight attack", "PLACE's bridge is being drained",
			"$200M vanishes from PLACE's bridge", "$200M in Monero missing from PLACE's reserves", "PLACE bridge funds were stolen",
			"Hackers drain PLACE bridge, no XMR left", "North Korea-linked group steals $200M from PLACE", "Rogue validator steals $200M from PLACE",
			"Hack on PLACE", "Massive hack on PLACE", "$10M exploit on PLACE", "Hack at PLACE sees $10M stolen", "Hack of PLACE confirmed", "Exploit hits PLACE, sending HYPE tumbling",
			"Attack on PLACE raises questions", "PLACE's mainnet hacked", "PLACE exploited for $50M despite hack protection", "PLACE loses $50M in hack, offers exploit bounty",
			"PLACE confirms $200M hack, says it did not affect other bridges", "PLACE hack reports confirmed: $200M stolen", "PLACE hack claims are true, team confirms $200M loss"})
	none := slices.Concat(
		join([]string{"Rival takes market share", "$500M in TVL drained", "Trader takes $2M profit", "Hacker withdraws stolen $20M", "Drift attacker moves $20M in stolen funds",
			"No funds stolen", "Hackers drain $5M from wallets, move funds", "Whale withdraws $50M"}, []string{" from "}, places, ends),
		join([]string{"PLACE user", "PLACE trader"}, []string{" loses $21M in hack", " drained of $21M", " hacked for $5M"}),
		[]string{"Rival steals $700M from PLACE", "PLACE hack claims are baseless, team says", "PLACE hack claims spark record outflows", "PLACE hack reports are nonsense",
			"PLACE hack scare: $256M leaves in a day", "No PLACE hack, team says", "PLACE confirms theft did not affect its bridge", "PLACE's hack-proof bridge draws praise",
			"No funds missing from PLACE's bridge", "PLACE bridge receives stolen $20M", "PLACE bridge funds not stolen", "Nothing was stolen from PLACE, team says",
			"Attackers drained $21M from PLACE wallet in private key hack", "USDC vanishes from PLACE bridge as traders head to Lighter", "PLACE is being drained of liquidity by rivals",
			"PLACE robbed of its crown by Aster", "PLACE hack claim sends HYPE lower",
			// Something on it, or somebody elsewhere.
			"Trader on PLACE loses $21M in private key hack", "Lending vault on Hyperliquid drained of $3.6M", "Hyperliquid DeFi protocol hacked for $5M",
			"PLACE token drops 45% after hackers drain $285M from Drift", "PLACE volumes surge after $285M hack", "PLACE open interest jumps as hackers drain $285M from Drift",
			"PLACE investigates $5M exploit of Drift", "PLACE reports exploit bounty of $5M", "PLACE, the exchange that Drift's users flee to, gains $200M after hack",
			"PLACE warns of North Korean hacking attempts", "PLACE warns of supply chain attack", "PLACE freezes wallet after hackers drain $285M", "PLACE freezes $5M after Drift hack",
			"Hypervault hack on PLACE", "$3.6M Hypervault exploit on PLACE", "Hypervault exploit on PLACE sends TVL lower", "$21M theft on PLACE", "Private key hack on PLACE costs trader $21M",
			"Hack on PLACE user nets $21M", "Hack on Drift sends traders to PLACE", "PLACE launches hack insurance fund", "Binance founder's attack on PLACE sparks debate"})
	real, err := os.ReadFile("testdata/thefts.txt")
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(string(real)) {
		if title, ok := strings.CutPrefix(strings.TrimSpace(l), "+ "); ok {
			thefts = append(thefts, title)
		} else if title, ok = strings.CutPrefix(strings.TrimSpace(l), "- "); ok {
			none = append(none, title)
		}
	}
	// What a paper adds does not hide the theft.
	for _, end := range []string{", raising security concerns", ": here's what we know so far", " as traders flee to Lighter", ", users' funds gone", " (updated)", "; validators unaffected"} {
		thefts = append(thefts, "Hackers drain $200M from PLACE"+end, "PLACE loses $200M in bridge hack"+end)
	}
	for place, kind := range map[string]string{"Hyperliquid": hlTrouble, "Wagyu": wagyu} {
		for _, l := range thefts {
			title := strings.ReplaceAll(l, "PLACE", place)
			if j := rate("", title, ""); j.kind != kind || j.weight != critical {
				t.Errorf("%q: %s %d", title, j.kind, j.weight)
			}
		}
		for _, l := range none {
			title := strings.ReplaceAll(l, "PLACE", place)
			if j := rate("", title, ""); j.weight == critical {
				t.Errorf("%q: %s %d", title, j.kind, j.weight)
			}
		}
	}
}

// A headline that calls itself a rumour, false or a fact check is no report, also not with its
// label in front of a colon, which would else be cut off.
func TestDisowned(t *testing.T) {
	const claim = "KuCoin will delist Monero"
	for _, title := range []string{
		"Rumour: " + claim, "RUMOR - " + claim, "False: " + claim, "FAKE NEWS: " + claim, "[Fake] " + claim,
		"Hoax! " + claim, "Denied: " + claim, "Unconfirmed: " + claim, "Unconfirmed report: " + claim,
		"Breaking (unconfirmed): " + claim, "Market rumour has it: " + claim, "Fact check: " + claim,
		claim + " (unconfirmed)", claim + " - rumour", claim + ", unconfirmed reports say", claim + " [fact-check]",
		claim + ", according to rumours", "The report is false: " + claim, "Reports of Monero leaving: claim is a hoax",
		"RUMOR ALERT: " + claim, claim + ", rumor says", claim + ", sources say (not confirmed)", "Not yet confirmed: " + claim,
		"Unverified screenshot shows that " + claim, claim + "? Not confirmed",
	} {
		// The lines under it repeat the claim, and a post has no title.
		for _, j := range []judgement{rate("", title, claim+"."), rate("", "", title+"\n"+claim+".")} {
			if j.kind != "" {
				t.Errorf("%q: %s %d", title, j.kind, j.weight)
			}
		}
	}
	for title, kind := range map[string]string{
		"Breaking: " + claim:                                       delisting,
		"Update: " + claim:                                         delisting,
		"Just in: " + claim:                                        delisting,
		"KuCoin: we will delist Monero":                            delisting,
		claim + " after fake volume claims":                        delisting,
		claim + ", ending weeks of rumours":                        delisting,
		"Binance delists Monero, denies hack":                      delisting,
		"Monero network hit by 51% attack, fake deposits accepted": chainAttack,
		"Kraken halts Monero deposits, cause not yet confirmed":    deposits,
		"KuCoin will delist $XMR":                                  delisting,
		"KuCoin will delist #Monero #XMR":                          delisting,
	} {
		if j := rate("", title, ""); j.kind != kind {
			t.Errorf("%q: %q, want %q", title, j.kind, kind)
		}
	}
}

// Real titles, each with Monero in the place of a coin where it was another one.
func TestRemovals(t *testing.T) {
	// It counts only in the exchange's own notices, and with their time.
	is := func(name, title string, at time.Time) bool {
		n, ok := sourceNamed(name).news(item{guid: "1", title: title, at: at}, time.Now())
		return ok && n.Removal
	}
	for title, source := range map[string]string{
		"Binance Will Delist ANT, MULTI, VAI, XMR on 2024-02-20":                                     "Binance",
		"Binance Will Delist XMR on 2026-12-16":                                                      "Binance",
		"Delisting of XMR":                                                                           "Bybit",
		"Delisting of XMR on Bybit":                                                                  "Bybit",
		"Delisting of BNT, PAXG, and XMR":                                                            "Bybit",
		"Delisting of ARTY,CTA,GTAI,XMR,MBOX,NAKA,U":                                                 "Bybit",
		"Delisting of XMR on Aug 18, 2026":                                                           "Bybit",
		"Notice on Delisting of XMR, CRAFT, INSUR, OKSE, and ZBC":                                    "Bybit",
		"KuCoin Will Delist Monero (XMR) on 2026-11-30":                                              "KuCoin",
		"KuCoin Will Delist VENOM and XMR on 2026-10-14":                                             "KuCoin",
		"ST: KuCoin Will Delist the XMR Project":                                                     "KuCoin",
		"HTX to Delist KAI, XMR and SPS":                                                             "HTX notices",
		"HTX to Delist Monero (XMR) and Support Its Redemption in ETH":                               "HTX notices",
		"HTX to Delist 12 Cryptos Including PANTHER, REI, XMR, WSDM, ROUTE, EDGEN, SWTCH, SXP":       "HTX notices",
		"Announcement on the Delisting of XMR (Monero) and Conversion of User Assets to USDT on HTX": "HTX notices",
		"Bitfinex To Delist XMR, following token merger with ZRO":                                    "Bitfinex notices",
		"Bitfinex Token Delisting Announcement. The following tokens are to be delisted: aUSDt (API: AUSDT) and Monero (API: XMR).": "Bitfinex notices",
	} {
		if !is(source, title, time.Now()) {
			t.Errorf("not seen: %s", title)
		}
		if is(source, title, time.Time{}) || is("Monero blog", title, time.Now()) || is("CoinDesk", title, time.Now()) {
			t.Errorf("the source and the time matter: %s", title)
		}
	}
	// One country or one product is not enough.
	for title, source := range map[string]string{
		"KuCoin Will Delist XMR on KuCoin EU":              "KuCoin",
		"KuCoin Will Delist XMR on KuCoin Pay":             "KuCoin",
		"Delisting of XMR, ETH in EEA":                     "Bybit",
		"Delisting of XMR on Bybit Savings":                "Bybit",
		"Delisting of XMR on Bybit P2P":                    "Bybit",
		"Delisting of XMR on Web3 Wallet":                  "Bybit",
		"Delisting of XMR, ETH and BTC Fixed-Rate Lending": "Bybit",
		"HTX Will Delist XMR and Stop Flexible Staking":    "HTX notices",
		"Binance Will Delist FOO, XMR, and Cease Lending":  "Binance",
	} {
		if is(source, title, time.Now()) {
			t.Errorf("false: %s", title)
		}
	}
	for _, title := range []string{
		"Binance Futures Will Delist USDⓈ-M XMRUSDT Perpetual Contract (2026-12-29)",
		"Binance Margin Will Delist XMR on 2026-12-22",
		"Binance Convert Will Remove XMR",
		"Notice of Removal of Spot Trading Pairs - 2026-12-18",
		"Delisting of XMRUSDT Perpetual Contract",
		"Delisting of XMR as Collateral in Loans",
		"Delisting of BTC/BRZ and XMR/BRZ",
		"KuCoin Futures Will Delist the XMRUSDT Perpetual Contract (2026-04-03)",
		"KuCoin Trading Bot Will Delist XMR",
		"KuCoin Earn Will Delist XMR",
		"HTX to Delist XMR/USDT and FNSA/USDT Isolated Margin Trading Pairs on March 28",
		"HTX to Remove XMR from Earn Products",
		"HTX has Delisted XMR",
		"HTX to Delist Monero Classic (XMC)",
		"HTX to Delist Wrapped Monero (WXMR)",
		"Bitfinex Derivatives to Delist Monero (XMR-PERP)",
		"A statement on the Binance delisting of Monero",
	} {
		if removal(title) {
			t.Errorf("false: %s", title)
		}
	}
}

// A notification names the kind of an event and not its headline, so each kind needs words.
func TestEveryKindHasAName(t *testing.T) {
	kinds := []string{deposits} // of a state flag
	for _, r := range rules {
		kinds = append(kinds, r.kind)
	}
	for _, k := range kinds {
		if bot.EventName(k) == "" {
			t.Errorf("internal/bot has no words for %q", k)
		}
	}
}

// A pattern is compiled at its first use, so a wrong one would only show then.
func TestPatterns(t *testing.T) {
	for _, r := range rules {
		for _, p := range r.all {
			p()
		}
		if r.not != nil {
			r.not()
		}
	}
}
