package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"math"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/tape"
)

// day is what the page replays: the tape of a day of warm-up and of the day itself.
type day struct {
	From, Mark, To int64 // Unix s: the start, where the count begins, the end
	Premium        tape.Premium
	Tape           tape.Tape
}

// The file holds whole numbers, mostly differences, and is gzipped here so that it
// stays small on any web server. Nothing is rounded away: the units are the finest that
// the lab's tape has. With coarser prices of the perp the file would be smaller, but the
// results would differ by cents at $1,000 and by dimes at $25,000.
const (
	magic     = "WGD1"
	perpUnit  = 10000
	tradeUnit = 1000
	sizeUnit  = 1e5
)

func (d *day) encode() []byte {
	b := []byte(magic)
	for _, v := range []int64{d.From, d.Mark, d.To, d.Tape.Start} {
		b = binary.AppendVarint(b, v)
	}
	for _, v := range []float64{d.Premium.Slow, d.Premium.Fast, d.Premium.At} {
		b = binary.LittleEndian.AppendUint64(b, math.Float64bits(v))
	}
	for h := d.From; h < d.To; h += 3600 {
		b = binary.LittleEndian.AppendUint64(b, math.Float64bits(d.Tape.Funding[h]))
	}
	b = binary.AppendUvarint(b, uint64(len(d.Tape.Perp)))
	var last int64
	for _, v := range d.Tape.Perp {
		x := int64(math.Round(v * perpUnit))
		b = binary.AppendVarint(b, x-last)
		last = x
	}
	// The trades by column: like beside like packs better.
	b = binary.AppendUvarint(b, uint64(len(d.Tape.Trades)))
	var ms, px int64
	for _, t := range d.Tape.Trades {
		b = binary.AppendVarint(b, t.Ms-ms)
		ms = t.Ms
	}
	for _, t := range d.Tape.Trades {
		x := int64(math.Round(t.Px * tradeUnit))
		b = binary.AppendVarint(b, x-px)
		px = x
	}
	for _, t := range d.Tape.Trades {
		b = binary.AppendVarint(b, int64(math.Round(t.Sz*sizeUnit))*int64(t.Side))
	}
	var out bytes.Buffer
	z, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
	z.Write(b)
	z.Close()
	return out.Bytes()
}

var errTape = errors.New("the recorded day is damaged")

func decode(packed []byte) (*day, error) {
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, errTape
	}
	b, err := io.ReadAll(z) // gzip checks what it unpacked
	if err != nil || len(b) < len(magic) || string(b[:len(magic)]) != magic {
		return nil, errTape
	}
	b = b[len(magic):]
	bad := false
	num := func() int64 {
		v, n := binary.Varint(b)
		if n <= 0 {
			bad = true
			return 0
		}
		b = b[n:]
		return v
	}
	float := func() float64 {
		if len(b) < 8 {
			bad = true
			return 0
		}
		v := math.Float64frombits(binary.LittleEndian.Uint64(b))
		b = b[8:]
		return v
	}
	count := func() int {
		v, n := binary.Uvarint(b)
		if n <= 0 || v > uint64(len(b)) { // every entry takes a byte or more
			bad = true
			return 0
		}
		b = b[n:]
		return int(v)
	}
	d := &day{From: num(), Mark: num(), To: num()}
	d.Tape.Start = num()
	d.Premium = tape.Premium{Slow: float(), Fast: float(), At: float()}
	d.Tape.Funding = map[int64]float64{}
	for h := d.From; h < d.To && !bad; h += 3600 {
		d.Tape.Funding[h] = float()
	}
	d.Tape.Perp = make([]float64, count())
	var last int64
	for i := range d.Tape.Perp {
		last += num()
		d.Tape.Perp[i] = float64(last) / perpUnit
	}
	d.Tape.Trades = make([]tape.Trade, count())
	var ms, px int64
	for i := range d.Tape.Trades {
		ms += num()
		d.Tape.Trades[i].Ms = ms
	}
	for i := range d.Tape.Trades {
		px += num()
		d.Tape.Trades[i].Px = float64(px) / tradeUnit
	}
	for i := range d.Tape.Trades {
		t, sz := &d.Tape.Trades[i], num()
		t.Side = core.Buy
		if sz < 0 {
			sz, t.Side = -sz, core.Sell
		}
		t.Sz = float64(sz) / sizeUnit
	}
	if bad || d.From <= d.Tape.Start || d.Mark < d.From || d.To > d.Tape.End() {
		return nil, errTape
	}
	return d, nil
}
