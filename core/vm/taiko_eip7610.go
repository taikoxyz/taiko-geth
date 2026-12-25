package vm

import (
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// taikoStorageCollision reports whether a CREATE onto addr must fail with
// ErrContractAddressCollision because the account already has non-empty
// storage. Taiko chains keep this EIP-7610 storage rule, which upstream
// dropped, for the blocks before Etna; everyone else never reads the storage root
// here.
func taikoStorageCollision(evm *EVM, addr common.Address) bool {
	if !evm.chainConfig.Taiko || evm.chainConfig.IsEtna(evm.Context.Time) {
		return false
	}
	root := evm.StateDB.GetStorageRoot(addr)
	return root != (common.Hash{}) && root != types.EmptyRootHash
}
