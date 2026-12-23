package hl

// The struct field order below is part of the protocol: the exchange hashes the
// msgpack encoding of the action, so fields must stay in this order.

// Time in force values for limit orders.
const (
	Alo = "Alo" // post only: rejected instead of taking liquidity
	Ioc = "Ioc" // immediate or cancel
	Gtc = "Gtc"
)

type limitWire struct {
	Tif string `json:"tif" msgpack:"tif"`
}

type orderTypeWire struct {
	Limit limitWire `json:"limit" msgpack:"limit"`
}

type orderWire struct {
	Asset      int           `json:"a" msgpack:"a"`
	Buy        bool          `json:"b" msgpack:"b"`
	Px         string        `json:"p" msgpack:"p"`
	Sz         string        `json:"s" msgpack:"s"`
	ReduceOnly bool          `json:"r" msgpack:"r"`
	Type       orderTypeWire `json:"t" msgpack:"t"`
	Cloid      string        `json:"c,omitempty" msgpack:"c,omitempty"`
}

type orderAction struct {
	Type     string      `json:"type" msgpack:"type"`
	Orders   []orderWire `json:"orders" msgpack:"orders"`
	Grouping string      `json:"grouping" msgpack:"grouping"`
}

type cancelWire struct {
	Asset int    `json:"asset" msgpack:"asset"`
	Cloid string `json:"cloid" msgpack:"cloid"`
}

type cancelAction struct {
	Type    string       `json:"type" msgpack:"type"`
	Cancels []cancelWire `json:"cancels" msgpack:"cancels"`
	Fast    bool         `json:"f,omitempty" msgpack:"f,omitempty"` // jump the queue; false must be left out
}

type cancelOidWire struct {
	Asset int   `json:"a" msgpack:"a"`
	Oid   int64 `json:"o" msgpack:"o"`
}

type cancelOidAction struct {
	Type    string          `json:"type" msgpack:"type"`
	Cancels []cancelOidWire `json:"cancels" msgpack:"cancels"`
	Fast    bool            `json:"f,omitempty" msgpack:"f,omitempty"`
}

type modifyWire struct {
	Oid   string    `json:"oid" msgpack:"oid"` // the client order ID of the resting order
	Order orderWire `json:"order" msgpack:"order"`
}

type modifyAction struct {
	Type     string       `json:"type" msgpack:"type"`
	Modifies []modifyWire `json:"modifies" msgpack:"modifies"`
}

type scheduleCancelAction struct {
	Type string `json:"type" msgpack:"type"`
	Time uint64 `json:"time,omitempty" msgpack:"time,omitempty"`
}

type updateLeverageAction struct {
	Type     string `json:"type" msgpack:"type"`
	Asset    int    `json:"asset" msgpack:"asset"`
	Cross    bool   `json:"isCross" msgpack:"isCross"`
	Leverage int    `json:"leverage" msgpack:"leverage"`
}

type abstractionAction struct {
	Type        string `json:"type" msgpack:"type"`
	Abstraction string `json:"abstraction" msgpack:"abstraction"`
}

// sendAssetAction moves USDC between the spot and perp sides of one account. An
// API wallet may sign it only when the destination is the account itself.
type sendAssetAction struct {
	Type           string `json:"type" msgpack:"type"`
	Destination    string `json:"destination" msgpack:"destination"`
	SourceDex      string `json:"sourceDex" msgpack:"sourceDex"`
	DestinationDex string `json:"destinationDex" msgpack:"destinationDex"`
	Token          string `json:"token" msgpack:"token"`
	Amount         string `json:"amount" msgpack:"amount"`
	FromSubAccount string `json:"fromSubAccount" msgpack:"fromSubAccount"`
	Nonce          uint64 `json:"nonce" msgpack:"nonce"`
}

type reserveWeightAction struct {
	Type   string `json:"type" msgpack:"type"`
	Weight int    `json:"weight" msgpack:"weight"`
}
