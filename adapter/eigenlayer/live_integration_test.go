package eigenlayer

import (
	"context"
	"os"
	"testing"

	"github.com/pjdurden/restake-xray/graph"
)

// TestLiveLRT exercises the live reader end-to-end against a real RPC.
// Skipped unless RPC_URL is set:
//
//	RPC_URL=https://ethereum-rpc.publicnode.com go test ./adapter/eigenlayer/ -run TestLiveLRT -v
//
// It reads the committed configs/lrts.json, checks rsETH (which has a large,
// long-standing EigenLayer position) is non-empty, and that every LRT's
// delegations reconcile with its ETH total.
func TestLiveLRT(t *testing.T) {
	rpc := os.Getenv("RPC_URL")
	if rpc == "" {
		t.Skip("set RPC_URL to run live integration test")
	}
	ctx := context.Background()
	l, err := NewLive(ctx, rpc)
	if err != nil {
		t.Fatal(err)
	}
	bn, err := l.BlockNumber(ctx)
	if err != nil || bn == 0 {
		t.Fatalf("block number: %d err=%v", bn, err)
	}

	cfgs, err := LoadConfigs("../../configs/lrts.json")
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(l, cfgs).Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, lrt := range g.LRTs {
		t.Logf("%s restaked=%s operators=%d collateral=%+v", lrt.Symbol, lrt.Restaked, len(lrt.Delegations), lrt.Collateral)
		if lrt.Symbol == "rsETH" {
			seen = lrt.Restaked != "0" && len(lrt.Delegations) > 0
		}
	}
	if !seen {
		t.Fatal("rsETH backing missing from live snapshot")
	}
	for _, inv := range graph.CheckInvariants(g) {
		if !inv.OK {
			t.Errorf("%s %s: %s", inv.LRT, inv.Name, inv.Detail)
		}
	}
}
