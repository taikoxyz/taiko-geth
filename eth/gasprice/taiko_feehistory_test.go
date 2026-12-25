package gasprice

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
)

// newestFirstBackend answers for the newest header first and gives every header a base
// fee that does not follow from its parent.
type newestFirstBackend struct {
	*testBackend
	last uint64
}

func (b *newestFirstBackend) HeaderByNumber(ctx context.Context, number rpc.BlockNumber) (*types.Header, error) {
	header, err := b.testBackend.HeaderByNumber(ctx, number)
	if header == nil || err != nil || number < 0 {
		return header, err
	}
	time.Sleep(time.Duration(b.last-uint64(number)) * 20 * time.Millisecond)
	header = types.CopyHeader(header)
	header.BaseFee = new(big.Int).Mul(big.NewInt(1_000_000), header.Number)
	return header, nil
}

func TestFeeHistoryKeepsBlockBaseFees(t *testing.T) {
	backend := newTestBackend(t, big.NewInt(0), nil, false)
	defer backend.teardown()

	const last, count = 30, maxBlockFetchers
	oracle := NewOracle(&newestFirstBackend{backend, last}, Config{MaxHeaderHistory: 1000, MaxBlockHistory: 1000}, nil)
	first, _, baseFees, _, _, _, err := oracle.FeeHistory(context.Background(), count, last, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, have := range baseFees[:count] {
		number := new(big.Int).Add(first, big.NewInt(int64(i)))
		if want := new(big.Int).Mul(big.NewInt(1_000_000), number); have.Cmp(want) != 0 {
			t.Errorf("block %v: have base fee %v, want %v", number, have, want)
		}
	}
	if baseFees[count] == nil {
		t.Error("no estimate for the next block")
	}
}
