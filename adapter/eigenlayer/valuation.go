package eigenlayer

import (
	"fmt"
	"math/big"
	"sort"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"

	"github.com/pjdurden/restake-xray/graph"
)

// beaconChainStrategy is EigenLayer's virtual strategy for native ETH; its
// shares are already ETH wei and it has no contract behind it.
var beaconChainStrategy = common.HexToAddress("0xbeaC0eeEeeeeEEeEeEEEEeeEEeEeeeEeeEEBEaC0")

// rateSource says how one unit of a token converts to ETH.
type rateSource struct {
	contract common.Address // zero: the token rebases or is pegged, so 1 token = 1 ETH
	method   string         // "convertToAssets" (ERC-4626) or "getExchangeRate" (1e18-scaled)
}

// ethRates lists the restaked tokens we know how to value. A token that is not
// here is an error, never a silent 1:1: exchange rates differ by 10% and more.
var ethRates = map[common.Address]rateSource{
	common.HexToAddress("0xae7ab96520DE3A18E5e111B5EaAb095312D7fE84"): {}, // stETH, rebasing
	common.HexToAddress("0x856c4Efb76C1D1AE02e20CEB03A2A6a08b0b8dC3"): {}, // OETH, rebasing
	common.HexToAddress("0xac3E018457B222d93114458476f3E3416Abbe38F"): { // sfrxETH -> frxETH
		contract: common.HexToAddress("0xac3E018457B222d93114458476f3E3416Abbe38F"), method: "convertToAssets"},
	common.HexToAddress("0xA35b1B31Ce002FBF2058D22F30f95D405200A15b"): { // ETHx, via Stader StakePoolsManager
		contract: common.HexToAddress("0xcf5EA1b38380f6aF39068375516Daf40Ed70D299"), method: "getExchangeRate"},
}

const abiValuation = `[
  {"name":"underlyingToken","type":"function","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"address"}]},
  {"name":"sharesToUnderlyingView","type":"function","stateMutability":"view","inputs":[{"name":"amountShares","type":"uint256"}],"outputs":[{"name":"","type":"uint256"}]},
  {"name":"symbol","type":"function","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"string"}]},
  {"name":"decimals","type":"function","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint8"}]},
  {"name":"convertToAssets","type":"function","stateMutability":"view","inputs":[{"name":"shares","type":"uint256"}],"outputs":[{"name":"","type":"uint256"}]},
  {"name":"getExchangeRate","type":"function","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint256"}]}
]`

var valuationABI = func() abi.ABI {
	a, err := abi.JSON(strings.NewReader(abiValuation))
	if err != nil {
		panic(err)
	}
	return a
}()

// position is one staker's holding in one strategy.
type position struct {
	strategy common.Address
	token    common.Address
	symbol   string
	decimals uint8
	amount   *big.Int // underlying token base units
	eth      *big.Int // ETH wei
	operator common.Address
}

type valuer struct {
	caller bind.ContractCaller
	opts   *bind.CallOpts
}

func newValuer(caller bind.ContractCaller, opts *bind.CallOpts) valuer { return valuer{caller, opts} }

func (v valuer) call(to common.Address, method string, args ...interface{}) (interface{}, error) {
	var out []interface{}
	if err := bind.NewBoundContract(to, valuationABI, v.caller, nil, nil).Call(v.opts, &out, method, args...); err != nil {
		return nil, fmt.Errorf("%s.%s: %w", to, method, err)
	}
	return out[0], nil
}

// position converts strategy shares to the underlying token and to ETH wei.
func (v valuer) position(strategy common.Address, shares *big.Int) (position, error) {
	if strategy == beaconChainStrategy {
		return position{strategy: strategy, token: strategy, symbol: "ETH", decimals: 18, amount: shares, eth: shares}, nil
	}
	tok, err := v.call(strategy, "underlyingToken")
	if err != nil {
		return position{}, err
	}
	token := tok.(common.Address)
	sym, err := v.call(token, "symbol")
	if err != nil {
		return position{}, err
	}
	rate, ok := ethRates[token]
	if !ok {
		return position{}, fmt.Errorf("no ETH rate for %s (%s, strategy %s); add it to ethRates in valuation.go", sym, token, strategy)
	}
	dec, err := v.call(token, "decimals")
	if err != nil {
		return position{}, err
	}
	amt, err := v.call(strategy, "sharesToUnderlyingView", shares)
	if err != nil {
		return position{}, err
	}
	p := position{strategy: strategy, token: token, symbol: sym.(string), decimals: dec.(uint8), amount: amt.(*big.Int)}
	switch rate.method {
	case "":
		p.eth = p.amount
	case "convertToAssets":
		eth, err := v.call(rate.contract, rate.method, p.amount)
		if err != nil {
			return position{}, err
		}
		p.eth = eth.(*big.Int)
	case "getExchangeRate":
		r, err := v.call(rate.contract, rate.method)
		if err != nil {
			return position{}, err
		}
		p.eth = new(big.Int).Mul(p.amount, r.(*big.Int))
		p.eth.Quo(p.eth, big.NewInt(1e18))
	default:
		return position{}, fmt.Errorf("unknown rate method %q for %s", rate.method, token)
	}
	return p, nil
}

// aggregate sums positions into a Backing. Collateral keeps each token's own
// units; restaked and delegation totals are ETH wei.
func aggregate(ps []position) Backing {
	total := new(big.Int)
	coll := map[common.Address]*position{}
	byOp := map[common.Address]*big.Int{}
	for _, p := range ps {
		total.Add(total, p.eth)
		if c := coll[p.strategy]; c != nil {
			c.amount = new(big.Int).Add(c.amount, p.amount)
			c.eth = new(big.Int).Add(c.eth, p.eth)
		} else {
			cp := p
			coll[p.strategy] = &cp
		}
		if p.operator != (common.Address{}) {
			if byOp[p.operator] == nil {
				byOp[p.operator] = new(big.Int)
			}
			byOp[p.operator].Add(byOp[p.operator], p.eth)
		}
	}
	b := Backing{Restaked: total.String()}
	for strat, c := range coll {
		b.Collateral = append(b.Collateral, graph.Stake{
			Strategy: strings.ToLower(strat.Hex()), Token: strings.ToLower(c.token.Hex()),
			Symbol: c.symbol, Decimals: c.decimals, Amount: c.amount.String(), ETHValue: c.eth.String(),
		})
	}
	for op, amt := range byOp {
		b.Delegations = append(b.Delegations, graph.Delegation{Operator: strings.ToLower(op.Hex()), Amount: amt.String()})
	}
	sort.Slice(b.Collateral, func(i, j int) bool { return b.Collateral[i].Strategy < b.Collateral[j].Strategy })
	sort.Slice(b.Delegations, func(i, j int) bool { return b.Delegations[i].Operator < b.Delegations[j].Operator })
	return b
}
