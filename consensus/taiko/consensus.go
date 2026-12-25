package taiko

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/misc"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/holiman/uint256"
)

var (
	ErrOlderBlockTime       = errors.New("timestamp older than parent")
	ErrUnclesNotEmpty       = errors.New("uncles not empty")
	ErrEmptyBasefee         = errors.New("empty base fee")
	ErrEmptyWithdrawalsHash = errors.New("withdrawals hash missing")
	ErrAnchorTxNotFound     = errors.New("anchor transaction not found")

	GoldenTouchAccount   = common.HexToAddress("0x0000777735367b36bC9B61C50022d9D0700dB4Ec")
	TaikoL2AddressSuffix = "10001"
	AnchorSelector       = crypto.Keccak256([]byte("anchor(bytes32,bytes32,uint64,uint32)"))[:4]
	AnchorV2Selector     = crypto.Keccak256(
		[]byte("anchorV2(uint64,bytes32,uint32,(uint8,uint8,uint32,uint64,uint32))"),
	)[:4]
	AnchorV3Selector = crypto.Keccak256(
		[]byte("anchorV3(uint64,bytes32,uint32,(uint8,uint8,uint32,uint64,uint32),bytes32[])"),
	)[:4]
	AnchorV4Selector = crypto.Keccak256(
		[]byte("anchorV4((uint48,bytes32,bytes32))"),
	)[:4]
	AnchorGasLimit     = uint64(250_000)
	AnchorV3V4GasLimit = uint64(1_000_000)
)

// Taiko is a consensus engine used by L2 rollup.
type Taiko struct {
	chainConfig    *params.ChainConfig
	taikoL2Address common.Address
	chainDB        ethdb.Database
}

var _ = new(Taiko)

var _ consensus.AssemblyPreparer = (*Taiko)(nil)

func New(chainConfig *params.ChainConfig, chainDB ethdb.Database) *Taiko {
	taikoL2AddressPrefix := strings.TrimPrefix(chainConfig.ChainID.String(), "0")

	return &Taiko{
		chainConfig: chainConfig,
		taikoL2Address: common.HexToAddress(
			"0x" +
				taikoL2AddressPrefix +
				strings.Repeat("0", common.AddressLength*2-len(taikoL2AddressPrefix)-len(TaikoL2AddressSuffix)) +
				TaikoL2AddressSuffix,
		),
		chainDB: chainDB,
	}
}

// CHANGE(taiko): SetChainConfig updates chain config used by this engine and refreshes derived fields.
func (t *Taiko) SetChainConfig(chainConfig *params.ChainConfig) {
	if chainConfig == nil {
		return
	}
	taikoL2AddressPrefix := strings.TrimPrefix(chainConfig.ChainID.String(), "0")
	t.chainConfig = chainConfig
	t.taikoL2Address = common.HexToAddress(
		"0x" +
			taikoL2AddressPrefix +
			strings.Repeat("0", common.AddressLength*2-len(taikoL2AddressPrefix)-len(TaikoL2AddressSuffix)) +
			TaikoL2AddressSuffix,
	)
}

// check all method stubs for interface `Engine` without affect performance.
var _ consensus.Engine = (*Taiko)(nil)

// Author retrieves the Ethereum address of the account that minted the given
// block, who proposes the block (not the prover).
func (t *Taiko) Author(header *types.Header) (common.Address, error) {
	return header.Coinbase, nil
}

// VerifyHeader checks whether a header conforms to the consensus rules of a
// given engine. Verifying the seal may be done optionally here, or explicitly
// via the VerifySeal method.
func (t *Taiko) VerifyHeader(chain consensus.ChainHeaderReader, header *types.Header) error {
	// Short circuit if the header is known, or its parent not
	number := header.Number.Uint64()
	if chain.GetHeader(header.Hash(), number) != nil {
		return nil
	}
	parent := chain.GetHeader(header.ParentHash, number-1)
	if parent == nil {
		return consensus.ErrUnknownAncestor
	}
	// Sanity checks passed, do a proper verification
	return t.verifyHeader(chain, header, parent, time.Now().Unix())
}

// VerifyHeaders is similar to VerifyHeader, but verifies a batch of headers
// concurrently. The method returns a quit channel to abort the operations and
// a results channel to retrieve the async verifications (the order is that of
// the input slice).
func (t *Taiko) VerifyHeaders(chain consensus.ChainHeaderReader, headers []*types.Header) (chan<- struct{}, <-chan error) {
	if len(headers) == 0 {
		return make(chan struct{}), make(chan error, len(headers))
	}
	abort := make(chan struct{})
	results := make(chan error, len(headers))
	unixNow := time.Now().Unix()

	go func() {
		for i, header := range headers {
			var parent *types.Header
			if i == 0 {
				parent = chain.GetHeader(headers[0].ParentHash, headers[0].Number.Uint64()-1)
			} else if headers[i-1].Hash() == headers[i].ParentHash {
				parent = headers[i-1]
			}
			var err error
			if parent == nil {
				err = consensus.ErrUnknownAncestor
			} else {
				err = t.verifyHeader(chain, header, parent, unixNow)
			}
			select {
			case <-abort:
				return
			case results <- err:
			}
		}
	}()
	return abort, results
}

func (t *Taiko) verifyHeader(chain consensus.ChainHeaderReader, header, parent *types.Header, unixNow int64) error {
	isEtna := t.chainConfig.IsEtna(header.Time)
	if isEtna {
		if err := verifyEtnaHeaderFields(header); err != nil {
			return err
		}
	} else {
		// These shared L1 header fields are not part of any Taiko L2 era before Etna.
		if header.BlockAccessListHash != nil {
			return fmt.Errorf("unexpected block access list hash")
		}
		if header.SlotNumber != nil {
			return fmt.Errorf("unexpected slot number")
		}
	}

	// Ensure that the header's extra-data section is of a reasonable size (<= 32 bytes)
	if uint64(len(header.Extra)) > params.MaximumExtraDataSize {
		return fmt.Errorf("extra-data too long: %d > %d", len(header.Extra), params.MaximumExtraDataSize)
	}

	// Shasta fork enforces a strict timestamp increase, other forks allow equal
	// timestamps (multiple L2 blocks per L1 block scenario).
	if t.chainConfig.IsShasta(header.Time) {
		if header.Time <= parent.Time {
			return ErrOlderBlockTime
		}
	} else {
		if header.Time < parent.Time {
			return ErrOlderBlockTime
		}
	}

	// Verify that the block number is parent's +1
	if diff := new(big.Int).Sub(header.Number, parent.Number); diff.Cmp(big.NewInt(1)) != 0 {
		return consensus.ErrInvalidNumber
	}

	// Unzen repurposes difficulty for zk gas, every other era keeps it at zero.
	if !t.chainConfig.HasZkGas(header.Time) {
		if header.Difficulty != nil && header.Difficulty.Cmp(common.Big0) != 0 {
			return fmt.Errorf("invalid difficulty: have %v, want %v", header.Difficulty, common.Big0)
		}
	}
	if t.chainConfig.IsUnzen(header.Time) {
		if err := verifyUnzenHeaderFields(header, isEtna); err != nil {
			return err
		}
	}

	// Verify that the gas limit is <= 2^63-1
	if header.GasLimit > params.MaxGasLimit {
		return fmt.Errorf("invalid gasLimit: have %v, max %v", header.GasLimit, params.MaxGasLimit)
	}

	// Verify that the gasUsed is <= gasLimit
	if header.GasUsed > header.GasLimit {
		return fmt.Errorf("invalid gasUsed: have %d, gasLimit %d", header.GasUsed, header.GasLimit)
	}

	// Uncles should be empty
	if header.UncleHash != types.CalcUncleHash(nil) {
		return ErrUnclesNotEmpty
	}

	// BaseFee should not be empty
	if header.BaseFee == nil {
		return ErrEmptyBasefee
	}

	// Verify the header's EIP-4396 attributes.
	// Shasta extraData must be the 7-byte [pctg | proposalId(6)] layout — the
	// only shape the drivers produce and the live chains carry. Reject anything
	// else at import so a misbehaving block producer fails loudly here instead
	// of minting headers whose embedded proposalId consumers cannot decode.
	// Etna's layout is checked with its other header fields.
	if t.chainConfig.IsShasta(header.Time) {
		if l := len(header.Extra); !isEtna && l != params.ShastaExtraDataLen {
			return fmt.Errorf("invalid Shasta extra-data length: have %d, want %d", l, params.ShastaExtraDataLen)
		}
		if header.Number.Cmp(common.Big1) > 0 {
			if ancestorBlock := chain.GetHeader(parent.ParentHash, parent.Number.Uint64()-1); ancestorBlock != nil {
				if err := misc.VerifyEIP4396Header(t.chainConfig, parent, parent.Time-ancestorBlock.Time, header); err != nil {
					return err
				}
			} else {
				log.Debug(
					"Skipping EIP-4396 verification due to unknown ancestor",
					"parent", parent.Hash(),
					"number", parent.Number,
				)
			}
		} else if isEtna {
			// The fixed base fee of the first block was never enforced before Etna,
			// the reference client does so on every chain.
			if err := misc.VerifyEIP4396Header(t.chainConfig, parent, 0, header); err != nil {
				return err
			}
		}
	}

	// WithdrawalsHash should not be empty
	if header.WithdrawalsHash == nil {
		return ErrEmptyWithdrawalsHash
	}

	// The L1 origin check below bounds blocks that were derived from L1 before
	// Etna. The reference client never compares an Etna block with its own clock.
	if isEtna {
		return nil
	}

	l1Origin, err := rawdb.ReadL1Origin(t.chainDB, header.Number)
	if err != nil {
		return err
	}

	// If the current block is not a preconfirmation block, then check the timestamp.
	if l1Origin != nil && !l1Origin.IsPreconfBlock() && header.Time > uint64(unixNow) {
		return consensus.ErrFutureBlock
	}

	return nil
}

// verifyEtnaHeaderFields enforces the header fields that are specific to Etna.
// The genesis block is exempt, but it never reaches header verification.
func verifyEtnaHeaderFields(header *types.Header) error {
	if err := params.ValidateEtnaExtraData(header.Extra); err != nil {
		return err
	}
	if header.ParentBeaconRoot == nil || *header.ParentBeaconRoot == (common.Hash{}) {
		return errors.New("Etna block requires a non-zero parent beacon root")
	}
	if header.WithdrawalsHash == nil {
		return ErrEmptyWithdrawalsHash
	}
	if *header.WithdrawalsHash != types.EmptyWithdrawalsHash {
		return fmt.Errorf("Etna block must not have withdrawals: have withdrawals hash %v", *header.WithdrawalsHash)
	}
	if header.BlockAccessListHash == nil {
		return errors.New("block access list hash missing")
	}
	if header.SlotNumber == nil {
		return errors.New("slot number missing")
	}
	if !header.Number.IsUint64() || *header.SlotNumber != header.Number.Uint64() {
		return fmt.Errorf("invalid slot number: have %d, want block number %v", *header.SlotNumber, header.Number)
	}
	if header.Nonce != (types.BlockNonce{}) {
		return fmt.Errorf("invalid nonce: have %x, want zero", header.Nonce)
	}
	return nil
}

// CHANGE(taiko): verifyUnzenHeaderFields enforces the header fields that Unzen
// fixed, for imported blocks so the import path matches local
// sealing/finalization. Etna keeps them, except for the parent beacon root, which
// it uses.
func verifyUnzenHeaderFields(header *types.Header, isEtna bool) error {
	if header.RequestsHash == nil {
		return fmt.Errorf("requests hash missing")
	}
	if *header.RequestsHash != types.EmptyRequestsHash {
		return fmt.Errorf("invalid requests hash: have %v, want %v", *header.RequestsHash, types.EmptyRequestsHash)
	}
	if header.ParentBeaconRoot == nil {
		return fmt.Errorf("parent beacon root missing")
	}
	// The reference client rebuilds every Unzen payload header with the zero
	// root before checking its block hash, so it can never import a block that
	// carries any other root. Accepting one here would let geth run the EIP-4788
	// system call with that root, agree with itself on the resulting state root
	// and make canonical a block the reference rejects.
	if !isEtna && *header.ParentBeaconRoot != (common.Hash{}) {
		return fmt.Errorf("invalid parent beacon root: have %v, want %v", *header.ParentBeaconRoot, common.Hash{})
	}
	if header.BlobGasUsed == nil {
		return fmt.Errorf("blob gas used missing")
	}
	if *header.BlobGasUsed != 0 {
		return fmt.Errorf("invalid blob gas used: have %d, want 0", *header.BlobGasUsed)
	}
	if header.ExcessBlobGas == nil {
		return fmt.Errorf("excess blob gas missing")
	}
	if *header.ExcessBlobGas != 0 {
		return fmt.Errorf("invalid excess blob gas: have %d, want 0", *header.ExcessBlobGas)
	}
	return nil
}

// VerifyUncles verifies that the given block's uncles conform to the consensus
// rules of a given engine.
//
// always returning an error for any uncles as this consensus mechanism doesn't permit uncles.
func (t *Taiko) VerifyUncles(chain consensus.ChainReader, block *types.Block) error {
	if len(block.Uncles()) > 0 {
		return ErrUnclesNotEmpty
	}

	return nil
}

// Prepare initializes the consensus fields of a block header according to the
// rules of a particular engine. The changes are executed inline.
func (t *Taiko) Prepare(chain consensus.ChainHeaderReader, header *types.Header) error {
	parent := chain.GetHeader(header.ParentHash, header.Number.Uint64()-1)
	if parent == nil {
		return consensus.ErrUnknownAncestor
	}
	header.Difficulty = common.Big0
	return nil
}

// Finalize runs any post-transaction state modifications (e.g. block rewards)
// but does not assemble the block.
//
// Note: The block header and state database might be updated to reflect any
// consensus rules that happen at finalization (e.g. block rewards).
func (t *Taiko) Finalize(chain consensus.ChainHeaderReader, header *types.Header, state vm.StateDB, body *types.Body) {
	// no block rewards in l2
	header.UncleHash = types.CalcUncleHash(nil)

	// CHANGE(taiko): Unzen sets difficulty to finalized zk gas (set by caller);
	// every other era sets difficulty to zero.
	if !t.chainConfig.HasZkGas(header.Time) {
		header.Difficulty = common.Big0
	}

	// CHANGE(taiko): Unzen blocks require requestsHash and the blob gas fields.
	// parentBeaconRoot is deliberately not stamped here: it has to be on the
	// header before the block executes, so the EIP-4788 system call runs and its
	// writes land in the state root. On import it comes from the verified block
	// header; on the build paths prepareWork sets it and PrepareAssembly
	// rejects a missing one.
	if t.chainConfig.IsUnzen(header.Time) {
		emptyRequests := types.EmptyRequestsHash
		header.RequestsHash = &emptyRequests
		zeroBlobGas := uint64(0)
		header.BlobGasUsed = &zeroBlobGas
		excessBlobGas := uint64(0)
		header.ExcessBlobGas = &excessBlobGas
	}

	// Withdrawals processing.
	for _, w := range body.Withdrawals {
		state.AddBalance(
			w.Address,
			uint256.MustFromBig(new(big.Int).SetUint64(w.Amount)),
			tracing.BalanceIncreaseWithdrawal,
		)
	}
}

// PrepareAssembly implements consensus.AssemblyPreparer. Every build path runs
// it right before Finalize: it normalizes the body and rejects a block that
// Taiko must not assemble.
func (t *Taiko) PrepareAssembly(chain consensus.ChainHeaderReader, header *types.Header, body *types.Body) error {
	if body.Withdrawals == nil {
		body.Withdrawals = make([]*types.Withdrawal, 0)
	}

	// Verify anchor transaction
	if t.chainConfig.HasAnchorTx(header.Time) && len(body.Transactions) != 0 { // Transactions list might be empty when building empty payload.
		isAnchor, err := t.ValidateAnchorTx(body.Transactions[0], header)
		if err != nil {
			return err
		}
		if !isAnchor {
			return ErrAnchorTxNotFound
		}
	}

	if t.chainConfig.IsEtna(header.Time) && len(body.Withdrawals) != 0 {
		return fmt.Errorf("Etna block must not have withdrawals: have %d", len(body.Withdrawals))
	}

	if t.chainConfig.IsUnzen(header.Time) {
		// The parent beacon root must already be on the header, set before
		// execution so the EIP-4788 system call ran and its writes are inside the
		// state root the block commits to. Backfilling a missing root at this
		// point would instead dress a build path that skipped that system call up
		// as a canonical-looking header over a wrong state root, which every
		// importer rejects once the EIP-4788 contract has code. The root's value
		// is not checked here: prepareWork rejects a non-zero root before building
		// and header verification rejects one on import, while eth_simulateV1 has
		// to keep a caller's beaconRoot block override, as the reference client
		// does.
		if header.ParentBeaconRoot == nil {
			return fmt.Errorf("parent beacon root missing: have nil, want %v", common.Hash{})
		}

		// Unzen blocks must not contain blob transactions.
		for i, tx := range body.Transactions {
			if tx.Type() == types.BlobTxType {
				return fmt.Errorf("blob transaction at index %d not allowed in Unzen block", i)
			}
		}
	}
	return nil
}

// FinalizeAndAssemble runs any post-transaction state modifications (e.g. block
// rewards) and assembles the final block.
//
// Note: The block header and state database might be updated to reflect any
// consensus rules that happen at finalization (e.g. block rewards).
func (t *Taiko) FinalizeAndAssemble(ctx context.Context, chain consensus.ChainHeaderReader, header *types.Header, state *state.StateDB, body *types.Body, receipts []*types.Receipt) (*types.Block, error) {
	if err := t.PrepareAssembly(chain, header, body); err != nil {
		return nil, err
	}

	// Finalize block
	t.Finalize(chain, header, state, body)
	// Taiko blocks are always post-merge; the rules carry EIP-158 empty-account deletion.
	header.Root = state.IntermediateRoot(t.chainConfig.Rules(header.Number, true, header.Time))
	return types.NewBlock(header, body, receipts, trie.NewStackTrie(nil)), nil
}

// Seal generates a new sealing request for the given input block and pushes
// the result into the given channel.
//
// Note, the method returns immediately and will send the result async. More
// than one result may also be returned depending on the consensus algorithm.
func (t *Taiko) Seal(chain consensus.ChainHeaderReader, block *types.Block, results chan<- *types.Block, stop <-chan struct{}) error {
	header := block.Header()

	// Sealing the genesis block is not supported
	number := header.Number.Uint64()
	if number == 0 {
		return consensus.ErrInvalidNumber
	}

	select {
	case results <- block.WithSeal(header):
	case <-stop:
		return nil
	default:
		log.Warn("Sealing result is not read by miner", "sealHash", t.SealHash(header))
	}

	return nil
}

// SealHash returns the hash of a block prior to it being sealed.
func (t *Taiko) SealHash(header *types.Header) common.Hash {
	// Keccak(rlp(header))
	return header.Hash()
}

// CalcDifficulty is the difficulty adjustment algorithm. It returns the difficulty
// that a new block should have.
func (t *Taiko) CalcDifficulty(chain consensus.ChainHeaderReader, time uint64, parent *types.Header) *big.Int {
	return common.Big0
}

// ValidateAnchorTx checks if the given transaction is a valid TaikoL2.anchorV3 or Shasta Anchor.anchorV4 transaction.
func (t *Taiko) ValidateAnchorTx(tx *types.Transaction, header *types.Header) (bool, error) {
	if tx.Type() != types.DynamicFeeTxType {
		log.Warn("Invalid transaction type", "type", tx.Type())
		return false, nil
	}

	if tx.To() == nil || *tx.To() != t.taikoL2Address {
		log.Warn("Invalid transaction to address", "to", tx.To())
		return false, nil
	}

	if t.chainConfig.IsShasta(header.Time) {
		if !bytes.HasPrefix(tx.Data(), AnchorV4Selector) {
			log.Warn("Shasta: Invalid transaction data")
			return false, nil
		}
	} else if t.chainConfig.IsPacaya(header.Number) {
		if !bytes.HasPrefix(tx.Data(), AnchorV3Selector) {
			log.Warn("Pacaya: Invalid transaction data")
			return false, nil
		}
	} else {
		if !bytes.HasPrefix(tx.Data(), AnchorSelector) && !bytes.HasPrefix(tx.Data(), AnchorV2Selector) {
			log.Warn("Invalid transaction data")
			return false, nil
		}
	}

	if tx.Value().Cmp(common.Big0) != 0 {
		log.Warn("Invalid transaction value", "value", tx.Value())
		return false, nil
	}

	if t.chainConfig.IsShasta(header.Time) || t.chainConfig.IsPacaya(header.Number) {
		if tx.Gas() != AnchorV3V4GasLimit {
			log.Warn("Shasta / Pacaya: Invalid transaction gas limit", "gas", tx.Gas())
			return false, nil
		}
	} else {
		if tx.Gas() != AnchorGasLimit {
			log.Warn("Invalid transaction gas limit", "gas", tx.Gas())
			return false, nil
		}
	}

	if tx.GasFeeCap().Cmp(header.BaseFee) != 0 {
		log.Warn("Invalid transaction gas fee cap", "gasFeeCap", tx.GasFeeCap(), "baseFee", header.BaseFee)
		return false, nil
	}

	addr, err := types.MakeSigner(t.chainConfig, header.Number, header.Time).Sender(tx)
	if err != nil {
		log.Warn("Invalid transaction sender", "err", err)
		return false, err
	}

	return strings.EqualFold(addr.String(), GoldenTouchAccount.String()), nil
}

// APIs returns the RPC APIs this consensus engine provides.
func (t *Taiko) APIs(chain consensus.ChainHeaderReader) []rpc.API {
	return nil
}

// Close terminates any background threads maintained by the consensus engine.
func (t *Taiko) Close() error {
	return nil
}
