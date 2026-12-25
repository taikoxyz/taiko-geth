package miner

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/txpool"
	"github.com/ethereum/go-ethereum/core/txpool/txorder"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"

	"github.com/holiman/uint256"
)

// EtnaPayloadArgs describes an Etna block to build. The embedded arguments
// identify the payload and cover the header, except for the fields below.
type EtnaPayloadArgs struct {
	BuildPayloadArgs

	Coinbase common.Address // Beneficiary of the block, FeeRecipient only takes part in the payload id
	BaseFee  *big.Int

	// Txs are the transactions to build the block from, in order. The ones that
	// cannot be included are left out. Nil selects transactions from the pool.
	Txs types.Transactions
}

// BuildEtnaPayload builds an Etna block. The returned payload is final, nothing
// updates it in the background.
func (miner *Miner) BuildEtnaPayload(ctx context.Context, args *EtnaPayloadArgs) (*Payload, error) {
	start := time.Now()
	fromPool := args.Txs == nil

	work := miner.generateWork(ctx, &generateParams{
		timestamp:         args.Timestamp,
		forceTime:         true,
		parentHash:        args.Parent,
		coinbase:          args.Coinbase,
		random:            args.Random,
		withdrawals:       args.Withdrawals,
		beaconRoot:        args.BeaconRoot,
		slotNum:           args.SlotNum,
		targetGasLimit:    args.TargetGasLimit,
		baseFeePerGas:     args.BaseFee,
		forceOverrides:    true,
		overrideExtraData: args.Extra,
		fillTxs: func(ctx context.Context, env *environment) error {
			if fromPool {
				return miner.commitEtnaPoolTxs(ctx, env)
			}
			return miner.commitEtnaTxList(ctx, env, args.Txs)
		},
	}, false)
	if work.err != nil {
		return nil, work.err
	}
	block := work.block

	// A block from the pool has to be importable. A block from a given list is
	// what its caller asked for, and import judges it.
	if fromPool {
		if err := block.AccessList().ValidateSize(block.GasLimit()); err != nil {
			return nil, err
		}
	}
	if size := etnaBlockSize(block.Header(), block.Transactions()); size > params.EtnaMaxBlockBytes {
		return nil, fmt.Errorf("Etna block has %d bytes, the limit is %d", size, params.EtnaMaxBlockBytes)
	}
	// The coinbase earns the base fee on top of the tips. What the senders paid is
	// measured by the receipts, not by the gas used in the header.
	if n := len(work.receipts); n > 0 {
		gasPaid := new(big.Int).SetUint64(work.receipts[n-1].CumulativeGasUsed)
		work.fees.Add(work.fees, gasPaid.Mul(gasPaid, block.BaseFee()))
	}
	payload := newPayload(nil, nil, nil, args.Id())
	payload.update(work, time.Since(start))
	return payload, nil
}

// commitEtnaTxList executes the given transactions in order and leaves out the
// ones that are invalid, have no gas left or do not fit into the block's bytes.
func (miner *Miner) commitEtnaTxList(ctx context.Context, env *environment, txs types.Transactions) error {
	// Only the gas used can still change the length of the header, so it shares
	// one budget with the transactions.
	left, err := etnaTxsBudget(env.header)
	if err != nil {
		return err
	}
	gasLimit := env.header.GasLimit
	left += uint64(rlp.IntSize(gasLimit))

	for i, tx := range txs {
		if tx.Type() == types.BlobTxType {
			log.Debug("Skip a blob transaction", "hash", tx.Hash())
			continue
		}
		if _, err := types.Sender(env.signer, tx); err != nil {
			log.Debug("Skip an invalid proposed transaction", "index", i, "hash", tx.Hash(), "reason", err)
			continue
		}
		size, used := etnaTxSize(tx), env.gasPool.Used()
		if size+uint64(rlp.IntSize(used)) > left {
			log.Debug("Skip a transaction above the byte limit", "index", i, "hash", tx.Hash(), "size", size)
			continue
		}
		// The gas the transaction uses can make the header too long for it. Keep
		// the state to return to where that is possible.
		maxUsed := gasLimit
		if tx.Gas() < gasLimit-used {
			maxUsed = used + tx.Gas()
		}
		var undo func()
		if size+uint64(rlp.IntSize(maxUsed)) > left {
			state, pool := env.state.Copy(), env.gasPool.Snapshot()
			undo = func() {
				env.state.StopPrefetcher()
				env.state, env.evm.StateDB = state, state
				env.gasPool.Set(pool)
				env.header.GasUsed = pool.Used()
			}
		}
		env.state.SetTxContext(tx.Hash(), env.tcount, uint32(env.tcount+1))
		receipt, accessList, err := miner.applyTransaction(ctx, env, tx)
		if err != nil {
			log.Debug("Skip an invalid proposed transaction", "index", i, "hash", tx.Hash(), "reason", err)
			continue
		}
		if undo != nil && size+uint64(rlp.IntSize(env.gasPool.Used())) > left {
			log.Debug("Skip a transaction above the byte limit", "index", i, "hash", tx.Hash(), "size", size)
			undo()
			continue
		}
		env.txs = append(env.txs, tx)
		env.receipts = append(env.receipts, receipt)
		env.tcount++
		env.bal.Merge(accessList)
		left -= size
	}
	return nil
}

// commitEtnaPoolTxs fills the block with pending transactions, best paying first.
func (miner *Miner) commitEtnaPoolTxs(ctx context.Context, env *environment) error {
	left, err := etnaTxsBudget(env.header)
	if err != nil {
		return err
	}
	pending, _ := miner.txpool.Pending(txpool.PendingFilter{BaseFee: uint256.MustFromBig(env.header.BaseFee)})
	txs := txorder.NewTransactionsByPriceAndNonce(env.signer, pending, env.header.BaseFee)

	for env.gasPool.Available(true) >= params.TxBaseCost2780 {
		ltx, _ := txs.Peek()
		if ltx == nil {
			break
		}
		if env.gasPool.Available(true) < ltx.Gas {
			txs.Pop()
			continue
		}
		tx := ltx.Resolve()
		if tx == nil {
			txs.Pop()
			continue
		}
		size := etnaTxSize(tx)
		if size > left {
			txs.Pop()
			continue
		}
		env.state.SetTxContext(tx.Hash(), env.tcount, uint32(env.tcount+1))
		switch err := miner.commitTransaction(ctx, env, tx); {
		case err == nil:
			left -= size
			txs.Shift()
		case errors.Is(err, core.ErrNonceTooLow):
			txs.Shift()
		default:
			log.Trace("Transaction failed, account skipped", "hash", ltx.Hash, "err", err)
			txs.Pop()
		}
	}
	return nil
}

// prepareTxListsWork prepares the environment in which buildTransactionsLists
// executes pool transactions on top of the head.
//
// No Etna block can be prepared from what buildTransactionsLists is given, it
// lacks the beacon root and the extraData. Around the fork the lists are therefore
// built under the rules and the timestamp of the head, and on top of an Etna head
// without the calls that start a block.
func (miner *Miner) prepareTxListsWork(head *types.Header, genParams *generateParams) (*environment, error) {
	if !miner.chainConfig.IsEtna(genParams.timestamp) {
		return miner.prepareWork(context.Background(), genParams, false)
	}
	genParams.timestamp = head.Time
	if !miner.chainConfig.IsEtna(head.Time) {
		return miner.prepareWork(context.Background(), genParams, false)
	}
	number := new(big.Int).Add(head.Number, common.Big1)
	slot := number.Uint64()
	return miner.makeEnv(head, &types.Header{
		ParentHash:    head.Hash(),
		Number:        number,
		GasLimit:      head.GasLimit,
		Time:          head.Time,
		Coinbase:      genParams.coinbase,
		MixDigest:     genParams.random,
		Difficulty:    new(big.Int),
		BaseFee:       genParams.baseFeePerGas,
		Extra:         head.Extra,
		BlobGasUsed:   new(uint64),
		ExcessBlobGas: new(uint64),
		SlotNumber:    &slot,
	}, genParams.coinbase, false)
}

// etnaTxSize returns the bytes a transaction takes in the encoding that
// params.EtnaMaxBlockBytes limits. RLP strings and lists have the same overhead.
func etnaTxSize(tx *types.Transaction) uint64 {
	return rlp.ListSize(tx.Size())
}

// etnaBlockSize returns the size that params.EtnaMaxBlockBytes limits.
func etnaBlockSize(header *types.Header, txs types.Transactions) uint64 {
	var size uint64
	for _, tx := range txs {
		size += etnaTxSize(tx)
	}
	return rlp.ListSize(rlpSize(header) + rlp.ListSize(size))
}

// etnaTxsBudget returns the total etnaTxSize that fits next to the header of a
// block under construction, whatever gas the transactions use.
func etnaTxsBudget(header *types.Header) (uint64, error) {
	sealed := types.CopyHeader(header)
	sealed.GasUsed = sealed.GasLimit
	sealed.WithdrawalsHash = &types.EmptyWithdrawalsHash
	sealed.RequestsHash = &types.EmptyRequestsHash
	sealed.BlockAccessListHash = new(common.Hash)

	headerSize := rlpSize(sealed)
	for budget := int64(params.EtnaMaxBlockBytes) - int64(headerSize); budget >= 0; budget-- {
		if rlp.ListSize(headerSize+rlp.ListSize(uint64(budget))) <= params.EtnaMaxBlockBytes {
			return uint64(budget), nil
		}
	}
	return 0, fmt.Errorf("Etna header of %d bytes leaves no room for transactions", headerSize)
}

// rlpSize returns the length of the RLP encoding of a header.
func rlpSize(header *types.Header) uint64 {
	enc, err := rlp.EncodeToBytes(header)
	if err != nil {
		panic(fmt.Sprintf("can't encode header: %v", err))
	}
	return uint64(len(enc))
}
