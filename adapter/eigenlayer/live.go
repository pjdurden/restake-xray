// Live EigenLayer reader: reads the restaking exposure graph directly from an
// Ethereum RPC endpoint via go-ethereum, without code-generated bindings.
//
// Methodology (all reads pinned to one block for a consistent snapshot):
//   - An LRT's EigenLayer position is held by one or more "staker" contracts
//     (configured per LRT in LRTConfig.Extra["stakers"]).
//   - For each staker: DelegationManager.getDepositedShares lists its strategies
//     and getWithdrawableShares gives the shares left after any slashing.
//   - Strategy shares are not a common unit, so each position is converted to its
//     underlying token (sharesToUnderlyingView) and then to ETH wei (valuation.go)
//     before anything is summed. delegatedTo(staker) says which operator gets it.
//   - Operator -> AVS edges are the union of AllocationManager.getRegisteredSets
//     (operator sets) and legacy AVSDirectory registrations, which can only be
//     recovered from logs (OperatorAVSRegistrationStatusUpdated, latest wins).
//
// Core addresses and where they come from are listed in LIVE.md. The seam that
// needs protocol-specific knowledge is the staker set per LRT, which is data
// (configs/lrts.json), not code.
package eigenlayer

import (
	"context"
	"fmt"
	"math/big"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

// Mainnet core addresses (verified against the current EigenLayer deployment).
const (
	addrDelegationManager = "0x39053D51B77DC0d36036Fc1fCc8Cb819df8Ef37A"
	addrAVSDirectory      = "0x135DDa560e946695d6f155dACaFC6f1F25C1F5AF"
	addrAllocationManager = "0x948a420b8CC1d6BFd0B6087C2E7c344a2CD0bc39"
)

// avsRegEventSig is keccak256("OperatorAVSRegistrationStatusUpdated(address,address,uint8)").
var avsRegEventSig = crypto.Keccak256Hash([]byte("OperatorAVSRegistrationStatusUpdated(address,address,uint8)"))

// EigenLayer's slashing upgrade (ELIP-002) moved staker share accounting onto
// DelegationManager. getDepositedShares ignores slashing; getWithdrawableShares
// is what the staker could actually withdraw, so that is the backing we report.
const abiDelegationManager = `[
  {"name":"delegatedTo","type":"function","stateMutability":"view","inputs":[{"name":"staker","type":"address"}],"outputs":[{"name":"","type":"address"}]},
  {"name":"getDepositedShares","type":"function","stateMutability":"view","inputs":[{"name":"staker","type":"address"}],"outputs":[{"name":"","type":"address[]"},{"name":"","type":"uint256[]"}]},
  {"name":"getWithdrawableShares","type":"function","stateMutability":"view","inputs":[{"name":"staker","type":"address"},{"name":"strategies","type":"address[]"}],"outputs":[{"name":"withdrawableShares","type":"uint256[]"},{"name":"depositShares","type":"uint256[]"}]}
]`

const abiAllocationManager = `[
  {"name":"getRegisteredSets","type":"function","stateMutability":"view","inputs":[{"name":"operator","type":"address"}],"outputs":[{"name":"operatorSets","type":"tuple[]","components":[{"name":"avs","type":"address"},{"name":"id","type":"uint32"}]}]}
]`

// Live reads EigenLayer state directly from an Ethereum RPC endpoint.
type Live struct {
	ec        *ethclient.Client
	logs      *ethclient.Client // AVSDirectory log scan; same as ec unless XRAY_LOGS_RPC is set
	block     *big.Int          // pinned snapshot block; all reads use it
	timestamp int64             // pinned block's timestamp

	dm    common.Address
	dmABI abi.ABI
	amABI abi.ABI

	// avsFromBlock bounds the AVSDirectory log scan (public RPCs cap getLogs range).
	avsFromBlock uint64
}

// NewLive dials rpcURL, pins the current head block, and prepares the core
// contract call interfaces.
func NewLive(ctx context.Context, rpcURL string) (*Live, error) {
	ec, err := ethclient.DialContext(ctx, rpcURL)
	if err != nil {
		return nil, fmt.Errorf("dial rpc: %w", err)
	}
	hdr, err := ec.HeaderByNumber(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("get head block: %w", err)
	}
	head := hdr.Number.Uint64()
	dmABI, err := abi.JSON(strings.NewReader(abiDelegationManager))
	if err != nil {
		return nil, err
	}
	amABI, err := abi.JSON(strings.NewReader(abiAllocationManager))
	if err != nil {
		return nil, err
	}
	from := uint64(0)
	if head > 250_000 { // ~5 weeks of recent registrations by default
		from = head - 250_000
	}
	// XRAY_AVS_FROM_BLOCK widens the operator->AVS log scan (e.g. 19000000 to
	// reach AVSDirectory's M2 launch). Lower = more complete AVS edges, slower.
	if v := os.Getenv("XRAY_AVS_FROM_BLOCK"); v != "" {
		if b, err := strconv.ParseUint(v, 10, 64); err == nil {
			from = b
		}
	}
	logs := ec
	// Free endpoints that serve state reads often refuse old logs, and the other
	// way round, so the log scan can go to a different one.
	if u := os.Getenv("XRAY_LOGS_RPC"); u != "" {
		if logs, err = ethclient.DialContext(ctx, u); err != nil {
			return nil, fmt.Errorf("dial XRAY_LOGS_RPC: %w", err)
		}
	}
	return &Live{
		ec:           ec,
		logs:         logs,
		block:        new(big.Int).SetUint64(head),
		timestamp:    int64(hdr.Time),
		dm:           common.HexToAddress(addrDelegationManager),
		dmABI:        dmABI,
		amABI:        amABI,
		avsFromBlock: from,
	}, nil
}

// SetAVSFromBlock overrides the lower bound of the AVSDirectory log scan.
func (l *Live) SetAVSFromBlock(b uint64) { l.avsFromBlock = b }

func (l *Live) callOpts(ctx context.Context) *bind.CallOpts {
	return &bind.CallOpts{Context: ctx, BlockNumber: l.block}
}

func (l *Live) BlockNumber(ctx context.Context) (uint64, error) { return l.block.Uint64(), nil }

func (l *Live) BlockTime(ctx context.Context) (int64, error) { return l.timestamp, nil }

// LRTBacking reads one LRT's backing from its configured staker contract(s).
func (l *Live) LRTBacking(ctx context.Context, cfg LRTConfig) (Backing, error) {
	stakers := parseAddrList(cfg.Extra["stakers"])
	if len(stakers) == 0 {
		return Backing{}, fmt.Errorf("eigenlayer: no stakers configured for %s; set Extra.stakers in configs/lrts.json", cfg.Symbol)
	}
	dm := bind.NewBoundContract(l.dm, l.dmABI, l.ec, l.ec, l.ec)

	v := newValuer(l.ec, l.callOpts(ctx))
	var positions []position

	for _, staker := range stakers {
		// strategies this staker is in, then what it could withdraw from each
		var depOut []interface{}
		if err := dm.Call(l.callOpts(ctx), &depOut, "getDepositedShares", staker); err != nil {
			return Backing{}, fmt.Errorf("getDepositedShares(%s): %w", staker, err)
		}
		strategies, _ := depOut[0].([]common.Address)
		if len(strategies) == 0 {
			continue
		}
		var wdOut []interface{}
		if err := dm.Call(l.callOpts(ctx), &wdOut, "getWithdrawableShares", staker, strategies); err != nil {
			return Backing{}, fmt.Errorf("getWithdrawableShares(%s): %w", staker, err)
		}
		shares, _ := wdOut[0].([]*big.Int)
		if len(shares) != len(strategies) {
			return Backing{}, fmt.Errorf("getWithdrawableShares(%s): got %d amounts for %d strategies", staker, len(shares), len(strategies))
		}

		// who this staker delegates to
		var delOut []interface{}
		if err := dm.Call(l.callOpts(ctx), &delOut, "delegatedTo", staker); err != nil {
			return Backing{}, fmt.Errorf("delegatedTo(%s): %w", staker, err)
		}
		op, _ := delOut[0].(common.Address)

		for i, strat := range strategies {
			if shares[i].Sign() == 0 {
				continue
			}
			p, err := v.position(strat, shares[i])
			if err != nil {
				return Backing{}, fmt.Errorf("%s staker %s: %w", cfg.Symbol, staker, err)
			}
			p.operator = op
			positions = append(positions, p)
		}
	}
	return aggregate(positions), nil
}

// OperatorAVSs resolves which AVSs each operator secures. All operators share
// one log scan, so the cost does not grow with the operator count.
func (l *Live) OperatorAVSs(ctx context.Context, operators []string) (map[string][]string, error) {
	if len(operators) == 0 {
		return nil, nil
	}
	found := map[common.Address]map[common.Address]bool{} // operator -> AVS set
	topics := make([]common.Hash, 0, len(operators))
	am := bind.NewBoundContract(common.HexToAddress(addrAllocationManager), l.amABI, l.ec, l.ec, l.ec)
	for _, o := range operators {
		op := common.HexToAddress(o)
		found[op] = map[common.Address]bool{}
		topics = append(topics, common.BytesToHash(op.Bytes()))

		var out []interface{}
		if err := am.Call(l.callOpts(ctx), &out, "getRegisteredSets", op); err != nil {
			return nil, fmt.Errorf("getRegisteredSets(%s): %w", op, err)
		}
		type operatorSet struct {
			Avs common.Address
			Id  uint32
		}
		for _, set := range *abi.ConvertType(out[0], new([]operatorSet)).(*[]operatorSet) {
			found[op][set.Avs] = true
		}
	}

	type edge struct{ op, avs common.Address }
	registered := map[edge]bool{} // logs arrive in chain order, so the last write wins
	const chunk = 9000
	lastLog := time.Now()
	for from := l.avsFromBlock; from <= l.block.Uint64(); from += chunk + 1 {
		to := from + chunk
		if to > l.block.Uint64() {
			to = l.block.Uint64()
		}
		if time.Since(lastLog) > 30*time.Second {
			lastLog = time.Now()
			fmt.Fprintf(os.Stderr, "avs log scan: block %d of %d\n", from, l.block)
		}
		q := ethereum.FilterQuery{
			FromBlock: new(big.Int).SetUint64(from),
			ToBlock:   new(big.Int).SetUint64(to),
			Addresses: []common.Address{common.HexToAddress(addrAVSDirectory)},
			Topics:    [][]common.Hash{{avsRegEventSig}, topics},
		}
		logs, err := l.filterLogs(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("avs log scan [%d,%d]: %w", from, to, err)
		}
		for _, lg := range logs {
			if len(lg.Topics) < 3 || len(lg.Data) == 0 {
				continue
			}
			e := edge{common.BytesToAddress(lg.Topics[1].Bytes()), common.BytesToAddress(lg.Topics[2].Bytes())}
			registered[e] = lg.Data[len(lg.Data)-1] == 1 // uint8 status, 1 = REGISTERED
		}
	}
	for e, ok := range registered {
		if ok && found[e.op] != nil {
			found[e.op][e.avs] = true
		}
	}

	res := make(map[string][]string, len(operators))
	for _, o := range operators {
		for avs := range found[common.HexToAddress(o)] {
			res[o] = append(res[o], strings.ToLower(avs.Hex()))
		}
		sort.Strings(res[o])
	}
	return res, nil
}

// filterLogs retries: a full-history scan is hundreds of requests, and one
// gateway timeout or a hung connection should not throw the whole snapshot away.
func (l *Live) filterLogs(ctx context.Context, q ethereum.FilterQuery) (logs []types.Log, err error) {
	for try := 1; ; try++ {
		tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		logs, err = l.logs.FilterLogs(tctx, q)
		cancel()
		if err == nil || try == 8 {
			return logs, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(try) * time.Second):
		}
	}
}

func parseAddrList(s string) []common.Address {
	var out []common.Address
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, common.HexToAddress(p))
	}
	return out
}
