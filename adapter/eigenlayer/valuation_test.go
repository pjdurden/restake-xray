package eigenlayer

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
)

// recordedCaller answers eth_call from values read on mainnet at block 26705514
// for ynLSDe staking node 0x7e312a16214cedb43e3cd68bdc508c36cfd7c356,
// rounded to 16 digits. The ETHx amount is made up; its rate is the recorded one.
type recordedCaller map[common.Address]map[string]interface{}

func (r recordedCaller) CodeAt(context.Context, common.Address, *big.Int) ([]byte, error) {
	return []byte{1}, nil
}

func (r recordedCaller) CallContract(_ context.Context, m ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	method, err := valuationABI.MethodById(m.Data[:4])
	if err != nil {
		return nil, err
	}
	v, ok := r[*m.To][method.Name]
	if !ok {
		return nil, fmt.Errorf("unexpected call %s.%s", m.To, method.Name)
	}
	return method.Outputs.Pack(v)
}

var (
	stETHStrategy = common.HexToAddress("0x93c4b944D05dfe6df7645A86cd2206016c51564D")
	sfrxStrategy  = common.HexToAddress("0x8CA7A5d6f3acd3A7A8bC468a8CD0FB14B6BD28b6")
	ethxStrategy  = common.HexToAddress("0x9d7eD45EE2E8FC5482fa2428f15C971e6369011d")
	stETH         = common.HexToAddress("0xae7ab96520DE3A18E5e111B5EaAb095312D7fE84")
	sfrxETH       = common.HexToAddress("0xac3E018457B222d93114458476f3E3416Abbe38F")
	ethx          = common.HexToAddress("0xA35b1B31Ce002FBF2058D22F30f95D405200A15b")
	staderManager = common.HexToAddress("0xcf5EA1b38380f6aF39068375516Daf40Ed70D299")
	unknownStrat  = common.HexToAddress("0x01")
	unknownToken  = common.HexToAddress("0x02")
	op1           = common.HexToAddress("0xa1")
	op2           = common.HexToAddress("0xa2")
)

func wei(s string) *big.Int {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic(s)
	}
	return n
}

func recorded() recordedCaller {
	return recordedCaller{
		stETHStrategy: {"underlyingToken": stETH, "sharesToUnderlyingView": wei("109539867588054200")},
		stETH:         {"symbol": "stETH", "decimals": uint8(18)},
		sfrxStrategy:  {"underlyingToken": sfrxETH, "sharesToUnderlyingView": wei("7153733416120140000")},
		sfrxETH:       {"symbol": "sfrxETH", "decimals": uint8(18), "convertToAssets": wei("8426749693859277000")},
		ethxStrategy:  {"underlyingToken": ethx, "sharesToUnderlyingView": wei("2000000000000000000")},
		ethx:          {"symbol": "ETHx", "decimals": uint8(18)},
		staderManager: {"getExchangeRate": wei("1104287228973856629")},
		unknownStrat:  {"underlyingToken": unknownToken, "sharesToUnderlyingView": big.NewInt(5)},
		unknownToken:  {"symbol": "WAT", "decimals": uint8(18)},
	}
}

func TestPositionConvertsSharesToETH(t *testing.T) {
	v := newValuer(recorded(), &bind.CallOpts{})
	cases := []struct {
		name          string
		strategy      common.Address
		shares        string
		symbol        string
		amount, ethIs string
	}{
		{"beacon ETH is already wei", beaconChainStrategy, "5", "ETH", "5", "5"},
		{"stETH shares grow through the strategy", stETHStrategy, "98652266760009310", "stETH", "109539867588054200", "109539867588054200"},
		{"sfrxETH also needs its own vault rate", sfrxStrategy, "7153733416120140000", "sfrxETH", "7153733416120140000", "8426749693859277000"},
		{"ETHx uses Stader's rate", ethxStrategy, "2000000000000000000", "ETHx", "2000000000000000000", "2208574457947713258"},
	}
	for _, c := range cases {
		p, err := v.position(c.strategy, wei(c.shares))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if p.symbol != c.symbol || p.amount.String() != c.amount || p.eth.String() != c.ethIs {
			t.Errorf("%s: got %s amount=%s eth=%s", c.name, p.symbol, p.amount, p.eth)
		}
	}
}

func TestPositionRejectsTokenWithoutRate(t *testing.T) {
	_, err := newValuer(recorded(), &bind.CallOpts{}).position(unknownStrat, big.NewInt(5))
	if err == nil || !strings.Contains(err.Error(), "WAT") {
		t.Fatalf("want an error naming the unpriced token, got %v", err)
	}
}

func TestAggregateSumsETHNotShares(t *testing.T) {
	b := aggregate([]position{
		{strategy: sfrxStrategy, token: sfrxETH, symbol: "sfrxETH", decimals: 18, amount: big.NewInt(100), eth: big.NewInt(118), operator: op1},
		{strategy: beaconChainStrategy, token: beaconChainStrategy, symbol: "ETH", decimals: 18, amount: big.NewInt(50), eth: big.NewInt(50), operator: op1},
		{strategy: sfrxStrategy, token: sfrxETH, symbol: "sfrxETH", decimals: 18, amount: big.NewInt(10), eth: big.NewInt(12), operator: op2},
		{strategy: beaconChainStrategy, token: beaconChainStrategy, symbol: "ETH", decimals: 18, amount: big.NewInt(1), eth: big.NewInt(1)}, // undelegated
	})
	if b.Restaked != "181" {
		t.Errorf("restaked = %s, want 181", b.Restaked)
	}
	if len(b.Delegations) != 2 || b.Delegations[0].Amount != "168" || b.Delegations[1].Amount != "12" {
		t.Errorf("delegations = %+v", b.Delegations)
	}
	if len(b.Collateral) != 2 || b.Collateral[0].Amount != "110" || b.Collateral[0].ETHValue != "130" || b.Collateral[1].Amount != "51" {
		t.Errorf("collateral = %+v", b.Collateral)
	}
}
