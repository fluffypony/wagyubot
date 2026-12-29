//go:build !js

package tape

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/fluffypony/wagyubot/internal/core"
)

// Read loads a tape folder. perp.csv has a row for every second: Unix s, price.
// trades.csv has one for every trade: Unix ms, price, size, and 1 when the taker bought
// or -1 when it sold. funding.csv has one for every full hour: Unix s, rate.
func Read(dir string) (*Tape, error) {
	t := &Tape{Funding: map[int64]float64{}}
	return t, errors.Join(
		rows(filepath.Join(dir, "perp.csv"), 2, func(v []float64) {
			if t.Perp == nil {
				t.Start = int64(v[0])
			}
			t.Perp = append(t.Perp, v[1])
		}),
		rows(filepath.Join(dir, "trades.csv"), 4, func(v []float64) {
			t.Trades = append(t.Trades, Trade{Ms: int64(v[0]), Px: v[1], Sz: v[2], Side: core.Side(v[3])})
		}),
		rows(filepath.Join(dir, "funding.csv"), 2, func(v []float64) { t.Funding[int64(v[0])] = v[1] }),
	)
}

func rows(path string, fields int, each func([]float64)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	in := csv.NewReader(bufio.NewReaderSize(f, 1<<20))
	in.ReuseRecord, in.FieldsPerRecord = true, fields
	v := make([]float64, fields)
	for {
		rec, err := in.Read()
		if err == io.EOF {
			return nil
		}
		for i, s := range rec {
			if err == nil {
				v[i], err = strconv.ParseFloat(s, 64)
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		each(v)
	}
}
