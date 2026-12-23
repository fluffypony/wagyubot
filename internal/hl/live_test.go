package hl

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestServerRecoversOurAddress sends every kind of action from a new, empty key
// to the testnet. The exchange rejects them and names the address it recovered
// from the signature, which proves that our encoding is the one it hashes.
func TestServerRecoversOurAddress(t *testing.T) {
	if os.Getenv("WAGYUBOT_NET_TESTS") == "" {
		t.Skip("set WAGYUBOT_NET_TESTS=1 to talk to the testnet")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	x := NewExchange(NewClient(TestnetURL), key)
	eth := Market{Coin: "ETH", Asset: 4, SzDecimals: 4}
	o := Order{Market: eth, Buy: true, Px: 1000.5, Sz: 0.0147, Tif: Alo, Cloid: "0x57420000000000000000000000000001"}
	noCloid := o
	noCloid.Cloid = ""
	refs := []CancelRef{{eth.Asset, o.Cloid}, {eth.Asset, "0x57420000000000000000000000000002"}}

	for name, call := range map[string]func() error{
		"place":          func() error { _, err := x.Place(ctx, []Order{o, noCloid}); return err },
		"modify":         func() error { _, err := x.Modify(ctx, []Order{o}); return err },
		"cancel":         func() error { return x.Cancel(ctx, refs) },
		"cancel oid":     func() error { return x.CancelOids(ctx, eth.Asset, []int64{1, 1 << 41}) },
		"schedule":       func() error { return x.ScheduleCancel(ctx, time.Now().Add(time.Minute)) },
		"unschedule":     func() error { return x.ScheduleCancel(ctx, time.Time{}) },
		"leverage":       func() error { return x.SetLeverage(ctx, eth, 3) },
		"unified":        func() error { return x.UseUnifiedAccount(ctx) },
		"presigned soon": func() error { s, _ := x.PresignCancel(refs, time.Now()); _, err := x.c.Send(ctx, s); return err },
		"presigned +12h": func() error {
			s, _ := x.PresignCancel(refs, time.Now().Add(12*time.Hour))
			_, err := x.c.Send(ctx, s)
			return err
		},
	} {
		err := call()
		if err == nil {
			t.Errorf("%s: expected a rejection", name)
			continue
		}
		if !strings.Contains(strings.ToLower(err.Error()), key.Address()) {
			t.Errorf("%s: server did not recover %s: %v", name, key.Address(), err)
			continue
		}
		t.Logf("%-15s %v", name, err)
	}
}
