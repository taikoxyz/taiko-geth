package taiko

import (
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/misc"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
)

// TestVerifyEtnaHeader breaks one field of a valid Etna header at a time. Header
// sync relies on these checks alone, it has no Engine API in front of it.
func TestVerifyEtnaHeader(t *testing.T) {
	var (
		etna   = uint64(50)
		config = unzenChainConfig(0)
		one    = uint64(1)
	)
	config.EtnaTime, config.AmsterdamTime, config.ShastaTime = &etna, &etna, new(uint64)
	db := rawdb.NewMemoryDatabase()
	engine := New(config, db)
	parent := &types.Header{Number: big.NewInt(0), Time: 99, GasLimit: 30_000_000, BaseFee: big.NewInt(1)}

	valid := func() *types.Header {
		header := unzenHeader()
		header.ParentHash = parent.Hash()
		header.Difficulty = new(big.Int)
		header.ParentBeaconRoot = &common.Hash{1}
		header.BlockAccessListHash = &common.Hash{2}
		header.SlotNumber = &one
		header.Extra = append([]byte{100}, make([]byte, 28)...)
		header.BaseFee = misc.CalcEIP4396BaseFee(config, parent, 0, header.Time)
		return header
	}
	verify := func(header *types.Header) error {
		return engine.verifyHeader(&stubHeaderReader{config: config}, header, parent, time.Now().Unix())
	}
	if err := verify(valid()); err != nil {
		t.Fatalf("valid header: %v", err)
	}
	// The local clock has no say in it, not even for a block derived from L1.
	rawdb.WriteL1Origin(db, common.Big1, &rawdb.L1Origin{BlockID: common.Big1, L1BlockHeight: common.Big1})
	future := valid()
	future.Time = uint64(time.Now().Add(time.Hour).Unix())
	if err := verify(future); err != nil {
		t.Errorf("header from the future: %v", err)
	}
	for name, edit := range map[string]func(h *types.Header){
		"no beacon root":       func(h *types.Header) { h.ParentBeaconRoot = nil },
		"zero beacon root":     func(h *types.Header) { h.ParentBeaconRoot = new(common.Hash) },
		"no access list hash":  func(h *types.Header) { h.BlockAccessListHash = nil },
		"no slot number":       func(h *types.Header) { h.SlotNumber = nil },
		"other slot number":    func(h *types.Header) { h.SlotNumber = new(uint64) },
		"no withdrawals hash":  func(h *types.Header) { h.WithdrawalsHash = nil },
		"withdrawals":          func(h *types.Header) { h.WithdrawalsHash = &common.Hash{1} },
		"no requests hash":     func(h *types.Header) { h.RequestsHash = nil },
		"requests":             func(h *types.Header) { h.RequestsHash = &common.Hash{1} },
		"no blob gas used":     func(h *types.Header) { h.BlobGasUsed = nil },
		"blob gas used":        func(h *types.Header) { h.BlobGasUsed = &one },
		"no excess blob gas":   func(h *types.Header) { h.ExcessBlobGas = nil },
		"excess blob gas":      func(h *types.Header) { h.ExcessBlobGas = &one },
		"zk gas in difficulty": func(h *types.Header) { h.Difficulty = big.NewInt(1) },
		"nonce":                func(h *types.Header) { h.Nonce = types.BlockNonce{7: 1} },
		"ommers":               func(h *types.Header) { h.UncleHash = common.Hash{1} },
		"Shasta extraData":     func(h *types.Header) { h.Extra = make([]byte, params.ShastaExtraDataLen) },
		"base fee share":       func(h *types.Header) { h.Extra[0] = 50 },
		"base fee":             func(h *types.Header) { h.BaseFee = new(big.Int).Add(h.BaseFee, common.Big1) },
		"gas used":             func(h *types.Header) { h.GasUsed = h.GasLimit + 1 },
		"timestamp":            func(h *types.Header) { h.Time = parent.Time - 1 },
	} {
		header := valid()
		edit(header)
		if err := verify(header); err == nil {
			t.Errorf("%s: header is accepted", name)
		}
	}
}
