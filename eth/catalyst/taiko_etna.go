package catalyst

import (
	"context"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/beacon/engine"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/miner"
	"github.com/ethereum/go-ethereum/params"
)

// The Engine API serves Etna blocks with the Amsterdam methods only, that is
// forkchoiceUpdatedV4, getPayloadV6 and newPayloadV5. The V2 methods keep serving
// every earlier block. Either forkchoiceUpdated version can move the head to any
// block, its version only decides which payload attributes it takes.

// verifyEtnaAttributes checks payload attributes given to forkchoiceUpdatedV4,
// except for the checks that need the parent.
func (api *ConsensusAPI) verifyEtnaAttributes(attrs *engine.PayloadAttributes) error {
	_, err := api.etnaPayloadArgs(attrs)
	return err
}

// etnaPayloadArgs turns payload attributes into the description of an Etna block,
// without its parent.
func (api *ConsensusAPI) etnaPayloadArgs(attrs *engine.PayloadAttributes) (*miner.EtnaPayloadArgs, error) {
	meta := attrs.BlockMetadata
	switch {
	case !api.config().IsEtna(attrs.Timestamp):
		return nil, unsupportedForkErr("fcuV4 must only be called for etna payloads")
	case attrs.Withdrawals == nil:
		return nil, attributesErr("missing withdrawals")
	case attrs.BeaconRoot == nil:
		return nil, attributesErr("missing beacon root")
	case attrs.SlotNumber == nil:
		return nil, attributesErr("missing slot number")
	case meta.Timestamp != attrs.Timestamp:
		return nil, paramsErr("block metadata timestamp must match the payload attributes timestamp")
	case *attrs.BeaconRoot == (common.Hash{}):
		return nil, paramsErr("zero beacon root")
	case attrs.AnchorTransaction != nil:
		return nil, paramsErr("etna blocks have no anchor transaction")
	case len(attrs.Withdrawals) != 0:
		return nil, paramsErr("withdrawals must be empty")
	case attrs.TargetGasLimit == nil || *attrs.TargetGasLimit != meta.GasLimit:
		return nil, paramsErr("target gas limit must equal the block metadata gas limit")
	case !attrs.BaseFeePerGas.IsUint64():
		return nil, paramsErr("base fee exceeds 64 bits")
	}
	if err := params.ValidateEtnaExtraData(meta.ExtraData); err != nil {
		return nil, engine.InvalidParams.With(err)
	}
	args := &miner.EtnaPayloadArgs{
		BuildPayloadArgs: miner.BuildPayloadArgs{
			Timestamp:      attrs.Timestamp,
			FeeRecipient:   attrs.SuggestedFeeRecipient,
			Random:         attrs.Random,
			Withdrawals:    attrs.Withdrawals,
			BeaconRoot:     attrs.BeaconRoot,
			SlotNum:        attrs.SlotNumber,
			TargetGasLimit: attrs.TargetGasLimit,
			Version:        engine.PayloadV2, // Taiko payload ids have the same version at every fork.
			TxListHash:     new(common.Hash),
			Extra:          meta.ExtraData,
		},
		Coinbase: meta.Beneficiary,
		BaseFee:  attrs.BaseFeePerGas,
	}
	if meta.TxList != nil {
		// An undecodable list is the caller's mistake. Building an empty block from
		// it would look as if none of its transactions could be included.
		txs, err := types.DecodeEtnaTxList(meta.TxList)
		if err != nil {
			return nil, engine.InvalidParams.With(fmt.Errorf("undecodable txList: %w", err))
		}
		args.Txs = txs
		*args.TxListHash = crypto.Keccak256Hash(meta.TxList)
	}
	return args, nil
}

// buildEtnaPayload builds the requested Etna block on top of the new head and
// caches it. The block is a candidate, so unlike for the earlier forks nothing is
// recorded about its L1 origin.
func (api *ConsensusAPI) buildEtnaPayload(ctx context.Context, parent *types.Header, attrs *engine.PayloadAttributes) (*engine.PayloadID, error) {
	args, err := api.etnaPayloadArgs(attrs)
	if err != nil {
		return nil, err
	}
	if args.Timestamp < parent.Time {
		return nil, attributesErr("timestamp before the parent's")
	}
	if *args.SlotNum != parent.Number.Uint64()+1 {
		return nil, attributesErr("slot number must equal the block number")
	}
	args.Parent = parent.Hash()

	// Always build: the id covers neither the base fee nor the pool, so a payload
	// that has it already may be another one. The new payload replaces it.
	id := args.Id()
	payload, err := api.eth.Miner().BuildEtnaPayload(ctx, args)
	if err != nil {
		log.Error("Failed to build Etna payload", "id", id, "parent", args.Parent, "err", err)
		if !api.eth.BlockChain().HasState(parent.Root) {
			return nil, engine.CannotBuildOnParent.With(err)
		}
		return nil, engine.PayloadBuildFailed.With(err)
	}
	api.localBlocks.put(id, payload)
	return &id, nil
}

// getEtnaPayload returns a cached Etna payload by id.
func (api *ConsensusAPI) getEtnaPayload(id engine.PayloadID) (*engine.ExecutionPayloadEnvelope, error) {
	data, err := api.getPayload(id, false, nil, nil)
	if err != nil {
		return nil, err
	}
	if !api.config().IsEtna(data.ExecutionPayload.Timestamp) {
		return nil, engine.UnsupportedFork
	}
	return data, nil
}

// verifyEtnaPayload checks the arguments of newPayloadV5 that have a single valid
// value in every Etna block. Anything else that is wrong with the block makes the
// payload invalid, not the request.
func verifyEtnaPayload(payload *engine.ExecutableData, versionedHashes []common.Hash, beaconRoot common.Hash, requests [][]byte) error {
	var err error
	switch {
	case beaconRoot == (common.Hash{}):
		err = errors.New("zero beacon root")
	case len(payload.Withdrawals) != 0:
		err = errors.New("withdrawals must be empty")
	case *payload.BlobGasUsed != 0 || *payload.ExcessBlobGas != 0:
		err = errors.New("blob gas must be zero")
	case len(versionedHashes) != 0:
		err = errors.New("blob versioned hashes must be empty")
	case len(requests) != 0:
		err = errors.New("execution requests must be empty")
	default:
		return nil
	}
	return engine.InvalidParams.With(err)
}
