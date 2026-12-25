package core

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

// ValidateEtnaExecution rejects an Etna header that lacks what its block needs to
// execute. Header verification covers the same fields on import, but stateless
// execution, simulation and tracing do without it.
func ValidateEtnaExecution(config *params.ChainConfig, header *types.Header) error {
	if !config.IsEtna(header.Time) {
		return nil
	}
	if root := header.ParentBeaconRoot; root == nil || *root == (common.Hash{}) {
		return errors.New("Etna block requires a non-zero parent beacon root")
	}
	if err := params.ValidateEtnaExtraData(header.Extra); err != nil {
		return err
	}
	if _, ok := params.EtnaStakingAddress(config.ChainID); !ok {
		return fmt.Errorf("no EtnaStaking proxy address for chain %v", config.ChainID)
	}
	return nil
}

// checkEtnaAlloc rejects a genesis state on which an Etna block does not execute as
// the reference client does. It covers what only a genesis can contain:
//
//   - An empty account. The first touch removes it, storage included, but the block
//     access list does not show that, and neither does the state derived from it.
//   - Other code than the canonical one at the addresses of the system calls. The
//     two clients do not run it under the same conditions.
func (g *Genesis) checkEtnaAlloc() error {
	if g == nil || g.Config == nil || !g.Config.Taiko || g.Config.EtnaTime == nil {
		return nil
	}
	system := map[common.Address][]byte{
		params.SystemAddress:         nil,
		params.BeaconRootsAddress:    params.BeaconRootsCode,
		params.HistoryStorageAddress: params.HistoryStorageCode,
	}
	for addr, account := range g.Alloc {
		if account.Nonce == 0 && len(account.Code) == 0 && (account.Balance == nil || account.Balance.Sign() == 0) {
			return fmt.Errorf("genesis account %v is empty, Etna can't be scheduled with it", addr)
		}
		if code, ok := system[addr]; ok && len(account.Code) != 0 && !bytes.Equal(account.Code, code) {
			return fmt.Errorf("genesis account %v has unexpected code, Etna can't be scheduled with it", addr)
		}
	}
	return nil
}

// ProcessEtnaBlockStart makes the onBlockStart call to the EtnaStaking proxy that
// every Etna block starts with, after the EIP-4788 and EIP-2935 system calls.
//
// The call is part of the state transition but of no transaction: its gas, logs
// and receipt appear nowhere. A call that reverts or halts leaves no writes and
// the block stays valid; its reads are still part of the block access list.
func ProcessEtnaBlockStart(evm *vm.EVM, blockAccessList *bal.ConstructionBlockAccessList) {
	input, err := params.EtnaBlockStartInput(evm.Context.ExtraData)
	if err != nil {
		// Unreachable past ValidateEtnaExecution.
		log.Error("Skipping the Etna block-start call", "number", evm.Context.BlockNumber, "err", err)
		return
	}
	staking, ok := params.EtnaStakingAddress(evm.ChainConfig().ChainID)
	if !ok {
		log.Error("No EtnaStaking proxy address for the chain", "chainID", evm.ChainConfig().ChainID)
		return
	}
	if tracer := evm.Config.Tracer; tracer != nil {
		onSystemCallStart(tracer, evm.GetVMContext())
		if tracer.OnSystemCallEnd != nil {
			defer tracer.OnSystemCallEnd()
		}
	}
	rules := evm.GetRules()
	evm.SetTxContext(NewEVMTxContext(&Message{
		From:     params.SystemAddress,
		To:       &staking,
		GasPrice: new(uint256.Int),
	}))
	// Unlike the other system calls, this one runs with the warm set of a
	// transaction.
	evm.StateDB.Prepare(rules, params.SystemAddress, evm.Context.Coinbase, &staking, vm.ActivePrecompiles(rules), nil)
	evm.StateDB.SetTxContext(common.Hash{}, 0, 0)

	// State gas has no reservoir here, it is drawn from the same allowance.
	gas := vm.NewGasBudget(params.EtnaBlockStartGas-chargeEtnaDelegation(evm, staking), 0)
	_, left, err := evm.Call(params.SystemAddress, staking, input, gas, common.U2560)
	if err != nil {
		log.Warn("Etna block-start call failed, its state is discarded and the block stays valid",
			"number", evm.Context.BlockNumber, "staking", staking, "gasLeft", left.ExecutionGas, "err", err)
	}
	blockAccessList.Merge(evm.StateDB.Finalise(rules))
}

// chargeEtnaDelegation warms the account that a delegated proxy takes its code from
// and returns what that access costs, which is what a transaction to the proxy pays.
func chargeEtnaDelegation(evm *vm.EVM, staking common.Address) uint64 {
	target, delegated := types.ParseDelegationForFork(evm.StateDB.GetCode(staking), evm.GetRules().IsBogota)
	if !delegated {
		return 0
	}
	if evm.StateDB.AddressInAccessList(target) {
		return params.WarmAccountAccessAmsterdam
	}
	evm.StateDB.AddAddressToAccessList(target)
	return params.ColdAccountAccessAmsterdam
}
