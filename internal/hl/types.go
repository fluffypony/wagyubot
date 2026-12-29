package hl

// What the API sends and the parser of the market data reads. The rest of this package
// talks to the network, and is left out of the browser build.

// Fill is one execution. A positive fee on a spot buy is charged in the base
// token; on a sell it is charged in USDC. Rebates are paid the other way round.
type Fill struct {
	Coin     string
	Px       Num
	Sz       Num
	Side     string // "B" or "A"
	Time     int64
	Oid      int64
	Tid      int64
	Cloid    string
	Crossed  bool
	Fee      Num
	FeeToken string
	Hash     string
	Dir      string // "Buy", "Close Short", "Auto-Deleveraging" and others
	// Liquidation is there when somebody was liquidated with this trade.
	Liquidation *struct{ LiquidatedUser string }
}

// UserFunding is one funding payment to the account; negative means it paid.
type UserFunding struct {
	Time int64
	Coin string
	USDC Num
}

// Candle is one OHLCV bar.
type Candle struct {
	T int64 `json:"t"`
	// End must be declared, or Go would read "T" into the field above.
	End int64 `json:"T"`
	O   Num   `json:"o"`
	H   Num   `json:"h"`
	L   Num   `json:"l"`
	C   Num   `json:"c"`
	V   Num   `json:"v"`
}
