package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
)

// fetchFunding writes a tape's funding.csv from Hyperliquid's own record, for the full
// hours from one time to before another. The archive of tape.sql does not have it.
func fetchFunding(dir string, from, to time.Time) error {
	c := hl.NewClient(hl.MainnetURL)
	var out strings.Builder
	for ms := from.UnixMilli(); ms < to.UnixMilli(); {
		rows, err := c.FundingHistory(context.Background(), core.XMR, ms) // at most 500 at a time
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			// Paid a few ms after the hour.
			if hour := r.Time / 3_600_000 * 3600; hour < to.Unix() {
				fmt.Fprintf(&out, "%d,%v\n", hour, r.Rate.F())
			}
		}
		ms = rows[len(rows)-1].Time + 1
	}
	return os.WriteFile(filepath.Join(dir, "funding.csv"), []byte(out.String()), 0o644)
}
