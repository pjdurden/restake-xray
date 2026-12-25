// Package eigenlayer builds the exposure graph for EigenLayer restaking.
package eigenlayer

import (
	"context"
	"sort"

	"github.com/pjdurden/restake-xray/graph"
)

// Reader is the narrow on-chain data port the adapter needs. The live
// implementation (live.go) uses go-ethereum bindings + multicall; tests use a
// recorded fixture.
type Reader interface {
	BlockNumber(ctx context.Context) (uint64, error)
	LRTBacking(ctx context.Context, lrt LRTConfig) (Backing, error)
	// BlockTime is the unix timestamp of the block BlockNumber reports.
	BlockTime(ctx context.Context) (int64, error)
	// OperatorAVSs returns the AVSs each operator secures, keyed by operator.
	OperatorAVSs(ctx context.Context, operators []string) (map[string][]string, error)
}

// LRTConfig identifies an LRT and the addresses needed to read its backing.
type LRTConfig struct {
	Symbol  string `json:"symbol"`
	Address string `json:"address"`
	// Extra carries protocol-specific addresses (strategies, restaking pools)
	// used by the live Reader. Opaque to the orchestration layer.
	Extra map[string]string `json:"extra,omitempty"`
}

// Backing is what a single LRT is backed by, as read on-chain.
type Backing struct {
	Restaked    string             `json:"restaked"`
	Collateral  []graph.Stake      `json:"collateral"`
	Delegations []graph.Delegation `json:"delegations"`
}

// Adapter implements adapter.Protocol for EigenLayer.
type Adapter struct {
	r    Reader
	lrts []LRTConfig
}

// New builds the adapter from a Reader and the LRT set to scan.
func New(r Reader, lrts []LRTConfig) *Adapter { return &Adapter{r: r, lrts: lrts} }

func (a *Adapter) Name() string { return "eigenlayer" }

// Snapshot reads each configured LRT's backing, then resolves the AVS set for
// every referenced operator.
func (a *Adapter) Snapshot(ctx context.Context) (graph.Graph, error) {
	block, err := a.r.BlockNumber(ctx)
	if err != nil {
		return graph.Graph{}, err
	}
	ts, err := a.r.BlockTime(ctx)
	if err != nil {
		return graph.Graph{}, err
	}
	g := graph.Graph{Protocol: "eigenlayer", Block: block, Timestamp: ts}

	opSet := map[string]bool{}
	for _, cfg := range a.lrts {
		b, err := a.r.LRTBacking(ctx, cfg)
		if err != nil {
			return graph.Graph{}, err
		}
		g.LRTs = append(g.LRTs, graph.LRT{
			Address: cfg.Address, Symbol: cfg.Symbol,
			Restaked: b.Restaked, Collateral: b.Collateral, Delegations: b.Delegations,
		})
		for _, d := range b.Delegations {
			opSet[d.Operator] = true
		}
	}

	ops := make([]string, 0, len(opSet))
	for op := range opSet {
		ops = append(ops, op)
	}
	sort.Strings(ops)
	opAVSs, err := a.r.OperatorAVSs(ctx, ops)
	if err != nil {
		return graph.Graph{}, err
	}
	avsSet := map[string]bool{}
	for _, op := range ops {
		g.Operators = append(g.Operators, graph.Operator{Address: op, AVSs: opAVSs[op]})
		for _, av := range opAVSs[op] {
			avsSet[av] = true
		}
	}
	for av := range avsSet {
		g.AVSs = append(g.AVSs, graph.AVS{Address: av})
	}
	return g, nil
}
