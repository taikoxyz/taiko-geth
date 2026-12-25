package misc

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
)

func TestCalcEIP4396BaseFeeMinClampTaikoMainnet(t *testing.T) {
	parent := &types.Header{
		Number:   big.NewInt(1),
		GasLimit: 20_000_000,
		GasUsed:  0,
		BaseFee:  big.NewInt(1_000_000),
	}
	config := &params.ChainConfig{ChainID: new(big.Int).Set(params.TaikoMainnetNetworkID)}

	have := CalcEIP4396BaseFee(config, parent, 2, 0)
	want := big.NewInt(10_000_000)
	if have.Cmp(want) != 0 {
		t.Fatalf("unexpected base fee: have %s, want %s", have, want)
	}
}

func TestCalcEIP4396BaseFeeMinClampNonMainnetTaiko(t *testing.T) {
	parent := &types.Header{
		Number:   big.NewInt(1),
		GasLimit: 20_000_000,
		GasUsed:  0,
		BaseFee:  big.NewInt(1_000_000),
	}
	config := &params.ChainConfig{ChainID: new(big.Int).Set(params.TaikoHoodiNetworkID)}

	have := CalcEIP4396BaseFee(config, parent, 2, 0)
	want := big.NewInt(5_000_000)
	if have.Cmp(want) != 0 {
		t.Fatalf("unexpected base fee: have %s, want %s", have, want)
	}
}

func TestCalcEIP4396BaseFeeMaxClampUnchanged(t *testing.T) {
	parent := &types.Header{
		Number:   big.NewInt(1),
		GasLimit: 20_000_000,
		GasUsed:  20_000_000,
		BaseFee:  big.NewInt(1_000_000_000),
	}

	tests := []struct {
		name   string
		chain  *big.Int
		expect *big.Int
	}{
		{
			name:   "taikoMainnet",
			chain:  params.TaikoMainnetNetworkID,
			expect: big.NewInt(1_000_000_000),
		},
		{
			name:   "taikoNonMainnet",
			chain:  params.TaikoHoodiNetworkID,
			expect: big.NewInt(1_000_000_000),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := &params.ChainConfig{ChainID: new(big.Int).Set(tc.chain)}
			have := CalcEIP4396BaseFee(config, parent, 2, 0)
			if have.Cmp(tc.expect) != 0 {
				t.Fatalf("unexpected base fee: have %s, want %s", have, tc.expect)
			}
		})
	}
}

// TestCalcEIP4396BaseFeeEtnaTarget follows a chain of empty blocks over the fork.
// The first Etna block is priced with the 4 second target although its parent is an
// Unzen block, and the last Unzen block still with 2 seconds. The values are the ones
// the reference client computes for the same chain.
func TestCalcEIP4396BaseFeeEtnaTarget(t *testing.T) {
	etna := uint64(100)
	config := &params.ChainConfig{
		ChainID:     new(big.Int).Set(params.TaikoInternalNetworkID),
		LondonBlock: common.Big0,
		EtnaTime:    &etna,
	}
	parent := &types.Header{Number: common.Big0, GasLimit: 30_000_000, BaseFee: big.NewInt(10_000_000)}
	var parentBlockTime uint64
	for _, tt := range []struct {
		time uint64
		want int64
	}{
		{97, 25_000_000}, {98, 19_062_500}, {99, 17_871_094}, {100, 17_312_623},
	} {
		have := CalcEIP4396BaseFee(config, parent, parentBlockTime, tt.time)
		if have.Int64() != tt.want {
			t.Fatalf("block at %d: base fee %v, want %d", tt.time, have, tt.want)
		}
		parentBlockTime = tt.time - parent.Time
		parent = &types.Header{Number: new(big.Int).Add(parent.Number, common.Big1), Time: tt.time, GasLimit: parent.GasLimit, BaseFee: have}
	}
}
