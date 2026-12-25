package miner

import (
	"testing"

	"github.com/ethereum/go-ethereum/beacon/engine"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// TestEtnaPayloadID pins the id of an Etna payload to one the reference client gave
// for the same payload attributes.
func TestEtnaPayloadID(t *testing.T) {
	var (
		root     = common.HexToHash("0x3535353535353535353535353535353535353535353535353535353535353535")
		slot     = uint64(5)
		gasLimit = uint64(30_000_000)
		txList   = common.FromHex("0xf86c02f86983028c59030184773594008252089400000000000000000000000000000000000000aa0180c080a0765d3178d85b7382d1ea6bd0b3bbacaf1596f709aff0b2fcfaa8b3c2225b896ca044f39d0f8eb9e8bea524dfc7ee7eaf1feaea3f6beca2e16a68001911eb2ee3a5")
		listHash = crypto.Keccak256Hash(txList)
	)
	args := BuildPayloadArgs{
		Parent:         common.HexToHash("0xf9a2e75d3d182d24359cbe2fa3af520b745bc83f34db819211a43684d4402661"),
		Timestamp:      20,
		FeeRecipient:   common.HexToAddress("0x42"),
		Random:         common.HexToHash("0x4242"),
		Withdrawals:    types.Withdrawals{},
		BeaconRoot:     &root,
		SlotNum:        &slot,
		TargetGasLimit: &gasLimit,
		Version:        engine.PayloadV2,
		TxListHash:     &listHash,
		Extra:          common.FromHex("0x6400000000000900000000004d00000000000000000000000000000005"),
	}
	if have, want := args.Id(), (engine.PayloadID{0x02, 0x90, 0x5c, 0xfd, 0x64, 0xed, 0xd7, 0x44}); have != want {
		t.Errorf("payload id = %v, want %v", have, want)
	}
}
