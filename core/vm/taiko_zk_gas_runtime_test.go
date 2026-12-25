package vm

import (
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

func TestZkGasStepTracker_FinishUsesNetStepGasWhenNotSpawned(t *testing.T) {
	meter := NewZkGasMeter(testSchedule())
	tracker := NewZkGasStepTracker(meter)

	tracker.Begin(0, byte(CALL), 1_000)
	if err := tracker.FinishAndCharge(0, 900); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}

	if got, want := meter.TxZkGasUsed(), uint64(2_500); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestZkGasStepTracker_FinishUsesSpawnEstimateWhenMarked(t *testing.T) {
	meter := NewZkGasMeter(testSchedule())
	tracker := NewZkGasStepTracker(meter)

	tracker.Begin(0, byte(CALL), 1_000)
	tracker.MarkCallSpawn(0)
	if err := tracker.FinishAndCharge(0, 900); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}

	if got, want := meter.TxZkGasUsed(), uint64(312_500); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestZkGasStepTracker_MarkSpawnDoesNotLeakAcrossDepths(t *testing.T) {
	meter := NewZkGasMeter(testSchedule())
	meter.Schedule().OpcodeMultipliers[byte(DELEGATECALL)] = 21

	tracker := NewZkGasStepTracker(meter)

	tracker.Begin(0, byte(CALL), 5_000)
	tracker.Begin(1, byte(DELEGATECALL), 3_000)
	tracker.MarkCallSpawn(1)

	if err := tracker.FinishAndCharge(1, 2_900); err != nil {
		t.Fatalf("child FinishAndCharge returned error: %v", err)
	}
	if err := tracker.FinishAndCharge(0, 4_700); err != nil {
		t.Fatalf("parent FinishAndCharge returned error: %v", err)
	}

	if got, want := meter.TxZkGasUsed(), uint64(81_000); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestZkGasStepTracker_OrdinaryOpcodeUsesNetStepGas(t *testing.T) {
	meter := NewZkGasMeter(testSchedule())
	tracker := NewZkGasStepTracker(meter)

	tracker.Begin(0, byte(ADD), 800)
	if err := tracker.FinishAndCharge(0, 700); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}

	if got, want := meter.TxZkGasUsed(), uint64(1_200); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestZkGasStepTracker_CreateSpawnUsesFixedEstimate(t *testing.T) {
	meter := NewZkGasMeter(testSchedule())
	tracker := NewZkGasStepTracker(meter)

	tracker.Begin(0, byte(CREATE), 10_000)
	tracker.MarkCreateSpawn(0)
	if err := tracker.FinishAndCharge(0, 100); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}

	if got, want := meter.TxZkGasUsed(), uint64(37_000); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestZkGasStepTracker_ChargePendingSpawnClearsStep(t *testing.T) {
	meter := NewZkGasMeter(testSchedule())
	tracker := NewZkGasStepTracker(meter)

	tracker.Begin(0, byte(CALL), 1_000)
	tracker.MarkCallSpawn(0)
	if err := tracker.ChargePendingSpawn(0); err != nil {
		t.Fatalf("ChargePendingSpawn returned error: %v", err)
	}
	if err := tracker.ChargePendingSpawn(0); err != nil {
		t.Fatalf("second ChargePendingSpawn returned error: %v", err)
	}
	if err := tracker.FinishAndCharge(0, 900); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}

	want := uint64(312_500)
	if got := meter.TxZkGasUsed(); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestEVMSetZkGasMeterInitializesLateBoundTracker(t *testing.T) {
	meter := NewZkGasMeter(testSchedule())
	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	code := common.Hex2Bytes("600160010100")

	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{})

	if evm.zkGasTracker != nil {
		t.Fatalf("zkGasTracker initialized unexpectedly")
	}

	evm.SetZkGasMeter(meter)
	if evm.Config.ZkGasMeter != meter {
		t.Fatalf("ZkGasMeter was not installed on Config")
	}
	if evm.zkGasTracker == nil {
		t.Fatalf("zkGasTracker was not initialized")
	}

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)
	if _, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(100_000, 0), new(uint256.Int)); err != nil {
		t.Fatalf("Call returned error: %v", err)
	}

	if got := meter.TxZkGasUsed(); got == 0 {
		t.Fatalf("TxZkGasUsed = %d, want non-zero after late meter attachment", got)
	}
}

func TestUnzenZkGasParity_EmptyCodeCallUsesConsensusSpawnSemantics(t *testing.T) {
	code := common.Hex2Bytes("60006000600060006000731111111111111111111111111111111111111111612710f100")
	got, want := executeUnzenZkGasParityCase(t, code, nil, nil)
	if got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_PrecompileCallMatchesCanonicalMeter(t *testing.T) {
	code := common.Hex2Bytes("63deadbeef600052600460006004601c60006004612710f100")
	got, want := executeUnzenZkGasParityCase(t, code, nil, nil)
	if got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_FailedPrecompileCallMatchesCanonicalMeter(t *testing.T) {
	// STATICCALL point_evaluation(0x0a) with 100k gas and zeroed 192-byte input.
	// The precompile fails, but the caller only observes ok=false and continues.
	code := common.Hex2Bytes("6000600060c06000600a620186a0fa00")
	got, want := executeUnzenZkGasParityCase(t, code, nil, nil)
	if got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_StaticLogWriteProtectionUsesRevmStaticGas(t *testing.T) {
	schedule := &ZkGasSchedule{BlockLimit: 1_000_000}
	schedule.OpcodeMultipliers[byte(LOG1)] = 7

	meter := NewZkGasMeter(schedule)
	targetAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	outerAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	// STATICCALL(gas=100000, target=targetAddr, in=0:0, out=0:0), then STOP.
	outerCode := append(common.Hex2Bytes("600060006000600073"), targetAddr.Bytes()...)
	outerCode = append(outerCode, common.Hex2Bytes("620186a0fa00")...)
	// PUSH1 0, PUSH1 0, PUSH1 0, LOG1. In a static frame this halts before
	// REVM charges LOG1 topic/data gas, leaving only LogGas as the raw step gas.
	targetCode := common.Hex2Bytes("600060006000a1")

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(outerAddr)
	statedb.SetCode(outerAddr, outerCode, tracing.CodeChangeUnspecified)
	statedb.CreateAccount(targetAddr)
	statedb.SetCode(targetAddr, targetCode, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &outerAddr, ActivePrecompiles(rules), nil)

	if _, _, err := evm.Call(common.Address{}, outerAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int)); err != nil {
		t.Fatalf("Call returned error: %v", err)
	}
	if got, want := meter.TxZkGasUsed(), params.LogGas*7; got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_StaticCreateWriteProtectionUsesRevmStaticGas(t *testing.T) {
	for _, tt := range []struct {
		name       string
		opcode     OpCode
		targetCode []byte
	}{
		{
			name:       "create",
			opcode:     CREATE,
			targetCode: common.Hex2Bytes("600060006000f0"),
		},
		{
			name:       "create2",
			opcode:     CREATE2,
			targetCode: common.Hex2Bytes("6000600060006000f5"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			schedule := &ZkGasSchedule{BlockLimit: 1_000_000}
			schedule.OpcodeMultipliers[byte(tt.opcode)] = 1

			meter := NewZkGasMeter(schedule)
			targetAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
			outerAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
			// STATICCALL(gas=100000, target=targetAddr, in=0:0, out=0:0), then STOP.
			outerCode := append(common.Hex2Bytes("600060006000600073"), targetAddr.Bytes()...)
			outerCode = append(outerCode, common.Hex2Bytes("620186a0fa00")...)

			rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
			statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
			statedb.CreateAccount(outerAddr)
			statedb.SetCode(outerAddr, outerCode, tracing.CodeChangeUnspecified)
			statedb.CreateAccount(targetAddr)
			statedb.SetCode(targetAddr, tt.targetCode, tracing.CodeChangeUnspecified)
			statedb.Finalise(params.Rules{IsEIP158: true})

			evm := NewEVM(BlockContext{
				CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
				Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
				BlockNumber: big.NewInt(1),
				Time:        1,
				Random:      &common.Hash{},
			}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
			statedb.Prepare(rules, common.Address{}, common.Address{}, &outerAddr, ActivePrecompiles(rules), nil)

			if _, _, err := evm.Call(common.Address{}, outerAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int)); err != nil {
				t.Fatalf("Call returned error: %v", err)
			}
			if got, want := meter.TxZkGasUsed(), uint64(0); got != want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
			}
		})
	}
}

func TestUnzenZkGasParity_NestedCallDoesNotLeakSpawnState(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	outerCode := common.Hex2Bytes("60006000600060006000732000000000000000000000000000000000000000612710f100")
	innerCode := common.Hex2Bytes("60006000600060006000732222222222222222222222222222222222222222612710f100")

	got, want := executeUnzenZkGasParityCase(t, outerCode, map[common.Address][]byte{
		innerAddr: innerCode,
	}, nil)
	if got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_CreateOutOfFundsUsesConsensusSpawnSemantics(t *testing.T) {
	code := common.Hex2Bytes("60016000600060006000f06000")
	got, want := executeUnzenZkGasParityCase(t, code, nil, func(_ common.Address, _ common.Address, value *uint256.Int) bool {
		return value.IsZero()
	})
	if got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_EmptyCodeCallShortCircuitUsesSpawnEstimate(t *testing.T) {
	evm, meter := newUnzenShortCircuitEVM(t, nil)

	evm.zkGasTracker.Begin(0, byte(CALL), 1_000)
	_, gasLeft, err := evm.Call(common.Address{}, common.Address{0x11}, nil, NewGasBudget(1_000, 0), new(uint256.Int))
	if err != nil {
		t.Fatalf("Call error = %v, want nil", err)
	}
	if gasLeft.ExecutionGas != 1_000 {
		t.Fatalf("gasLeft = %d, want %d", gasLeft.ExecutionGas, 1_000)
	}
	if err := evm.zkGasTracker.FinishAndCharge(0, gasLeft.ExecutionGas); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}
	want := UnzenZkGasSchedule.SpawnEstimates.Call * uint64(UnzenZkGasSchedule.OpcodeMultipliers[byte(CALL)])
	if got := meter.TxZkGasUsed(); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_EmptyCodeStaticCallShortCircuitUsesSpawnEstimate(t *testing.T) {
	evm, meter := newUnzenShortCircuitEVM(t, nil)

	evm.zkGasTracker.Begin(0, byte(STATICCALL), 1_000)
	_, gasLeft, err := evm.StaticCall(common.Address{}, common.Address{0xfe}, nil, NewGasBudget(1_000, 0))
	if err != nil {
		t.Fatalf("StaticCall error = %v, want nil", err)
	}
	if gasLeft.ExecutionGas != 1_000 {
		t.Fatalf("gasLeft = %d, want %d", gasLeft.ExecutionGas, 1_000)
	}
	if err := evm.zkGasTracker.FinishAndCharge(0, gasLeft.ExecutionGas); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}
	want := UnzenZkGasSchedule.SpawnEstimates.StaticCall * uint64(UnzenZkGasSchedule.OpcodeMultipliers[byte(STATICCALL)])
	if got := meter.TxZkGasUsed(); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_CallOutOfFundsShortCircuitUsesSpawnEstimate(t *testing.T) {
	evm, meter := newUnzenShortCircuitEVM(t, func(StateDB, common.Address, *uint256.Int) bool {
		return false
	})

	evm.zkGasTracker.Begin(0, byte(CALL), 1_000)
	_, gasLeft, err := evm.Call(common.Address{}, common.Address{0x11}, nil, NewGasBudget(1_000, 0), uint256.NewInt(1))
	if err != ErrInsufficientBalance {
		t.Fatalf("Call error = %v, want %v", err, ErrInsufficientBalance)
	}
	if gasLeft.ExecutionGas != 1_000 {
		t.Fatalf("gasLeft = %d, want %d", gasLeft.ExecutionGas, 1_000)
	}
	if err := evm.zkGasTracker.FinishAndCharge(0, gasLeft.ExecutionGas); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}
	want := UnzenZkGasSchedule.SpawnEstimates.Call * uint64(UnzenZkGasSchedule.OpcodeMultipliers[byte(CALL)])
	if got := meter.TxZkGasUsed(); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_CreateOutOfFundsShortCircuitUsesSpawnEstimate(t *testing.T) {
	evm, meter := newUnzenShortCircuitEVM(t, func(StateDB, common.Address, *uint256.Int) bool {
		return false
	})

	evm.zkGasTracker.Begin(0, byte(CREATE), 1_000)
	_, _, gasLeft, err := evm.Create(common.Address{}, []byte{byte(STOP)}, NewGasBudget(1_000, 0), uint256.NewInt(1))
	if err != ErrInsufficientBalance {
		t.Fatalf("Create error = %v, want %v", err, ErrInsufficientBalance)
	}
	if gasLeft.ExecutionGas != 1_000 {
		t.Fatalf("gasLeft = %d, want %d", gasLeft.ExecutionGas, 1_000)
	}
	if err := evm.zkGasTracker.FinishAndCharge(0, gasLeft.ExecutionGas); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}
	want := UnzenZkGasSchedule.SpawnEstimates.Create * uint64(UnzenZkGasSchedule.OpcodeMultipliers[byte(CREATE)])
	if got := meter.TxZkGasUsed(); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGasParity_DepthExceededCallShortCircuitUsesSpawnEstimate(t *testing.T) {
	// Depth-exceeded charging is extrapolated from the Rust reference EVM's
	// deferred spawn-callback model because the source path does not expose a
	// direct callback contract for this short-circuit.
	evm, meter := newUnzenShortCircuitEVM(t, nil)
	depth := int(params.CallCreateDepth) + 1
	evm.depth = depth
	evm.zkGasTracker.Begin(depth, byte(CALL), 1_000)

	_, gasLeft, err := evm.Call(common.Address{}, common.Address{0x11}, nil, NewGasBudget(1_000, 0), new(uint256.Int))
	if err != ErrDepth {
		t.Fatalf("Call error = %v, want %v", err, ErrDepth)
	}
	if gasLeft.ExecutionGas != 1_000 {
		t.Fatalf("gasLeft = %d, want %d", gasLeft.ExecutionGas, 1_000)
	}
	if err := evm.zkGasTracker.FinishAndCharge(depth, gasLeft.ExecutionGas); err != nil {
		t.Fatalf("FinishAndCharge returned error: %v", err)
	}
	want := UnzenZkGasSchedule.SpawnEstimates.Call * uint64(UnzenZkGasSchedule.OpcodeMultipliers[byte(CALL)])
	if got := meter.TxZkGasUsed(); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGas_StaticGasOutOfGasChargesFullPreStepGas(t *testing.T) {
	// Static-gas OOG spends all remaining frame gas, so zk accounting must
	// charge the full pre-step gas. ADD has constantGas=3; with only 2 gas
	// remaining the static check fails before any deduction.
	schedule := &ZkGasSchedule{BlockLimit: 1_000_000}
	schedule.OpcodeMultipliers[byte(ADD)] = 5
	meter := NewZkGasMeter(schedule)

	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	// PUSH1 1 PUSH1 2 ADD STOP. PUSH1 costs 3 gas each; with 8 gas the second
	// PUSH1 leaves 2 gas, then ADD's static cost of 3 trips static-gas OOG.
	code := common.Hex2Bytes("600160020100")

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	if _, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(8, 0), new(uint256.Int)); err != ErrOutOfGas {
		t.Fatalf("Call error = %v, want %v", err, ErrOutOfGas)
	}
	if got, want := meter.TxZkGasUsed(), uint64(2*5); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGas_MemoryExpansionOutOfGasChargesOnlyStaticGas(t *testing.T) {
	// REVM memory-resize OOG does not spend all remaining gas: MSTORE has
	// staticGas=3, then memory expansion needs another 3 gas; with only 5 gas
	// before MSTORE, the dynamic check fails after static gas is deducted, and
	// the reference inspector observes 2 gas remaining in step_end.
	schedule := &ZkGasSchedule{BlockLimit: 1_000_000}
	schedule.OpcodeMultipliers[byte(MSTORE)] = 7
	meter := NewZkGasMeter(schedule)

	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	// PUSH1 0xff PUSH1 0x00 MSTORE STOP. With 11 gas, the two PUSH1 opcodes
	// leave 5 gas for MSTORE, which then trips dynamic memory-expansion OOG.
	code := common.Hex2Bytes("60ff60005200")

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	if _, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(11, 0), new(uint256.Int)); err != ErrOutOfGas {
		t.Fatalf("Call error = %v, want %v", err, ErrOutOfGas)
	}
	if got, want := meter.TxZkGasUsed(), uint64(3*7); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGas_Block4796MstoreOverflowChargesStaticGas(t *testing.T) {
	// Block 4796 tx 1 fails at pc=2451 on MSTORE with InvalidOperandOOG.
	// alethia-reth observes the MSTORE step_end after static gas is spent, so
	// the block difficulty includes one extra MSTORE static charge: 3 * 22.
	schedule := &ZkGasSchedule{BlockLimit: 1_000_000}
	schedule.OpcodeMultipliers[byte(MSTORE)] = 22
	meter := NewZkGasMeter(schedule)

	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	// PUSH1 0x21 PUSH32 0x8000...0000 MSTORE STOP. The offset cannot fit in
	// uint64, so go-ethereum reports ErrGasUintOverflow before resizing memory.
	code := common.Hex2Bytes("60217f80000000000000000000000000000000000000000000000000000000000000005200")

	rules := params.MergedTestChainConfig.Rules(big.NewInt(4796), true, 1777923078)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(4796),
		Time:        1777923078,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	if _, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(100_000, 0), new(uint256.Int)); err != ErrGasUintOverflow {
		t.Fatalf("Call error = %v, want %v", err, ErrGasUintOverflow)
	}
	if got, want := meter.TxZkGasUsed(), uint64(3*22); got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGas_KeccakMemoryExpansionOutOfGasChargesPreResizeGas(t *testing.T) {
	// KECCAK256 charges static gas and per-word hash gas before memory resize.
	// With 45 gas before KECCAK256, REVM charges 30 static + 12 hash gas, then
	// memory resize needs another 6 gas and fails with 3 gas still remaining.
	schedule := &ZkGasSchedule{BlockLimit: 1_000_000}
	schedule.OpcodeMultipliers[byte(KECCAK256)] = 7
	meter := NewZkGasMeter(schedule)

	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	// PUSH1 0x40 PUSH1 0x00 KECCAK256 STOP. The two PUSH1 opcodes leave 45 gas
	// for KECCAK256.
	code := common.Hex2Bytes("604060002000")

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	if _, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(51, 0), new(uint256.Int)); err != ErrOutOfGas {
		t.Fatalf("Call error = %v, want %v", err, ErrOutOfGas)
	}
	if got, want := meter.TxZkGasUsed(), (params.Keccak256Gas+2*params.Keccak256WordGas)*7; got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func TestUnzenZkGas_CallMemoryExpansionOutOfGasChargesOnlyStaticGas(t *testing.T) {
	// CALL resolves input/output memory before account/call gas. The target is
	// a warm precompile, but memory resize fails before dispatch, so the CALL is
	// charged as a non-spawn step with only its static warm-access gas.
	schedule := &ZkGasSchedule{BlockLimit: 1_000_000}
	schedule.OpcodeMultipliers[byte(CALL)] = 7
	meter := NewZkGasMeter(schedule)

	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	// CALL(gas=0, to=0x01, value=0, in=0:32, out=0:0). The seven PUSH1
	// opcodes leave 102 gas for CALL: enough for the 100 static gas, but not
	// enough for the 3 gas input-memory expansion.
	code := common.Hex2Bytes("6000600060206000600060016000f100")

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	if _, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(123, 0), new(uint256.Int)); !errors.Is(err, ErrOutOfGas) {
		t.Fatalf("Call error = %v, want %v", err, ErrOutOfGas)
	}
	if got, want := meter.TxZkGasUsed(), params.WarmStorageReadCostEIP2929*7; got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d", got, want)
	}
}

func newUnzenShortCircuitEVM(t *testing.T, canTransfer func(StateDB, common.Address, *uint256.Int) bool) (*EVM, *ZkGasMeter) {
	t.Helper()

	if canTransfer == nil {
		canTransfer = func(StateDB, common.Address, *uint256.Int) bool { return true }
	}
	meter := NewZkGasMeter(&UnzenZkGasSchedule)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	blockCtx := BlockContext{
		CanTransfer: canTransfer,
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}
	evm := NewEVM(blockCtx, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	return evm, meter
}

func TestUnzenZkGas_FailedPrecompileExceedingBlockLimit_StickyError(t *testing.T) {
	// PUSH1 0 PUSH1 0 PUSH1 0xc0 PUSH1 0 PUSH1 0x0a PUSH3 0x0186a0 STATICCALL
	// STOP STOP — second STOP marks "did the loop continue past the failing
	// STATICCALL?". With the sticky check in place, only the first STOP could
	// run, but actually neither STOP runs because the loop exits at top-of-loop.
	code := common.Hex2Bytes("6000600060c06000600a620186a0fa0000")
	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	meter := NewZkGasMeter(stickySchedule())
	var observedOps []byte
	tracer := &tracing.Hooks{
		OnOpcode: func(_ uint64, op byte, _ uint64, _ uint64, _ tracing.OpContext, _ []byte, _ int, _ error) {
			observedOps = append(observedOps, op)
		},
	}
	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter, Tracer: tracer})

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	_, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err != ErrZkGasLimitExceeded {
		t.Fatalf("Call err = %v, want ErrZkGasLimitExceeded", err)
	}
	if evm.zkGasErr != ErrZkGasLimitExceeded {
		t.Fatalf("zkGasErr = %v, want ErrZkGasLimitExceeded", evm.zkGasErr)
	}
	// The STATICCALL itself ran (it's the opcode that triggered the over-limit
	// precompile charge), but the post-STATICCALL STOP must NOT have run — the
	// top-of-loop sticky check exits the frame before the next dispatch.
	var sawStaticCall bool
	for _, op := range observedOps {
		if op == 0xfa { // STATICCALL
			sawStaticCall = true
		}
		if op == 0x00 { // STOP
			t.Fatalf("STOP after over-limit STATICCALL was dispatched; sticky check failed to short-circuit. ops=%v", observedOps)
		}
	}
	if !sawStaticCall {
		t.Fatalf("STATICCALL was not dispatched; test would pass for the wrong reason. ops=%v", observedOps)
	}
}

func TestUnzenZkGas_SuccessfulPrecompileExceedingBlockLimit_StickyError(t *testing.T) {
	// STATICCALL to identity (0x04) with zero-length input. Identity always
	// succeeds, so this exercises the success path of ChargePrecompile.
	// PUSH1 0 PUSH1 32 PUSH1 0 PUSH1 0 PUSH1 0x04 PUSH3 0x018680 STATICCALL STOP
	code := common.Hex2Bytes("6000602060006000600462018680fa00")

	schedule := stickySchedule()
	// Identity precompile multiplier sized so even minimal gas use overshoots BlockLimit=1000.
	schedule.PrecompileMultipliers[common.Address{19: 0x04}] = 10_000

	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	meter := NewZkGasMeter(schedule)
	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	_, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err != ErrZkGasLimitExceeded {
		t.Fatalf("Call err = %v, want ErrZkGasLimitExceeded", err)
	}
	if evm.zkGasErr != ErrZkGasLimitExceeded {
		t.Fatalf("zkGasErr = %v, want ErrZkGasLimitExceeded", evm.zkGasErr)
	}
}

func TestUnzenZkGas_InnerFrameOpcodeExceedingBlockLimit_StickyError(t *testing.T) {
	// Outer contract CALLs into innerAddr. Inner code does ADD which trips
	// FinishAndCharge inside the inner frame. The outer opCall swallows the
	// Go error (ok=false on stack), but the sticky slot survives and aborts
	// the outer frame at the next top-of-loop check.
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")

	// Outer: PUSH1 0 PUSH1 0 PUSH1 0 PUSH1 0 PUSH1 0 PUSH20 inner PUSH3 0x0186a0 CALL STOP
	outerCode := common.Hex2Bytes("60006000600060006000732000000000000000000000000000000000000000620186a0f100")
	// Inner: PUSH1 1 PUSH1 2 ADD STOP — ADD trips the over-limit FinishAndCharge.
	// Use the corrected 6-byte form (no stray ADD).
	innerCode := common.Hex2Bytes("600160020100")

	schedule := stickySchedule()
	schedule.OpcodeMultipliers[0x01] = 1024 // ADD overshoots BlockLimit=1000.
	schedule.OpcodeMultipliers[byte(CALL)] = 1

	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, outerCode, tracing.CodeChangeUnspecified)
	statedb.CreateAccount(innerAddr)
	statedb.SetCode(innerAddr, innerCode, tracing.CodeChangeUnspecified)
	statedb.Finalise(params.Rules{IsEIP158: true})

	meter := NewZkGasMeter(schedule)
	type opEvent struct {
		op    byte
		depth int
	}
	var observed []opEvent
	tracer := &tracing.Hooks{
		OnOpcode: func(_ uint64, op byte, _ uint64, _ uint64, _ tracing.OpContext, _ []byte, depth int, _ error) {
			observed = append(observed, opEvent{op: op, depth: depth})
		},
	}
	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter, Tracer: tracer})

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	_, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err != ErrZkGasLimitExceeded {
		t.Fatalf("Call err = %v, want ErrZkGasLimitExceeded", err)
	}
	if evm.zkGasErr != ErrZkGasLimitExceeded {
		t.Fatalf("zkGasErr = %v, want ErrZkGasLimitExceeded", evm.zkGasErr)
	}
	if got, want := meter.TxZkGasUsed(), schedule.SpawnEstimates.Call; got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d for parent spawn before inner-frame zk-gas failure", got, want)
	}
	// Defense-in-depth: prove the test exercises the right path.
	// (1) The inner ADD must have dispatched after the parent spawn charge — otherwise the over-limit charge
	// never came from FinishAndCharge in the inner frame.
	// (2) The outer STOP must NOT have dispatched — otherwise the outer
	// frame ran past CALL, which would mean the sticky check failed to fire.
	var sawInnerAdd bool
	for _, ev := range observed {
		if ev.op == 0x01 && ev.depth >= 2 { // ADD inside the inner frame
			sawInnerAdd = true
		}
		if ev.op == 0x00 && ev.depth == 1 { // STOP at outer-frame depth
			t.Fatalf("outer STOP dispatched after CALL; sticky check failed to short-circuit. ops=%v", observed)
		}
	}
	if !sawInnerAdd {
		t.Fatalf("inner ADD was not dispatched; over-limit charge did not originate in inner frame. ops=%v", observed)
	}
}

func TestUnzenZkGas_SpawnLimitStopsBeforeCallFamilyChildOpcodes(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	innerCode := common.Hex2Bytes("60005400") // PUSH1 0; SLOAD; STOP

	for _, tt := range []struct {
		name          string
		opcode        OpCode
		spawnEstimate uint64
		outerCode     []byte
	}{
		{
			name:          "call",
			opcode:        CALL,
			spawnEstimate: 12_500,
			outerCode:     spawnBoundaryCallCode(CALL, innerAddr),
		},
		{
			name:          "callcode",
			opcode:        CALLCODE,
			spawnEstimate: 12_500,
			outerCode:     spawnBoundaryCallCode(CALLCODE, innerAddr),
		},
		{
			name:          "delegatecall",
			opcode:        DELEGATECALL,
			spawnEstimate: 3_500,
			outerCode:     spawnBoundaryCallCode(DELEGATECALL, innerAddr),
		},
		{
			name:          "staticcall",
			opcode:        STATICCALL,
			spawnEstimate: 3_500,
			outerCode:     spawnBoundaryCallCode(STATICCALL, innerAddr),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newSpawnBoundaryEVM(t, tt.outerCode, map[common.Address][]byte{
				innerAddr: innerCode,
			}, tt.opcode, tt.spawnEstimate)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != ErrZkGasLimitExceeded {
				t.Fatalf("Call err = %v, want ErrZkGasLimitExceeded", err)
			}
			if got := meter.TxZkGasUsed(); got != 0 {
				t.Fatalf("TxZkGasUsed = %d, want 0; child opcode ran before parent spawn charge", got)
			}
		})
	}
}

func TestUnzenZkGas_SpawnLimitStopsBeforeCreateFamilyInitcode(t *testing.T) {
	for _, tt := range []struct {
		name          string
		opcode        OpCode
		spawnEstimate uint64
		outerCode     []byte
	}{
		{
			name:          "create",
			opcode:        CREATE,
			spawnEstimate: 37_000,
			outerCode:     common.Hex2Bytes("63600054006000526004601c6000f000"),
		},
		{
			name:          "create2",
			opcode:        CREATE2,
			spawnEstimate: 44_500,
			outerCode:     common.Hex2Bytes("636000540060005260006004601c6000f500"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newSpawnBoundaryEVM(t, tt.outerCode, nil, tt.opcode, tt.spawnEstimate)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != ErrZkGasLimitExceeded {
				t.Fatalf("Call err = %v, want ErrZkGasLimitExceeded", err)
			}
			if got := meter.TxZkGasUsed(); got != 0 {
				t.Fatalf("TxZkGasUsed = %d, want 0; initcode ran before parent spawn charge", got)
			}
		})
	}
}

func TestUnzenZkGas_SpawnLimitStopsBeforePrecompileCharge(t *testing.T) {
	outerCode := common.Hex2Bytes("60006000600060006004612710fa00") // STATICCALL identity precompile
	meter, evm := newSpawnBoundaryEVM(t, outerCode, nil, STATICCALL, 3_500)

	_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err != ErrZkGasLimitExceeded {
		t.Fatalf("Call err = %v, want ErrZkGasLimitExceeded", err)
	}
	if got := meter.TxZkGasUsed(); got != 0 {
		t.Fatalf("TxZkGasUsed = %d, want 0; precompile charge ran before parent spawn charge", got)
	}
}

func executeUnzenZkGasParityCase(t *testing.T, code []byte, extraContracts map[common.Address][]byte, canTransfer func(common.Address, common.Address, *uint256.Int) bool) (uint64, uint64) {
	t.Helper()

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	collector := newZkGasTraceCollector(*activePrecompiledContracts(rules))
	meter := NewZkGasMeter(&UnzenZkGasSchedule)

	contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(contractAddr)
	statedb.SetCode(contractAddr, code, tracing.CodeChangeUnspecified)
	for addr, contractCode := range extraContracts {
		statedb.CreateAccount(addr)
		statedb.SetCode(addr, contractCode, tracing.CodeChangeUnspecified)
	}
	statedb.Finalise(params.Rules{IsEIP158: true})

	if canTransfer == nil {
		canTransfer = func(common.Address, common.Address, *uint256.Int) bool { return true }
	}
	blockCtx := BlockContext{
		CanTransfer: func(db StateDB, caller common.Address, value *uint256.Int) bool {
			return canTransfer(caller, common.Address{}, value)
		},
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}
	evm := NewEVM(blockCtx, statedb, params.MergedTestChainConfig, Config{
		Tracer:     collector.Hooks(),
		ZkGasMeter: meter,
	})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

	if _, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int)); err != nil {
		t.Fatalf("Call returned error: %v", err)
	}

	want, err := collector.CanonicalTxZkGas(&UnzenZkGasSchedule)
	if err != nil {
		t.Fatalf("CanonicalTxZkGas returned error: %v", err)
	}
	return meter.TxZkGasUsed(), want
}

var spawnBoundaryOuterAddr = common.HexToAddress("0x1000000000000000000000000000000000000000")

func spawnBoundaryCallCode(opcode OpCode, target common.Address) []byte {
	return spawnBoundaryCallCodeWithGas(opcode, target, 0x2710)
}

// spawnBoundaryCallCodeWithGas forwards the given gas to the child frame so
// tests can steer which shortfall guard a child opcode fails in.
func spawnBoundaryCallCodeWithGas(opcode OpCode, target common.Address, gas uint16) []byte {
	code := []byte{
		byte(PUSH1), 0x00, // retSize
		byte(PUSH1), 0x00, // retOffset
		byte(PUSH1), 0x00, // inSize
		byte(PUSH1), 0x00, // inOffset
	}
	if opcode == CALL || opcode == CALLCODE {
		code = append(code, byte(PUSH1), 0x00) // value
	}
	code = append(code, byte(PUSH20))
	code = append(code, target.Bytes()...)
	code = append(code, byte(PUSH2), byte(gas>>8), byte(gas), byte(opcode), byte(STOP))
	return code
}

func newSpawnBoundaryEVM(t *testing.T, outerCode []byte, extraContracts map[common.Address][]byte, opcode OpCode, spawnEstimate uint64) (*ZkGasMeter, *EVM) {
	t.Helper()

	schedule := &ZkGasSchedule{BlockLimit: spawnEstimate - 1}
	schedule.SpawnEstimates.Call = 12_500
	schedule.SpawnEstimates.CallCode = 12_500
	schedule.SpawnEstimates.DelegateCall = 3_500
	schedule.SpawnEstimates.StaticCall = 3_500
	schedule.SpawnEstimates.Create = 37_000
	schedule.SpawnEstimates.Create2 = 44_500
	schedule.OpcodeMultipliers[byte(opcode)] = 1
	schedule.OpcodeMultipliers[byte(SLOAD)] = 1
	schedule.PrecompileMultipliers = map[common.Address]uint16{
		common.BytesToAddress([]byte{0x04}): 1,
	}

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(spawnBoundaryOuterAddr)
	statedb.SetCode(spawnBoundaryOuterAddr, outerCode, tracing.CodeChangeUnspecified)
	for addr, code := range extraContracts {
		statedb.CreateAccount(addr)
		statedb.SetCode(addr, code, tracing.CodeChangeUnspecified)
	}
	statedb.Finalise(params.Rules{IsEIP158: true})

	meter := NewZkGasMeter(schedule)
	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &spawnBoundaryOuterAddr, ActivePrecompiles(rules), nil)
	return meter, evm
}

type zkGasTraceFrame struct {
	parent      int
	depth       int
	startGas    uint64
	leftOverGas uint64
	enterSeq    int
	exitSeq     int
	to          common.Address
	precompile  bool
	opcodeCount int
}

type zkGasTraceOp struct {
	frame     int
	opcode    byte
	gasBefore uint64
	seq       int
}

type zkGasTraceCollector struct {
	frames      []zkGasTraceFrame
	ops         []zkGasTraceOp
	stack       []int
	seq         int
	precompiles map[common.Address]PrecompiledContract
}

func newZkGasTraceCollector(precompiles map[common.Address]PrecompiledContract) *zkGasTraceCollector {
	return &zkGasTraceCollector{precompiles: precompiles}
}

func (c *zkGasTraceCollector) Hooks() *tracing.Hooks {
	return &tracing.Hooks{
		OnEnter: func(depth int, typ byte, from common.Address, to common.Address, input []byte, gas uint64, value *big.Int) {
			parent := -1
			if len(c.stack) > 0 {
				parent = c.stack[len(c.stack)-1]
			}
			c.frames = append(c.frames, zkGasTraceFrame{
				parent:     parent,
				depth:      depth,
				startGas:   gas,
				enterSeq:   c.seq,
				to:         to,
				precompile: c.isPrecompile(to),
			})
			c.stack = append(c.stack, len(c.frames)-1)
			c.seq++
		},
		OnExit: func(depth int, output []byte, gasUsed uint64, err error, reverted bool) {
			frameID := c.stack[len(c.stack)-1]
			c.stack = c.stack[:len(c.stack)-1]

			frame := &c.frames[frameID]
			frame.leftOverGas = frame.startGas - gasUsed
			frame.exitSeq = c.seq
			c.seq++
		},
		OnOpcode: func(pc uint64, op byte, gas, cost uint64, scope tracing.OpContext, rData []byte, depth int, err error) {
			frameID := c.stack[len(c.stack)-1]
			c.frames[frameID].opcodeCount++
			c.ops = append(c.ops, zkGasTraceOp{
				frame:     frameID,
				opcode:    op,
				gasBefore: gas,
				seq:       c.seq,
			})
			c.seq++
		},
	}
}

func (c *zkGasTraceCollector) CanonicalTxZkGas(schedule *ZkGasSchedule) (uint64, error) {
	meter := NewZkGasMeter(schedule)
	for idx, op := range c.ops {
		gasAfter := c.gasAfter(idx)
		rawGas := op.gasBefore - gasAfter
		if IsSpawnOpcode(OpCode(op.opcode)) && c.spawned(idx) {
			rawGas = meter.SpawnEstimate(op.opcode)
		}
		if err := meter.ChargeOpcode(op.opcode, rawGas); err != nil {
			return 0, err
		}
	}
	for _, frame := range c.frames {
		if !frame.precompile {
			continue
		}
		if err := meter.ChargePrecompile(frame.to, frame.startGas, frame.leftOverGas, nil); err != nil {
			return 0, err
		}
	}
	return meter.TxZkGasUsed(), nil
}

func (c *zkGasTraceCollector) gasAfter(idx int) uint64 {
	current := c.ops[idx]
	for next := idx + 1; next < len(c.ops); next++ {
		if c.ops[next].frame == current.frame {
			return c.ops[next].gasBefore
		}
	}
	return c.frames[current.frame].leftOverGas
}

func (c *zkGasTraceCollector) spawned(idx int) bool {
	current := c.ops[idx]
	frame := c.frames[current.frame]
	boundary := frame.exitSeq
	for next := idx + 1; next < len(c.ops); next++ {
		if c.ops[next].frame == current.frame {
			boundary = c.ops[next].seq
			break
		}
	}
	for _, child := range c.frames {
		if child.parent != current.frame {
			continue
		}
		if child.enterSeq > current.seq && child.enterSeq < boundary {
			return true
		}
	}
	return false
}

func (c *zkGasTraceCollector) isPrecompile(addr common.Address) bool {
	_, ok := c.precompiles[addr]
	return ok
}

// CHANGE(taiko): TestUnzenZkGas_PreExecutionFailuresMirrorRevmStaticGas pins
// the zk gas charged for opcodes that fail before go-ethereum deducts any
// gas (stack underflow/overflow and REVM's not-activated opcodes). REVM
// deducts its instruction-table static gas in step() before the instruction
// body runs, so these steps must still charge static-gas zk gas. Every
// expected value below was probed against alethia-reth under the Unzen
// schedule.
func TestUnzenZkGas_PreExecutionFailuresMirrorRevmStaticGas(t *testing.T) {
	push0Overflow := make([]byte, 1025)
	for i := range push0Overflow {
		push0Overflow[i] = byte(PUSH0)
	}

	tests := []struct {
		name      string
		code      []byte
		gas       uint64
		wantZkGas uint64
	}{
		// 3 static * 19 multiplier.
		{"add stack underflow", []byte{byte(ADD)}, 100_000, 57},
		// REVM SLOAD static gas is 100 post-Berlin (go-ethereum carries it as dynamic gas): 100 * 3.
		{"sload stack underflow", []byte{byte(SLOAD)}, 100_000, 300},
		// REVM LOG0 static gas is 375 (go-ethereum carries it as dynamic gas): 375 * 3.
		{"log0 stack underflow", []byte{byte(LOG0)}, 100_000, 1125},
		// REVM EXP static gas is 10 (go-ethereum carries it as dynamic gas): 10 * 21.
		{"exp stack underflow", []byte{byte(EXP)}, 100_000, 210},
		// REVM CREATE static gas is 0 (the 32000 is charged inside the instruction body).
		{"create stack underflow", []byte{byte(CREATE)}, 100_000, 0},
		// 3 static * 31 multiplier.
		{"swap1 stack underflow", []byte{byte(SWAP1)}, 100_000, 93},
		// Static gas exceeds the 2 gas remaining, so REVM hits OOG first and
		// spends everything: 2 * 19.
		{"add stack underflow with unpayable static gas", []byte{byte(ADD)}, 2, 38},
		// DUPN halts NotActivated in REVM after its 3 static gas is deducted;
		// the fail-safe multiplier applies: 3 * 65535.
		{"dupn not activated", []byte{0xe6}, 100_000, 196_605},
		// SLOTNUM static gas is 2: 2 * 65535.
		{"slotnum not activated", []byte{0x4b}, 100_000, 131_070},
		// 1024 successful PUSH0 steps plus the overflowing one all charge 2 * 13.
		{"push0 stack overflow", push0Overflow, 1_000_000, 26_650},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meter := NewZkGasMeter(&UnzenZkGasSchedule)
			contractAddr := common.HexToAddress("0x1000000000000000000000000000000000000000")

			rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
			statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
			statedb.CreateAccount(contractAddr)
			statedb.SetCode(contractAddr, tt.code, tracing.CodeChangeUnspecified)
			statedb.Finalise(params.Rules{IsEIP158: true})

			evm := NewEVM(BlockContext{
				CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
				Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
				BlockNumber: big.NewInt(1),
				Time:        1,
				Random:      &common.Hash{},
			}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
			statedb.Prepare(rules, common.Address{}, common.Address{}, &contractAddr, ActivePrecompiles(rules), nil)

			if _, _, err := evm.Call(common.Address{}, contractAddr, nil, NewGasBudget(tt.gas, 0), new(uint256.Int)); err == nil {
				t.Fatalf("Call succeeded, want a pre-execution failure")
			}
			if got := meter.TxZkGasUsed(); got != tt.wantZkGas {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.wantZkGas)
			}
		})
	}
}

// createAccountReadRecorder counts account-level reads per address so tests can
// prove which accounts an execution path inspected.
type createAccountReadRecorder struct {
	*state.StateDB
	reads map[common.Address]int
}

func newCreateAccountReadRecorder(inner *state.StateDB) *createAccountReadRecorder {
	return &createAccountReadRecorder{StateDB: inner, reads: make(map[common.Address]int)}
}

func (r *createAccountReadRecorder) GetCodeHash(addr common.Address) common.Hash {
	r.reads[addr]++
	return r.StateDB.GetCodeHash(addr)
}

func (r *createAccountReadRecorder) GetStorageRoot(addr common.Address) common.Hash {
	r.reads[addr]++
	return r.StateDB.GetStorageRoot(addr)
}

func (r *createAccountReadRecorder) GetNonce(addr common.Address) uint64 {
	r.reads[addr]++
	return r.StateDB.GetNonce(addr)
}

func (r *createAccountReadRecorder) Exist(addr common.Address) bool {
	r.reads[addr]++
	return r.StateDB.Exist(addr)
}

func (r *createAccountReadRecorder) GetBalance(addr common.Address) *uint256.Int {
	r.reads[addr]++
	return r.StateDB.GetBalance(addr)
}

func (r *createAccountReadRecorder) GetCode(addr common.Address) []byte {
	r.reads[addr]++
	return r.StateDB.GetCode(addr)
}

func TestUnzenZkGas_CreateSpawnLimitLeavesCreatedAccountUntouched(t *testing.T) {
	initcode := common.Hex2Bytes("60005400")
	for _, tt := range []struct {
		name          string
		opcode        OpCode
		spawnEstimate uint64
		outerCode     []byte
		createdAddr   common.Address
	}{
		{
			name:          "create",
			opcode:        CREATE,
			spawnEstimate: 37_000,
			outerCode:     common.Hex2Bytes("63600054006000526004601c6000f000"),
			createdAddr:   crypto.CreateAddress(spawnBoundaryOuterAddr, 0),
		},
		{
			name:          "create2",
			opcode:        CREATE2,
			spawnEstimate: 44_500,
			outerCode:     common.Hex2Bytes("636000540060005260006004601c6000f500"),
			createdAddr:   crypto.CreateAddress2(spawnBoundaryOuterAddr, common.Hash{}, crypto.Keccak256(initcode)),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			schedule := &ZkGasSchedule{BlockLimit: tt.spawnEstimate - 1}
			schedule.SpawnEstimates.Create = 37_000
			schedule.SpawnEstimates.Create2 = 44_500
			schedule.OpcodeMultipliers[byte(tt.opcode)] = 1

			rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
			inner, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
			inner.CreateAccount(spawnBoundaryOuterAddr)
			inner.SetCode(spawnBoundaryOuterAddr, tt.outerCode, tracing.CodeChangeUnspecified)
			inner.Finalise(params.Rules{IsEIP158: true})
			statedb := newCreateAccountReadRecorder(inner)

			meter := NewZkGasMeter(schedule)
			evm := NewEVM(BlockContext{
				CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
				Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
				BlockNumber: big.NewInt(1),
				Time:        1,
				Random:      &common.Hash{},
			}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
			statedb.Prepare(rules, common.Address{}, common.Address{}, &spawnBoundaryOuterAddr, ActivePrecompiles(rules), nil)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != ErrZkGasLimitExceeded {
				t.Fatalf("Call err = %v, want ErrZkGasLimitExceeded", err)
			}
			if got := meter.TxZkGasUsed(); got != 0 {
				t.Fatalf("TxZkGasUsed = %d, want 0", got)
			}
			if got := statedb.reads[tt.createdAddr]; got != 0 {
				t.Fatalf("created account %s read %d times before the spawn charge failed, want 0", tt.createdAddr, got)
			}
		})
	}
}

func newCreateShortfallEVM(t *testing.T, outerCode []byte, extraContracts map[common.Address][]byte) (*ZkGasMeter, *EVM) {
	t.Helper()
	return newOpcodeMirrorEVM(t, outerCode, extraContracts, CREATE, CREATE2)
}

// newOpcodeMirrorEVM builds a metered EVM whose schedule counts only the given
// opcodes (multiplier 1), so a test's TxZkGasUsed isolates their charges.
func newOpcodeMirrorEVM(t *testing.T, outerCode []byte, extraContracts map[common.Address][]byte, meteredOps ...OpCode) (*ZkGasMeter, *EVM) {
	t.Helper()

	schedule := &ZkGasSchedule{BlockLimit: 1 << 40}
	schedule.SpawnEstimates.Create = 37_000
	schedule.SpawnEstimates.Create2 = 44_500
	for _, op := range meteredOps {
		schedule.OpcodeMultipliers[byte(op)] = 1
	}

	rules := params.MergedTestChainConfig.Rules(big.NewInt(1), true, 1)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(spawnBoundaryOuterAddr)
	statedb.SetCode(spawnBoundaryOuterAddr, outerCode, tracing.CodeChangeUnspecified)
	for addr, code := range extraContracts {
		statedb.CreateAccount(addr)
		statedb.SetCode(addr, code, tracing.CodeChangeUnspecified)
	}
	statedb.Finalise(params.Rules{IsEIP158: true})

	meter := NewZkGasMeter(schedule)
	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, params.MergedTestChainConfig, Config{ZkGasMeter: meter})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &spawnBoundaryOuterAddr, ActivePrecompiles(rules), nil)
	return meter, evm
}

func TestUnzenZkGas_CreateShortfallMirrorsReferenceChargeOrder(t *testing.T) {
	for _, tt := range []struct {
		name    string
		code    []byte
		callGas uint64
		wantErr error
		want    uint64
	}{
		{
			// Initcode word cost is affordable, memory expansion is not: the
			// reference halts preserving gas, so only the initcode cost counts.
			name:    "create memory unaffordable below base cost",
			code:    common.Hex2Bytes("602063ffffffff6000f000"),
			callGas: 20_000,
			wantErr: ErrOutOfGas,
			want:    2,
		},
		{
			name:    "create2 memory unaffordable below base cost",
			code:    common.Hex2Bytes("6000602063ffffffff6000f500"),
			callGas: 20_000,
			wantErr: ErrOutOfGas,
			want:    2,
		},
		{
			// Initcode word cost itself cannot be paid: the reference spends
			// all remaining gas.
			name:    "create initcode cost unaffordable spends all",
			code:    common.Hex2Bytes("61c00060006000f000"),
			callGas: 2_000,
			wantErr: ErrOutOfGas,
			want:    1_991,
		},
		{
			// Oversized initcode halts before any charge in the reference.
			name:    "create oversized initcode below base cost charges nothing",
			code:    common.Hex2Bytes("61c00160006000f000"),
			callGas: 20_000,
			wantErr: ErrOutOfGas,
			want:    0,
		},
		{
			// Initcode and memory fit but the 32000 base cost does not: the
			// reference spends all remaining gas.
			name:    "create memory affordable base cost unaffordable spends all",
			code:    common.Hex2Bytes("602060006000f000"),
			callGas: 20_000,
			wantErr: ErrOutOfGas,
			want:    19_991,
		},
		{
			// Offset operand beyond 64 bits halts after the initcode charge.
			name:    "create offset overflow charges initcode cost",
			code:    common.Hex2Bytes("60207fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff6000f000"),
			callGas: 100_000,
			wantErr: ErrGasUintOverflow,
			want:    2,
		},
		{
			// Size operand beyond 64 bits halts before any charge.
			name:    "create size overflow charges nothing",
			code:    common.Hex2Bytes("7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff60006000f000"),
			callGas: 100_000,
			wantErr: ErrGasUintOverflow,
			want:    0,
		},
		{
			// Memory expansion cost overflows go-ethereum's cap: the reference
			// still halts preserving gas after the initcode charge.
			name:    "create memory cost overflow charges initcode cost",
			code:    common.Hex2Bytes("6020650100000000006000f000"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    2,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newCreateShortfallEVM(t, tt.code, nil)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(tt.callGas, 0), new(uint256.Int))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Call err = %v, want %v", err, tt.wantErr)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_CreateShortfallInStaticContextChargesNothing(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	innerCode := common.Hex2Bytes("602063ffffffff6000f000")
	meter, evm := newCreateShortfallEVM(t, spawnBoundaryCallCode(STATICCALL, innerAddr), map[common.Address][]byte{
		innerAddr: innerCode,
	})

	_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err != nil {
		t.Fatalf("Call returned error: %v", err)
	}
	if got := meter.TxZkGasUsed(); got != 0 {
		t.Fatalf("TxZkGasUsed = %d, want 0 for a static-context CREATE shortfall", got)
	}
}

func TestUnzenZkGas_CreateDynamicOOGInStaticContextChargesNothing(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	for _, tt := range []struct {
		name      string
		innerCode []byte
	}{
		// The fronted 32000 constant is affordable but the memory expansion
		// is not, so the shortfall surfaces in the dynamic-gas guard instead
		// of the constant-gas one. The reference halts on its static-context
		// check before charging anything.
		{"create", common.Hex2Bytes("602063ffffffff6000f000")},
		{"create2", common.Hex2Bytes("6000602063ffffffff6000f500")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newCreateShortfallEVM(t, spawnBoundaryCallCodeWithGas(STATICCALL, innerAddr, 0xffff), map[common.Address][]byte{
				innerAddr: tt.innerCode,
			})

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != nil {
				t.Fatalf("Call returned error: %v", err)
			}
			if got := meter.TxZkGasUsed(); got != 0 {
				t.Fatalf("TxZkGasUsed = %d, want 0 for a static-context dynamic-gas shortfall", got)
			}
		})
	}
}

func TestUnzenZkGas_DynamicWriteProtectionChargesRevmStaticGas(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	targetAddr := common.HexToAddress("0x3000000000000000000000000000000000000000")

	callWithValue := []byte{
		byte(PUSH1), 0x00, // retSize
		byte(PUSH1), 0x00, // retOffset
		byte(PUSH1), 0x00, // inSize
		byte(PUSH1), 0x00, // inOffset
		byte(PUSH1), 0x01, // value
		byte(PUSH20),
	}
	callWithValue = append(callWithValue, targetAddr.Bytes()...)
	callWithValue = append(callWithValue, byte(PUSH2), 0xff, 0xff, byte(CALL), byte(STOP))

	selfDestruct := []byte{byte(PUSH20)}
	selfDestruct = append(selfDestruct, targetAddr.Bytes()...)
	selfDestruct = append(selfDestruct, byte(SELFDESTRUCT), byte(STOP))

	for _, tt := range []struct {
		name      string
		opcode    OpCode
		innerCode []byte
		want      uint64
	}{
		{"call value transfer", CALL, callWithValue, zkGasRevmStaticGas[CALL]},
		{"selfdestruct", SELFDESTRUCT, selfDestruct, zkGasRevmStaticGas[SELFDESTRUCT]},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newSpawnBoundaryEVM(t, spawnBoundaryCallCodeWithGas(STATICCALL, innerAddr, 0xffff), map[common.Address][]byte{
				innerAddr: tt.innerCode,
			}, tt.opcode, 200_000)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != nil {
				t.Fatalf("Call returned error: %v", err)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_Create2SaltUnderflowMirrorsReferenceChargeOrder(t *testing.T) {
	for _, tt := range []struct {
		name    string
		code    []byte
		callGas uint64
		want    uint64
	}{
		{
			// REVM pops value/offset/length, charges the initcode word cost
			// (2) and memory expansion (3), and only then underflows popping
			// the salt with gas preserved.
			name:    "three operands nonzero length charges initcode and memory",
			code:    common.Hex2Bytes("602060006000f500"),
			callGas: 20_000,
			want:    5,
		},
		{
			// Zero length skips the initcode and memory charges entirely, so
			// the salt-pop underflow surfaces with nothing charged.
			name:    "three operands zero length charges nothing",
			code:    common.Hex2Bytes("600060006000f500"),
			callGas: 20_000,
			want:    0,
		},
		{
			// With fewer than three operands REVM underflows on its first
			// pop, before any charge, matching the static-gas rule.
			name:    "two operands charge nothing",
			code:    common.Hex2Bytes("60006000f500"),
			callGas: 20_000,
			want:    0,
		},
		{
			// The initcode word cost itself cannot be paid: REVM spends all
			// remaining gas before reaching the salt pop.
			name:    "unaffordable initcode cost spends all",
			code:    common.Hex2Bytes("61c00060006000f500"),
			callGas: 2_000,
			want:    1_991,
		},
		{
			// Oversized initcode halts before any charge.
			name:    "oversized initcode charges nothing",
			code:    common.Hex2Bytes("61c00160006000f500"),
			callGas: 20_000,
			want:    0,
		},
		{
			// Length operand beyond 64 bits halts before any charge.
			name:    "length overflow charges nothing",
			code:    common.Hex2Bytes("7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff60006000f500"),
			callGas: 100_000,
			want:    0,
		},
		{
			// Offset operand beyond 64 bits halts after the initcode charge.
			name:    "offset overflow charges initcode cost",
			code:    common.Hex2Bytes("60207fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff6000f500"),
			callGas: 100_000,
			want:    2,
		},
		{
			// Memory expansion is unaffordable: REVM halts preserving the
			// post-initcode gas before reaching the salt pop.
			name:    "unaffordable memory expansion charges initcode cost",
			code:    common.Hex2Bytes("602063ffffffff6000f500"),
			callGas: 20_000,
			want:    2,
		},
		{
			// Memory expansion cost overflows go-ethereum's cap: same
			// preserved halt after the initcode charge.
			name:    "memory cost overflow charges initcode cost",
			code:    common.Hex2Bytes("6020650100000000006000f500"),
			callGas: 100_000,
			want:    2,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newCreateShortfallEVM(t, tt.code, nil)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(tt.callGas, 0), new(uint256.Int))
			if v := (*ErrStackUnderflow)(nil); !errors.As(err, &v) {
				t.Fatalf("Call err = %v, want stack underflow", err)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_Create2SaltUnderflowInStaticContextChargesNothing(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	innerCode := common.Hex2Bytes("602060006000f500")
	meter, evm := newCreateShortfallEVM(t, spawnBoundaryCallCode(STATICCALL, innerAddr), map[common.Address][]byte{
		innerAddr: innerCode,
	})

	_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err != nil {
		t.Fatalf("Call returned error: %v", err)
	}
	if got := meter.TxZkGasUsed(); got != 0 {
		t.Fatalf("TxZkGasUsed = %d, want 0 for a static-context CREATE2 salt underflow", got)
	}
}

func TestUnzenZkGas_LogShortfallMirrorsReferenceChargeOrder(t *testing.T) {
	for _, tt := range []struct {
		name    string
		op      OpCode
		code    []byte
		callGas uint64
		wantErr error
		want    uint64
	}{
		{
			// Length operand beyond 64 bits halts the reference before its
			// topic+data charge, preserving gas: only the 375 static counts.
			name:    "log0 length overflow charges static gas",
			op:      LOG0,
			code:    common.Hex2Bytes("7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff6000a000"),
			callGas: 100_000,
			wantErr: ErrGasUintOverflow,
			want:    375,
		},
		{
			// Offset operand beyond 64 bits halts after the topic+data charge
			// (8*0x20 = 256), preserving gas.
			name:    "log0 offset overflow charges static and data gas",
			op:      LOG0,
			code:    common.Hex2Bytes("60207fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffa000"),
			callGas: 100_000,
			wantErr: ErrGasUintOverflow,
			want:    631,
		},
		{
			// Same as above with one topic: 375 static + 375 topic + 256 data.
			name:    "log1 offset overflow includes topic gas",
			op:      LOG1,
			code:    common.Hex2Bytes("600060207fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffa100"),
			callGas: 100_000,
			wantErr: ErrGasUintOverflow,
			want:    1006,
		},
		{
			// Memory size beyond go-ethereum's cost cap errors in the dynamic
			// gas function; the reference charges topic+data, then halts
			// preserving on the memory expansion.
			name:    "log0 memory cost cap charges static and data gas",
			op:      LOG0,
			code:    common.Hex2Bytes("602065020000000000a000"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    631,
		},
		{
			// A data cost beyond 64 bits saturates in the reference and the
			// failed charge spends all remaining gas.
			name:    "log0 saturating data cost spends all",
			op:      LOG0,
			code:    common.Hex2Bytes("6740000000000000006000a000"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    99_994,
		},
		{
			// Affordable topic+data but unaffordable memory expansion: the
			// pre-existing reconstruction path, kept as a regression.
			name:    "log0 unaffordable memory charges static and data gas",
			op:      LOG0,
			code:    common.Hex2Bytes("602063ffffffffa000"),
			callGas: 20_000,
			wantErr: ErrOutOfGas,
			want:    631,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, tt.code, nil, tt.op)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(tt.callGas, 0), new(uint256.Int))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Call err = %v, want %v", err, tt.wantErr)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_LogInStaticContextChargesStaticGas(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	for _, tt := range []struct {
		name      string
		op        OpCode
		innerCode []byte
	}{
		// The reference halts every static-context LOG on its write-protection
		// check before any in-body charge, so only the 375 table static (paid
		// before the instruction body) is visible, regardless of which
		// go-ethereum guard catches the failure first.
		{
			name:      "unaffordable memory",
			op:        LOG0,
			innerCode: common.Hex2Bytes("61100063ffffffffa000"),
		},
		{
			name:      "unaffordable memory with topics",
			op:        LOG2,
			innerCode: common.Hex2Bytes("6000600061100063ffffffffa200"),
		},
		{
			name:      "length overflow",
			op:        LOG0,
			innerCode: common.Hex2Bytes("7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff6000a000"),
		},
		{
			name:      "memory cost cap",
			op:        LOG0,
			innerCode: common.Hex2Bytes("602065020000000000a000"),
		},
		{
			name:      "affordable write protection",
			op:        LOG0,
			innerCode: common.Hex2Bytes("60206000a000"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, spawnBoundaryCallCodeWithGas(STATICCALL, innerAddr, 0xffff), map[common.Address][]byte{
				innerAddr: tt.innerCode,
			}, tt.op)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != nil {
				t.Fatalf("Call returned error: %v", err)
			}
			if got, want := meter.TxZkGasUsed(), zkGasRevmStaticGas[tt.op]; got != want {
				t.Fatalf("TxZkGasUsed = %d, want %d for a static-context %v", got, want, tt.op)
			}
		})
	}
}

func TestUnzenZkGas_TstoreInStaticContextChargesStaticGas(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	innerCode := common.Hex2Bytes("600060005d00")
	meter, evm := newOpcodeMirrorEVM(t, spawnBoundaryCallCodeWithGas(STATICCALL, innerAddr, 0xffff), map[common.Address][]byte{
		innerAddr: innerCode,
	}, TSTORE)

	_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err != nil {
		t.Fatalf("Call returned error: %v", err)
	}
	if got, want := meter.TxZkGasUsed(), zkGasRevmStaticGas[TSTORE]; got != want {
		t.Fatalf("TxZkGasUsed = %d, want %d for a static-context TSTORE", got, want)
	}
}

func TestUnzenZkGas_SstoreSentryChargesNothing(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	innerCode := common.Hex2Bytes("600160005500")
	for _, tt := range []struct {
		name  string
		outer []byte
	}{
		// Reentrancy sentry: the child frame holds exactly 2300 gas at the
		// SSTORE, tripping the EIP-2200 sentry in the dynamic gas function.
		// The reference halts gas-preserving after its zero table static.
		{"sentry", spawnBoundaryCallCodeWithGas(CALL, innerAddr, 2306)},
		// Static context: the dynamic gas function fails with write
		// protection, which meters the zero table static.
		{"static context", spawnBoundaryCallCodeWithGas(STATICCALL, innerAddr, 0xffff)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, tt.outer, map[common.Address][]byte{
				innerAddr: innerCode,
			}, SSTORE)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != nil {
				t.Fatalf("Call returned error: %v", err)
			}
			if got := meter.TxZkGasUsed(); got != 0 {
				t.Fatalf("TxZkGasUsed = %d, want 0 for an SSTORE %s failure", got, tt.name)
			}
		})
	}
}

func TestUnzenZkGas_MemoryCapOverflowMirrorsReferenceChargeOrder(t *testing.T) {
	// Memory sizes beyond go-ethereum's memoryGasCost cap (0x1FFFFFFFE0) error
	// in the dynamic gas functions, where the reference has no cap: it charges
	// the table static in step(), any in-body word cost next (spending all
	// remaining gas when unpayable), and halts gas-preserving on the memory
	// expansion it can never afford.
	for _, tt := range []struct {
		name    string
		op      OpCode
		code    []byte
		callGas uint64
		wantErr error
		want    uint64
	}{
		{
			// Copy word cost for 2^41 bytes is unpayable: spends all.
			name:    "keccak256 unpayable word cost spends all",
			op:      KECCAK256,
			code:    common.Hex2Bytes("6502000000000060002000"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    99_994,
		},
		{
			// Word cost for 0x20 bytes is paid, memory expansion is not.
			name:    "keccak256 capped memory charges static and word gas",
			op:      KECCAK256,
			code:    common.Hex2Bytes("6020650200000000002000"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    36,
		},
		{
			name:    "calldatacopy capped memory charges static and copy gas",
			op:      CALLDATACOPY,
			code:    common.Hex2Bytes("60206000650200000000003700"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    6,
		},
		{
			name:    "codecopy capped memory charges static and copy gas",
			op:      CODECOPY,
			code:    common.Hex2Bytes("60206000650200000000003900"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    6,
		},
		{
			name:    "extcodecopy capped memory charges static and copy gas",
			op:      EXTCODECOPY,
			code:    append(append(common.Hex2Bytes("6020600065020000000000"), append([]byte{byte(PUSH20)}, make([]byte, 20)...)...), 0x3c, 0x00),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    103,
		},
		{
			name:    "mcopy capped memory charges static and copy gas",
			op:      MCOPY,
			code:    common.Hex2Bytes("60206000650200000000005e00"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    6,
		},
		{
			name:    "mload capped memory charges static gas",
			op:      MLOAD,
			code:    common.Hex2Bytes("650200000000005100"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    3,
		},
		{
			name:    "mstore capped memory charges static gas",
			op:      MSTORE,
			code:    common.Hex2Bytes("6000650200000000005200"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    3,
		},
		{
			name:    "mstore8 capped memory charges static gas",
			op:      MSTORE8,
			code:    common.Hex2Bytes("6000650200000000005300"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    3,
		},
		{
			// RETURN's table static is zero, so the aligned charge is zero.
			name:    "return capped memory charges nothing",
			op:      RETURN,
			code:    common.Hex2Bytes("602065020000000000f3"),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    0,
		},
		{
			name:    "call capped output memory charges static gas",
			op:      CALL,
			code:    append(append(common.Hex2Bytes("60206502000000000060006000600073"), make([]byte, 20)...), 0x61, 0xff, 0xff, 0xf1, 0x00),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    100,
		},
		{
			name:    "delegatecall capped output memory charges static gas",
			op:      DELEGATECALL,
			code:    append(append(common.Hex2Bytes("6020650200000000006000600073"), make([]byte, 20)...), 0x61, 0xff, 0xff, 0xf4, 0x00),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    100,
		},
		{
			// The reference resizes and charges the input range before the
			// output range, so a capped output preserves the input expansion.
			name:    "call capped output after input expansion charges input memory",
			op:      CALL,
			code:    append(append(common.Hex2Bytes("60206502000000000060206000600073"), make([]byte, 20)...), 0x61, 0xff, 0xff, 0xf1, 0x00),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    103,
		},
		{
			name:    "call capped output after two-word input expansion",
			op:      CALL,
			code:    append(append(common.Hex2Bytes("60206502000000000060406000600073"), make([]byte, 20)...), 0x61, 0xff, 0xff, 0xf1, 0x00),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    106,
		},
		{
			name:    "delegatecall capped output after input expansion charges input memory",
			op:      DELEGATECALL,
			code:    append(append(common.Hex2Bytes("6020650200000000006020600073"), make([]byte, 20)...), 0x61, 0xff, 0xff, 0xf4, 0x00),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    103,
		},
		{
			// A capped input range fails before anything beyond the static
			// was charged.
			name:    "call capped input memory charges static gas",
			op:      CALL,
			code:    append(append(common.Hex2Bytes("60006000602065020000000000600073"), make([]byte, 20)...), 0x61, 0xff, 0xff, 0xf1, 0x00),
			callGas: 100_000,
			wantErr: ErrOutOfGas,
			want:    100,
		},
		{
			// go-ethereum charges the cold account access before sizing
			// memory, while the reference sizes memory first, so a capped
			// range still halts gas-preserving when the access is unpayable.
			name:    "cold call capped output with unpayable access charges static gas",
			op:      CALL,
			code:    append(append(common.Hex2Bytes("60206502000000000060006000600073"), common.HexToAddress("0x2000000000000000000000000000000000000000").Bytes()...), 0x61, 0xff, 0xff, 0xf1, 0x00),
			callGas: 2_000,
			wantErr: ErrOutOfGas,
			want:    100,
		},
		{
			name:    "cold staticcall capped input with unpayable access charges static gas",
			op:      STATICCALL,
			code:    append(append(common.Hex2Bytes("6000600060206502000000000073"), common.HexToAddress("0x2000000000000000000000000000000000000000").Bytes()...), 0x61, 0xff, 0xff, 0xfa, 0x00),
			callGas: 2_000,
			wantErr: ErrOutOfGas,
			want:    100,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, tt.code, nil, tt.op)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(tt.callGas, 0), new(uint256.Int))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Call err = %v, want %v", err, tt.wantErr)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_CopyFamilyOperandOverflowChargesInBodyGas(t *testing.T) {
	// A memory offset operand beyond 64 bits halts the reference only after
	// its in-body word cost was charged, while the length operand halts before
	// it. go-ethereum catches both in the same up-front memory-size check.
	pushMax := "7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	for _, tt := range []struct {
		name string
		op   OpCode
		code []byte
		want uint64
	}{
		{
			name: "keccak256 offset overflow charges static and word gas",
			op:   KECCAK256,
			code: common.Hex2Bytes("6020" + pushMax[0:66] + "2000"),
			want: 36,
		},
		{
			name: "keccak256 length overflow charges static gas",
			op:   KECCAK256,
			code: common.Hex2Bytes(pushMax[0:66] + "60002000"),
			want: 30,
		},
		{
			name: "calldatacopy offset overflow charges static and copy gas",
			op:   CALLDATACOPY,
			code: common.Hex2Bytes("60206000" + pushMax[0:66] + "3700"),
			want: 6,
		},
		{
			name: "extcodecopy offset overflow charges static and copy gas",
			op:   EXTCODECOPY,
			code: append(append(common.Hex2Bytes("60206000"+pushMax[0:66]), append([]byte{byte(PUSH20)}, make([]byte, 20)...)...), 0x3c, 0x00),
			want: 103,
		},
		{
			name: "extcodecopy length overflow charges static gas",
			op:   EXTCODECOPY,
			code: append(append(common.Hex2Bytes(pushMax[0:66]+"60006000"), append([]byte{byte(PUSH20)}, make([]byte, 20)...)...), 0x3c, 0x00),
			want: 100,
		},
		{
			name: "mcopy source overflow charges static and copy gas",
			op:   MCOPY,
			code: common.Hex2Bytes("6020" + pushMax[0:66] + "60005e00"),
			want: 6,
		},
		{
			name: "mload offset overflow charges static gas",
			op:   MLOAD,
			code: common.Hex2Bytes(pushMax[0:66] + "5100"),
			want: 3,
		},
		{
			// Output-offset operand beyond 64 bits halts the reference after
			// the input range was resized and charged.
			name: "call output offset overflow after input expansion",
			op:   CALL,
			code: append(append(common.Hex2Bytes("6020"+pushMax[0:66]+"60206000600073"), make([]byte, 20)...), 0x61, 0xff, 0xff, 0xf1, 0x00),
			want: 103,
		},
		{
			name: "call input offset overflow charges static gas",
			op:   CALL,
			code: append(append(common.Hex2Bytes("600060006020"+pushMax[0:66]+"600073"), make([]byte, 20)...), 0x61, 0xff, 0xff, 0xf1, 0x00),
			want: 100,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, tt.code, nil, tt.op)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(100_000, 0), new(uint256.Int))
			if !errors.Is(err, ErrGasUintOverflow) {
				t.Fatalf("Call err = %v, want %v", err, ErrGasUintOverflow)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_ReturnDataCopyBoundsMirrorReferenceChargeOrder(t *testing.T) {
	// The reference validates the return-data source range before charging its
	// copy cost, so an out-of-bounds copy shows only the 3 table static —
	// go-ethereum validates in execution, after charging copy and memory gas.
	for _, tt := range []struct {
		name    string
		code    []byte
		callGas uint64
		wantErr error
	}{
		{
			// All charges affordable; the bounds check fails in execution.
			name:    "affordable out-of-bounds copy",
			code:    common.Hex2Bytes("6020600060003e00"),
			callGas: 100_000,
			wantErr: ErrReturnDataOutOfBounds,
		},
		{
			// Dynamic gas unaffordable, and the source range is also
			// out of bounds: the reference bounds check fires first.
			name:    "unaffordable out-of-bounds copy",
			code:    common.Hex2Bytes("611000600063ffffffff3e00"),
			callGas: 20_000,
			wantErr: ErrOutOfGas,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, tt.code, nil, RETURNDATACOPY)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(tt.callGas, 0), new(uint256.Int))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Call err = %v, want %v", err, tt.wantErr)
			}
			if got := meter.TxZkGasUsed(); got != 3 {
				t.Fatalf("TxZkGasUsed = %d, want 3", got)
			}
		})
	}
}

func TestUnzenZkGas_MemoryShortfallAlignedWindowsRegression(t *testing.T) {
	// Already-aligned windows pinned against accidental drift.
	for _, tt := range []struct {
		name    string
		op      OpCode
		code    []byte
		callGas uint64
		want    uint64
	}{
		{
			// Unaffordable-memory reconstruction: static + word cost.
			name:    "keccak256 unaffordable memory",
			op:      KECCAK256,
			code:    common.Hex2Bytes("602063ffffffff2000"),
			callGas: 20_000,
			want:    36,
		},
		{
			// EXTCODECOPY fronted warm cost matches the reference static.
			name:    "extcodecopy unaffordable memory",
			op:      EXTCODECOPY,
			code:    append(append(common.Hex2Bytes("6020600063ffffffff"), append([]byte{byte(PUSH20)}, make([]byte, 20)...)...), 0x3c, 0x00),
			callGas: 20_000,
			want:    103,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, tt.code, nil, tt.op)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(tt.callGas, 0), new(uint256.Int))
			if !errors.Is(err, ErrOutOfGas) {
				t.Fatalf("Call err = %v, want %v", err, ErrOutOfGas)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_StaticCallValueHaltsBeforeMemoryCharges(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	pushMax := "7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	target := append([]byte{byte(PUSH20)}, make([]byte, 20)...)
	tail := []byte{0x61, 0xff, 0xff}
	for _, tt := range []struct {
		name      string
		op        OpCode
		innerCode []byte
		want      uint64
	}{
		{
			// A value-bearing CALL in a static frame halts the reference
			// right after its three leading pops, before the memory ranges
			// are resized, so the input expansion must not be metered.
			name:      "call with value halts at static gas",
			op:        CALL,
			innerCode: append(append(append(common.Hex2Bytes("6020"+pushMax+"602060006001"), target...), tail...), 0xf1, 0x00),
			want:      100,
		},
		{
			// Without value the reference proceeds into the memory ranges
			// and charges the input expansion before the output halt.
			name:      "call without value charges input memory",
			op:        CALL,
			innerCode: append(append(append(common.Hex2Bytes("6020"+pushMax+"602060006000"), target...), tail...), 0xf1, 0x00),
			want:      103,
		},
		{
			// CALLCODE may carry value in a static frame, so the reference
			// also proceeds into the memory ranges.
			name:      "callcode with value charges input memory",
			op:        CALLCODE,
			innerCode: append(append(append(common.Hex2Bytes("6020"+pushMax+"602060006001"), target...), tail...), 0xf2, 0x00),
			want:      103,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, spawnBoundaryCallCodeWithGas(STATICCALL, innerAddr, 0xffff), map[common.Address][]byte{
				innerAddr: tt.innerCode,
			}, tt.op)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != nil {
				t.Fatalf("Call returned error: %v", err)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_LogTopicUnderflowMirrorsReferenceChargeOrder(t *testing.T) {
	// REVM's LOG pops offset and length, charges the topic+data cost, resizes
	// memory, and only then pops the topics — so a stack with the two memory
	// operands but missing topics underflows with those charges collected and
	// gas preserved. go-ethereum's up-front stack check fires before any of
	// that and metered only the 375 table static.
	for _, tt := range []struct {
		name string
		op   OpCode
		code []byte
		want uint64
	}{
		{
			name: "log1 missing topic charges static and topic gas",
			op:   LOG1,
			code: common.Hex2Bytes("60006000a100"),
			want: 750,
		},
		{
			name: "log2 one topic short charges static and topic gas",
			op:   LOG2,
			code: common.Hex2Bytes("600060006000a200"),
			want: 1_125,
		},
		{
			name: "log4 missing topics charge static and topic gas",
			op:   LOG4,
			code: common.Hex2Bytes("60006000a400"),
			want: 1_875,
		},
		{
			// Nonzero length also collects the data and memory charges
			// before the topic pop underflows.
			name: "log1 missing topic with data charges memory too",
			op:   LOG1,
			code: common.Hex2Bytes("60206000a100"),
			want: 1_009,
		},
		{
			// With fewer than the two memory operands REVM underflows on its
			// first pop, before any in-body charge.
			name: "log1 single operand charges static gas",
			op:   LOG1,
			code: common.Hex2Bytes("6000a100"),
			want: 375,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, tt.code, nil, tt.op)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(100_000, 0), new(uint256.Int))
			if v := (*ErrStackUnderflow)(nil); !errors.As(err, &v) {
				t.Fatalf("Call err = %v, want stack underflow", err)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestUnzenZkGas_LogTopicUnderflowInStaticContextChargesStaticGas(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	meter, evm := newOpcodeMirrorEVM(t, spawnBoundaryCallCodeWithGas(STATICCALL, innerAddr, 0xffff), map[common.Address][]byte{
		innerAddr: common.Hex2Bytes("60006000a100"),
	}, LOG1)

	_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err != nil {
		t.Fatalf("Call returned error: %v", err)
	}
	if got := meter.TxZkGasUsed(); got != 375 {
		t.Fatalf("TxZkGasUsed = %d, want 375 for a static-context LOG1 topic underflow", got)
	}
}

// TestUnzenZkGas_DynamicShortfallSpendsAllMirrorsReference pins the spend-all
// reconstruction for dynamic-gas shortfalls outside the specially mirrored
// families. The reference charges these trailing in-body costs (exponent
// bytes, cold-access surcharges) with spend-all semantics after its table
// static gas, which equals go-ethereum's full remaining frame gas at the step.
func TestUnzenZkGas_DynamicShortfallSpendsAllMirrorsReference(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	coldAddr := common.HexToAddress("0x00000000000000000000000000000000deadbeef")

	// PUSH32 all-ones exponent, PUSH1 2 base: the 32-byte exponent cost (1600)
	// exceeds the child's remaining gas after the pushes.
	expInner := []byte{byte(PUSH32)}
	for range 32 {
		expInner = append(expInner, 0xff)
	}
	expInner = append(expInner, byte(PUSH1), 0x02, byte(EXP), byte(STOP))

	for _, tt := range []struct {
		name     string
		op       OpCode
		inner    []byte
		childGas uint16
		want     uint64
	}{
		{
			name:     "exp exponent bytes unaffordable",
			op:       EXP,
			inner:    expInner,
			childGas: 100,
			want:     94, // remaining gas at the EXP step, spent in full
		},
		{
			name:     "cold sload unaffordable",
			op:       SLOAD,
			inner:    []byte{byte(PUSH1), 0x00, byte(SLOAD), byte(STOP)},
			childGas: 150,
			want:     147, // remaining gas at the SLOAD step, spent in full
		},
		{
			name:     "cold balance unaffordable",
			op:       BALANCE,
			inner:    append(append([]byte{byte(PUSH20)}, coldAddr.Bytes()...), byte(BALANCE), byte(STOP)),
			childGas: 150,
			want:     147, // remaining gas at the BALANCE step, spent in full
		},
		{
			name:     "cold extcodesize unaffordable",
			op:       EXTCODESIZE,
			inner:    append(append([]byte{byte(PUSH20)}, coldAddr.Bytes()...), byte(EXTCODESIZE), byte(STOP)),
			childGas: 150,
			want:     147, // remaining gas at the EXTCODESIZE step, spent in full
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newOpcodeMirrorEVM(t, spawnBoundaryCallCodeWithGas(CALL, innerAddr, tt.childGas), map[common.Address][]byte{
				innerAddr: tt.inner,
			}, tt.op)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
			if err != nil {
				t.Fatalf("Call returned error: %v", err)
			}
			if got := meter.TxZkGasUsed(); got != tt.want {
				t.Fatalf("TxZkGasUsed = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestUnzenZkGas_CreateOversizedInitcodeChargesNothingOnDynamicRoute pins the
// EIP-3860 size-limit failure on the dynamic-gas route (the 32000 base cost is
// affordable, so the shortfall surfaces from the dynamic gas function): the
// reference halts gas-preserving before any in-body charge and CREATE-family
// table static gas is zero, so nothing may be metered.
func TestUnzenZkGas_CreateOversizedInitcodeChargesNothingOnDynamicRoute(t *testing.T) {
	for _, tt := range []struct {
		name string
		code []byte
	}{
		{"create", common.Hex2Bytes("61c00160006000f000")},
		{"create2", common.Hex2Bytes("600061c00160006000f500")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			meter, evm := newCreateShortfallEVM(t, tt.code, nil)

			_, _, err := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(100_000, 0), new(uint256.Int))
			if !errors.Is(err, ErrOutOfGas) {
				t.Fatalf("Call err = %v, want %v", err, ErrOutOfGas)
			}
			if got := meter.TxZkGasUsed(); got != 0 {
				t.Fatalf("TxZkGasUsed = %d, want 0 for an oversized-initcode dynamic failure", got)
			}
		})
	}
}

// TestUnzenZkGas_TracerDoesNotChangeZkGas pins that attaching a tracer leaves
// the zk gas unchanged: each case runs the same code once without and once
// with an opcode tracer, and both runs must commit the same non-zero block zk
// gas. An interpreter may take a different dispatch path when no tracer is
// attached; zk gas must be metered on both.
func TestUnzenZkGas_TracerDoesNotChangeZkGas(t *testing.T) {
	innerAddr := common.HexToAddress("0x2000000000000000000000000000000000000000")
	sstoreCode := common.Hex2Bytes("600160005500") // PUSH1 1 PUSH1 0 SSTORE STOP
	noopTracer := func() *tracing.Hooks {
		return &tracing.Hooks{OnOpcode: func(uint64, byte, uint64, uint64, tracing.OpContext, []byte, int, error) {}}
	}

	for _, tt := range []struct {
		name    string
		code    []byte
		extra   map[common.Address][]byte
		wantErr error // of the outer frame; inner-frame failures are swallowed
	}{
		// PUSH1 1 PUSH1 2 ADD POP STOP.
		{"arith", common.Hex2Bytes("60016002015000"), nil, nil},
		// SSTORE in a STATICCALL frame: write protection.
		{"sstore-static", spawnBoundaryCallCodeWithGas(STATICCALL, innerAddr, 0xffff), map[common.Address][]byte{innerAddr: sstoreCode}, nil},
		// The child frame holds 2300 gas at the SSTORE: the EIP-2200 sentry.
		{"sstore-sentry", spawnBoundaryCallCodeWithGas(CALL, innerAddr, 2306), map[common.Address][]byte{innerAddr: sstoreCode}, nil},
		// PUSH1 0x21 PUSH8 2^64-1 MSTORE STOP: the memory size overflows.
		{"mstore-overflow", common.Hex2Bytes("602167ffffffffffffffff5200"), nil, ErrGasUintOverflow},
		{"precompile-twice", zkGasSha256CallCode(2), nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plain, plainErr := runZkGasTracerCase(t, &UnzenZkGasSchedule, tt.code, tt.extra, nil)
			traced, tracedErr := runZkGasTracerCase(t, &UnzenZkGasSchedule, tt.code, tt.extra, noopTracer())
			if !errors.Is(plainErr, tt.wantErr) || !errors.Is(tracedErr, tt.wantErr) {
				t.Fatalf("call error without tracer = %v, with tracer = %v, want %v", plainErr, tracedErr, tt.wantErr)
			}
			if plain == 0 {
				t.Fatal("no zk gas metered: the case exercises nothing")
			}
			if plain != traced {
				t.Fatalf("block zk gas without tracer = %d, with tracer = %d", plain, traced)
			}
		})
	}

	// A repeated precompile call, which a result cache could serve, is
	// charged exactly like the first one. The schedule meters only sha256,
	// so the totals are the precompile charges alone.
	t.Run("precompile-twice-charges-each-call", func(t *testing.T) {
		sha256Addr := common.BytesToAddress([]byte{0x02})
		sha256Only := &ZkGasSchedule{
			BlockLimit:            BlockZkGasLimit,
			PrecompileMultipliers: map[common.Address]uint16{sha256Addr: UnzenZkGasSchedule.PrecompileMultiplier(sha256Addr)},
		}
		for _, tracer := range []*tracing.Hooks{nil, noopTracer()} {
			once, err := runZkGasTracerCase(t, sha256Only, zkGasSha256CallCode(1), nil, tracer)
			if err != nil {
				t.Fatalf("single sha256 call: %v", err)
			}
			twice, err := runZkGasTracerCase(t, sha256Only, zkGasSha256CallCode(2), nil, tracer)
			if err != nil {
				t.Fatalf("repeated sha256 call: %v", err)
			}
			if once == 0 || twice != 2*once {
				t.Fatalf("sha256 zk gas: twice = %d, want 2 x %d (tracer attached: %v)", twice, once, tracer != nil)
			}
		}
	})
}

// zkGasSha256CallCode stores the word 1 at memory 0 and STATICCALLs sha256 on
// it n times, writing the digest to memory 0x20, then stops.
func zkGasSha256CallCode(n int) []byte {
	code := common.Hex2Bytes("6001600052") // PUSH1 1 PUSH1 0 MSTORE
	for range n {
		// PUSH1 0x20 (retSize) PUSH1 0x20 (retOffset) PUSH1 0x20 (argsSize)
		// PUSH1 0 (argsOffset) PUSH1 2 (sha256) PUSH2 0xffff (gas) STATICCALL POP
		code = append(code, common.Hex2Bytes("6020602060206000600261fffffa50")...)
	}
	return append(code, byte(STOP))
}

// runZkGasTracerCase executes code at spawnBoundaryOuterAddr on a Taiko Unzen
// chain with a fresh meter on schedule, under tracer when it is not nil,
// commits the frame's zk gas as the block executor does after a transaction,
// and returns the block total and the call error.
func runZkGasTracerCase(t *testing.T, schedule *ZkGasSchedule, code []byte, extra map[common.Address][]byte, tracer *tracing.Hooks) (uint64, error) {
	t.Helper()

	config := newTaikoUnzenTestConfig()
	rules := config.Rules(big.NewInt(1), true, 1)
	statedb, _ := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	statedb.CreateAccount(spawnBoundaryOuterAddr)
	statedb.SetCode(spawnBoundaryOuterAddr, code, tracing.CodeChangeUnspecified)
	for addr, contractCode := range extra {
		statedb.CreateAccount(addr)
		statedb.SetCode(addr, contractCode, tracing.CodeChangeUnspecified)
	}
	statedb.Finalise(params.Rules{IsEIP158: true})

	meter := NewZkGasMeter(schedule)
	evm := NewEVM(BlockContext{
		CanTransfer: func(StateDB, common.Address, *uint256.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *uint256.Int, *params.Rules) {},
		BlockNumber: big.NewInt(1),
		Time:        1,
		Random:      &common.Hash{},
	}, statedb, config, Config{ZkGasMeter: meter, Tracer: tracer})
	statedb.Prepare(rules, common.Address{}, common.Address{}, &spawnBoundaryOuterAddr, ActivePrecompiles(rules), nil)

	_, _, callErr := evm.Call(common.Address{}, spawnBoundaryOuterAddr, nil, NewGasBudget(200_000, 0), new(uint256.Int))
	if err := meter.CommitTransaction(); err != nil {
		t.Fatalf("CommitTransaction: %v", err)
	}
	return meter.BlockZkGasUsed(), callErr
}
