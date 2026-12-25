package core

import (
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/holiman/uint256"
)

// TestEtnaScheduling pins that no built-in network schedules Etna, and that the
// devnet option changes neither the genesis block nor the other networks.
func TestEtnaScheduling(t *testing.T) {
	networks := []*big.Int{params.TaikoMainnetNetworkID, params.TaikoHoodiNetworkID, params.TaikoInternalNetworkID}
	for _, id := range networks {
		config := TaikoGenesisBlock(id.Uint64()).Config
		if config.EtnaTime != nil || config.AmsterdamTime != nil {
			t.Errorf("network %v schedules Etna at %v, Amsterdam at %v", id, config.EtnaTime, config.AmsterdamTime)
		}
	}
	unscheduled := TaikoGenesisBlock(params.TaikoInternalNetworkID.Uint64()).ToBlock()

	DevnetEtnaTime = new(uint64)
	defer func() { DevnetEtnaTime = nil }()

	for _, id := range networks {
		config := TaikoGenesisBlock(id.Uint64()).Config
		if want := id == params.TaikoInternalNetworkID; config.IsEtna(0) != want {
			t.Errorf("network %v: Etna at genesis is %v, want %v", id, config.IsEtna(0), want)
		}
		if err := config.CheckConfigForkOrder(); err != nil {
			t.Errorf("network %v: %v", id, err)
		}
	}
	scheduled := TaikoGenesisBlock(params.TaikoInternalNetworkID.Uint64()).ToBlock()
	if scheduled.Hash() != unscheduled.Hash() {
		t.Errorf("genesis hash with Etna = %v, want %v", scheduled.Hash(), unscheduled.Hash())
	}
}

// TestEtnaGenesisAlloc checks which genesis accounts rule out Etna, and that the
// check leaves a chain without Etna alone.
func TestEtnaGenesisAlloc(t *testing.T) {
	addr := common.HexToAddress("0xabcd")
	for _, tt := range []struct {
		name  string
		alloc types.GenesisAlloc
		ok    bool
	}{
		{"balance", types.GenesisAlloc{addr: {Balance: common.Big1}}, true},
		{"nonce", types.GenesisAlloc{addr: {Nonce: 1}}, true},
		{"code", types.GenesisAlloc{addr: {Code: []byte{0}}}, true},
		{"empty", types.GenesisAlloc{addr: {}}, false},
		{"storage only", types.GenesisAlloc{addr: {Balance: common.Big0, Storage: map[common.Hash]common.Hash{{1}: {1}}}}, false},
		{"canonical system contracts", types.GenesisAlloc{
			params.BeaconRootsAddress:    {Nonce: 1, Code: params.BeaconRootsCode},
			params.HistoryStorageAddress: {Nonce: 1, Code: params.HistoryStorageCode},
		}, true},
		{"funded system addresses", types.GenesisAlloc{
			params.BeaconRootsAddress: {Balance: common.Big1},
			params.SystemAddress:      {Balance: common.Big1},
		}, true},
		{"other beacon root contract", types.GenesisAlloc{params.BeaconRootsAddress: {Code: params.HistoryStorageCode}}, false},
		{"other block hash contract", types.GenesisAlloc{params.HistoryStorageAddress: {Code: []byte{0}}}, false},
		{"code of the system caller", types.GenesisAlloc{params.SystemAddress: {Code: []byte{0}}}, false},
	} {
		for _, scheduled := range []bool{true, false} {
			config := *params.TaikoChainConfig
			config.ShastaTime, config.CancunTime, config.PragueTime, config.OsakaTime, config.UnzenTime = new(uint64), new(uint64), new(uint64), new(uint64), new(uint64)
			if scheduled {
				etna := uint64(100)
				config.EtnaTime, config.AmsterdamTime = &etna, &etna
			}
			genesis := &Genesis{Config: &config, GasLimit: 30_000_000, BaseFee: common.Big1, Difficulty: common.Big0, Alloc: tt.alloc}

			db := rawdb.NewMemoryDatabase()
			_, _, _, err := SetupGenesisBlock(db, triedb.NewDatabase(db, triedb.HashDefaults), genesis)
			if want := tt.ok || !scheduled; (err == nil) != want {
				t.Errorf("%s, Etna scheduled %v: error %v, want acceptance %v", tt.name, scheduled, err, want)
			}
		}
	}
}

// TestEtnaSystemCallGas pins that state gas of a system call has no allowance of its
// own at Etna.
func TestEtnaSystemCallGas(t *testing.T) {
	zero := uint64(0)
	config := *params.TaikoChainConfig
	config.EtnaTime, config.AmsterdamTime = &zero, &zero
	evm := vm.NewEVM(vm.BlockContext{BlockNumber: common.Big1, Random: new(common.Hash), CostPerStateByte: params.CostPerStateByte}, nil, &config, vm.Config{})

	limit, budget := systemCallGasBudget(evm)
	if want := vm.NewGasBudget(params.MaxTxGas, 0); limit != params.MaxTxGas || budget != want {
		t.Errorf("have limit %d and budget %+v, want %d and %+v", limit, budget, params.MaxTxGas, want)
	}
}

// TestEtnaIgnoresAnchorMarker checks that a transaction that was the anchor of an
// Unzen block pays like any other one when an Etna block includes it, which can
// happen after a reorg across the fork.
func TestEtnaIgnoresAnchorMarker(t *testing.T) {
	zero, etna := uint64(0), uint64(100)
	config := *params.TaikoChainConfig
	config.ShastaTime, config.CancunTime, config.PragueTime, config.OsakaTime, config.UnzenTime = &zero, &zero, &zero, &zero, &zero
	config.EtnaTime, config.AmsterdamTime = &etna, &etna

	apply := func(time uint64) error {
		statedb, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
		if err != nil {
			t.Fatal(err)
		}
		evm := vm.NewEVM(vm.BlockContext{
			CanTransfer: CanTransfer, Transfer: Transfer,
			BlockNumber: common.Big1, Time: time, Random: new(common.Hash),
			GasLimit: 30_000_000, BaseFee: common.Big1, BlobBaseFee: common.Big1, CostPerStateByte: params.CostPerStateByte,
		}, statedb, &config, vm.Config{})
		msg := &Message{
			To: &common.Address{1}, GasLimit: 100_000, IsAnchor: true, skipNonceCheck: true,
			Value: new(uint256.Int), GasPrice: uint256.NewInt(1), GasFeeCap: uint256.NewInt(1), GasTipCap: new(uint256.Int),
		}
		_, err = ApplyMessage(evm, msg, NewGasPool(evm.Context.GasLimit))
		return err
	}
	if err := apply(etna - 1); err != nil {
		t.Errorf("anchor of an Unzen block without a balance: %v", err)
	}
	if err := apply(etna); !errors.Is(err, ErrInsufficientFunds) {
		t.Errorf("the same transaction in an Etna block: have %v, want %v", err, ErrInsufficientFunds)
	}
}
