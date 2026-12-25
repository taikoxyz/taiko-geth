package catalyst

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/beacon/engine"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/consensus/misc"
	"github.com/ethereum/go-ethereum/consensus/taiko"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/types/bal"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/ethereum/go-ethereum/eth/tracers"
	_ "github.com/ethereum/go-ethereum/eth/tracers/native"
	"github.com/ethereum/go-ethereum/miner"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/rpc"
)

const (
	etnaTestChainID = 167001
	etnaTestTime    = 100 // first Etna timestamp
	etnaTestGas     = 30_000_000
)

var (
	etnaCoinbase = common.HexToAddress("0xc0ffee")
	etnaSink     = common.HexToAddress("0x55") // called by etnaStakingCode
	etnaRoot     = common.HexToHash("0x2a")
	etnaTarget   = common.HexToAddress("0xbeef")
	etnaStaking  = common.HexToAddress("0x1670010000000000000000000000000000010003")
	etnaTreasury = common.HexToAddress("0x1670010000000000000000000000000000010001")

	goldenTouchKey, _ = crypto.HexToECDSA("92954368afd3caa1f3ce3ead0069c1af414054aefe1ef9aeacc1bf426222ce38")
)

// etnaStakingCode records the block-start call: the generation in slot 0, the miss
// bitmap in slot 1, the caller in slot 2 and the gas it was given in slot 3. It then
// calls etnaSink, emits a log, and reverts if the generation is 0xdead.
var etnaStakingCode = func() []byte {
	code := []byte{
		byte(vm.GAS), byte(vm.PUSH1), 3, byte(vm.SSTORE),
		byte(vm.PUSH1), 4, byte(vm.CALLDATALOAD), byte(vm.PUSH1), 0, byte(vm.SSTORE),
		byte(vm.PUSH1), 36, byte(vm.CALLDATALOAD), byte(vm.PUSH1), 1, byte(vm.SSTORE),
		byte(vm.CALLER), byte(vm.PUSH1), 2, byte(vm.SSTORE),
		byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0,
		byte(vm.PUSH1), etnaSink[19], byte(vm.GAS), byte(vm.CALL), byte(vm.POP),
		byte(vm.PUSH1), 1, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG1),
		byte(vm.PUSH1), 4, byte(vm.CALLDATALOAD), byte(vm.PUSH2), 0xde, 0xad, byte(vm.EQ),
	}
	reverts := byte(len(code) + 4)
	return append(code,
		byte(vm.PUSH1), reverts, byte(vm.JUMPI), byte(vm.STOP),
		byte(vm.JUMPDEST), byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.REVERT))
}()

// etnaTestGenesis describes a chain with Unzen from genesis and Etna from
// etnaTestTime on. The accounts in alloc replace or extend the default ones.
func etnaTestGenesis(alloc types.GenesisAlloc) *core.Genesis {
	var (
		zero   = uint64(0)
		etna   = uint64(etnaTestTime)
		config = *params.TaikoChainConfig
	)
	config.ChainID = big.NewInt(etnaTestChainID)
	config.ShanghaiTime, config.CancunTime, config.PragueTime, config.OsakaTime = &zero, &zero, &zero, &zero
	config.OntakeBlock, config.PacayaBlock, config.ShastaTime = common.Big0, common.Big0, &zero
	config.UnzenTime, config.EtnaTime, config.AmsterdamTime = &zero, &etna, &etna
	config.TerminalTotalDifficulty = common.Big0

	funds := new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.Ether))
	genesis := &core.Genesis{
		Config: &config,
		Alloc: types.GenesisAlloc{
			testAddr:                     {Balance: funds},
			taiko.GoldenTouchAccount:     {Balance: funds},
			etnaTreasury:                 {Nonce: 1, Code: []byte{byte(vm.STOP)}, Balance: common.Big0},
			etnaStaking:                  {Nonce: 1, Code: etnaStakingCode, Balance: common.Big0},
			etnaSink:                     {Nonce: 1, Code: []byte{byte(vm.SLOTNUM), byte(vm.PUSH1), 0, byte(vm.SSTORE)}, Balance: common.Big0},
			params.BeaconRootsAddress:    {Nonce: 1, Code: params.BeaconRootsCode, Balance: common.Big0},
			params.HistoryStorageAddress: {Nonce: 1, Code: params.HistoryStorageCode, Balance: common.Big0},
		},
		GasLimit:   etnaTestGas,
		Difficulty: common.Big0,
		BaseFee:    big.NewInt(10_000_000),
	}
	for addr, account := range alloc {
		genesis.Alloc[addr] = account
	}
	return genesis
}

// etnaNode is a Taiko node driven over its Engine API.
type etnaNode struct {
	t *testing.T

	// serial makes extend execute Etna blocks without their access list, first one
	// transaction after the other and then again from the witness of that.
	serial bool

	eth  *eth.Ethereum
	api  *ConsensusAPI
	rpc  *rpc.Client
	conf *params.ChainConfig
}

func startEtnaNode(t *testing.T, genesis *core.Genesis) *etnaNode {
	t.Helper()
	stack, err := node.New(&node.Config{P2P: p2p.Config{NoDiscovery: true, NoDial: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stack.Close() })

	config := &ethconfig.Config{
		Genesis:        genesis,
		NetworkId:      genesis.Config.ChainID.Uint64(),
		SyncMode:       ethconfig.FullSync,
		TrieTimeout:    time.Minute,
		TrieDirtyCache: 256,
		TrieCleanCache: 256,
		Miner:          miner.DefaultConfig,
		RPCGasCap:      ethconfig.Defaults.RPCGasCap,
	}
	backend, err := eth.New(stack, config)
	if err != nil {
		t.Fatal(err)
	}
	stack.RegisterAPIs(append(tracers.APIs(backend.APIBackend), rpc.API{Namespace: "taikoAuth", Service: eth.NewTaikoAuthAPIBackend(backend)}))
	if err := stack.Start(); err != nil {
		t.Fatal(err)
	}
	backend.SetSynced()
	return &etnaNode{
		t:    t,
		eth:  backend,
		api:  newConsensusAPIWithoutHeartbeat(backend),
		rpc:  stack.Attach(),
		conf: genesis.Config,
	}
}

func (n *etnaNode) head() *types.Header { return n.eth.BlockChain().CurrentBlock() }

func (n *etnaNode) storage(addr common.Address, slot int64) *big.Int {
	n.t.Helper()
	state, err := n.eth.BlockChain().State()
	if err != nil {
		n.t.Fatal(err)
	}
	return state.GetState(addr, common.BigToHash(big.NewInt(slot))).Big()
}

func (n *etnaNode) balance(addr common.Address) *big.Int {
	n.t.Helper()
	state, err := n.eth.BlockChain().State()
	if err != nil {
		n.t.Fatal(err)
	}
	return state.GetBalance(addr).ToBig()
}

func (n *etnaNode) baseFee(timestamp uint64) *big.Int {
	parent := n.head()
	var parentBlockTime uint64
	if grandparent := n.eth.BlockChain().GetHeaderByHash(parent.ParentHash); grandparent != nil {
		parentBlockTime = parent.Time - grandparent.Time
	}
	return misc.CalcEIP4396BaseFee(n.conf, parent, parentBlockTime, timestamp)
}

func (n *etnaNode) tx(key *ecdsa.PrivateKey, nonce uint64, to *common.Address, gas uint64, data []byte) *types.Transaction {
	return types.MustSignNewTx(key, types.LatestSigner(n.conf), &types.DynamicFeeTx{
		ChainID:   n.conf.ChainID,
		Nonce:     nonce,
		GasTipCap: big.NewInt(7),
		GasFeeCap: big.NewInt(params.GWei),
		Gas:       gas,
		To:        to,
		Data:      data,
	})
}

func etnaTxList(t *testing.T, txs ...*types.Transaction) []byte {
	t.Helper()
	enc, err := rlp.EncodeToBytes(types.Transactions(txs))
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

// etnaExtra encodes the extraData of an Etna block with anchor block number 9.
func etnaExtra(generation uint64, missBitmap byte) []byte {
	extra := make([]byte, params.EtnaExtraDataLen)
	extra[0] = 100
	copy(extra[1:7], common.BigToHash(new(big.Int).SetUint64(generation)).Bytes()[26:])
	extra[12] = 9
	extra[28] = missBitmap
	return extra
}

// attributes returns the attributes of an Etna block on top of the head, built from
// the given transactions.
func (n *etnaNode) attributes(timestamp uint64, txs ...*types.Transaction) *engine.PayloadAttributes {
	var (
		slot     = n.head().Number.Uint64() + 1
		gasLimit = uint64(etnaTestGas)
		root     = etnaRoot
	)
	return &engine.PayloadAttributes{
		Timestamp:             timestamp,
		Random:                common.HexToHash("0x99"),
		SuggestedFeeRecipient: etnaCoinbase,
		Withdrawals:           []*types.Withdrawal{},
		BeaconRoot:            &root,
		SlotNumber:            &slot,
		TargetGasLimit:        &gasLimit,
		BaseFeePerGas:         n.baseFee(timestamp),
		BlockMetadata: &engine.BlockMetadata{
			Beneficiary: etnaCoinbase,
			GasLimit:    gasLimit,
			Timestamp:   timestamp,
			TxList:      etnaTxList(n.t, txs...),
			ExtraData:   etnaExtra(1, 5),
		},
		L1Origin: &rawdb.L1Origin{BlockID: new(big.Int).SetUint64(slot)},
	}
}

func (n *etnaNode) build(attrs *engine.PayloadAttributes) (*engine.ExecutionPayloadEnvelope, error) {
	head := n.head().Hash()
	resp, err := n.api.ForkchoiceUpdatedV4(context.Background(), engine.ForkchoiceStateV1{HeadBlockHash: head}, attrs, nil)
	if err != nil {
		return nil, err
	}
	if resp.PayloadID == nil {
		n.t.Fatalf("no payload id, status %+v", resp.PayloadStatus)
	}
	return n.api.GetPayloadV6(*resp.PayloadID)
}

func (n *etnaNode) mustBuild(attrs *engine.PayloadAttributes) *engine.ExecutionPayloadEnvelope {
	n.t.Helper()
	envelope, err := n.build(attrs)
	if err != nil {
		n.t.Fatalf("build: %v", err)
	}
	return envelope
}

func (n *etnaNode) newPayload(data engine.ExecutableData) (engine.PayloadStatusV1, error) {
	root := etnaRoot
	return n.api.NewPayloadV5(context.Background(), data, []common.Hash{}, &root, []hexutil.Bytes{})
}

// extend imports a payload and makes it the head.
func (n *etnaNode) extend(envelope *engine.ExecutionPayloadEnvelope) *types.Block {
	n.t.Helper()
	var (
		data   = *envelope.ExecutionPayload
		status engine.PayloadStatusV1
		err    error
	)
	if n.serial {
		root := etnaRoot
		status, err = n.api.NewPayloadWithWitnessV5(context.Background(), data, []common.Hash{}, &root, []hexutil.Bytes{})
		if err == nil && status.Witness != nil {
			stateless, err := n.api.ExecuteStatelessPayloadV5(data, []common.Hash{}, &root, []hexutil.Bytes{}, *status.Witness)
			if err != nil || stateless.Status != engine.VALID || stateless.StateRoot != data.StateRoot || stateless.ReceiptsRoot != data.ReceiptsRoot {
				n.t.Errorf("stateless execution: %+v, error %v, want state root %v and receipts root %v", stateless, err, data.StateRoot, data.ReceiptsRoot)
			}
		}
	} else {
		status, err = n.newPayload(data)
	}
	if err != nil || status.Status != engine.VALID {
		n.t.Fatalf("newPayloadV5: %+v (%v), error %v", status, validationError(status), err)
	}
	n.setHead(envelope.ExecutionPayload.BlockHash)
	return n.eth.BlockChain().GetBlockByHash(envelope.ExecutionPayload.BlockHash)
}

func (n *etnaNode) setHead(hash common.Hash) {
	n.t.Helper()
	resp, err := n.api.ForkchoiceUpdatedV2(context.Background(), engine.ForkchoiceStateV1{HeadBlockHash: hash}, nil)
	if err != nil || resp.PayloadStatus.Status != engine.VALID {
		n.t.Fatalf("forkchoiceUpdatedV2: %+v, error %v", resp, err)
	}
}

func validationError(status engine.PayloadStatusV1) string {
	if status.ValidationError == nil {
		return ""
	}
	return *status.ValidationError
}

// unzenPayload builds an Unzen block for the given proposal over the V2 methods, with
// the given transactions after its anchor transaction.
func (n *etnaNode) unzenPayload(timestamp uint64, proposal byte, txs ...*types.Transaction) *engine.ExecutableData {
	n.t.Helper()
	var (
		number  = new(big.Int).Add(n.head().Number, common.Big1)
		baseFee = n.baseFee(timestamp)
		nonce   uint64
	)
	state, err := n.eth.BlockChain().State()
	if err != nil {
		n.t.Fatal(err)
	}
	nonce = state.GetNonce(taiko.GoldenTouchAccount)
	treasury := etnaTreasury
	anchor := types.MustSignNewTx(goldenTouchKey, types.LatestSigner(n.conf), &types.DynamicFeeTx{
		ChainID:   n.conf.ChainID,
		Nonce:     nonce,
		GasTipCap: common.Big0,
		GasFeeCap: baseFee,
		Gas:       taiko.AnchorV3V4GasLimit,
		To:        &treasury,
		Data:      taiko.AnchorV4Selector,
	})
	resp, err := n.api.ForkchoiceUpdatedV2(context.Background(), engine.ForkchoiceStateV1{HeadBlockHash: n.head().Hash()}, &engine.PayloadAttributes{
		Timestamp:             timestamp,
		SuggestedFeeRecipient: etnaCoinbase,
		Withdrawals:           []*types.Withdrawal{},
		BaseFeePerGas:         baseFee,
		BlockMetadata: &engine.BlockMetadata{
			Beneficiary: etnaCoinbase,
			GasLimit:    etnaTestGas,
			Timestamp:   timestamp,
			BatchID:     big.NewInt(int64(proposal)),
			TxList:      etnaTxList(n.t, append([]*types.Transaction{anchor}, txs...)...),
			ExtraData:   []byte{50, 0, 0, 0, 0, 0, proposal},
		},
		L1Origin: &rawdb.L1Origin{BlockID: number, L1BlockHeight: common.Big1, L1BlockHash: common.HexToHash("0x11")},
	})
	if err != nil {
		n.t.Fatalf("forkchoiceUpdatedV2: %v", err)
	}
	envelope, err := n.api.GetPayloadV2(*resp.PayloadID)
	if err != nil {
		n.t.Fatalf("getPayloadV2: %v", err)
	}
	return envelope.ExecutionPayload
}

// extendUnzen imports an Unzen payload and makes it the head.
func (n *etnaNode) extendUnzen(data *engine.ExecutableData) {
	n.t.Helper()
	status, err := n.api.NewPayloadV2(context.Background(), *data)
	if err != nil || status.Status != engine.VALID {
		n.t.Fatalf("newPayloadV2: %+v (%v), error %v", status, validationError(status), err)
	}
	n.setHead(data.BlockHash)
}

func errorCode(err error) int {
	var coded rpc.Error
	if errors.As(err, &coded) {
		return coded.ErrorCode()
	}
	return 0
}

func TestEtnaLifecycle(t *testing.T) {
	var (
		genesis = etnaTestGenesis(nil)
		builder = startEtnaNode(t, genesis)
		serial  = startEtnaNode(t, genesis)
	)
	serial.serial = true

	// Cross the fork on both nodes.
	unzen := builder.unzenPayload(etnaTestTime-1, 3, builder.tx(testKey, 0, &etnaTarget, 21_000, nil))
	for _, n := range []*etnaNode{builder, serial} {
		n.extendUnzen(unzen)
	}
	treasuryBefore, coinbaseBefore := builder.balance(etnaTreasury), builder.balance(etnaCoinbase)
	if treasuryBefore.Sign() == 0 {
		t.Fatal("the Unzen block paid the treasury nothing, the check below proves nothing")
	}
	// A log, a contract creation, and a call of the treasury by the golden touch
	// account that is free only as an anchor transaction.
	logger := []byte{byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0)}
	golden := builder.tx(goldenTouchKey, 1, &etnaTreasury, 100_000, taiko.AnchorV4Selector)
	txs := []*types.Transaction{
		golden,
		builder.tx(testKey, 1, &etnaTarget, 21_000, nil),
		builder.tx(testKey, 2, nil, 1_000_000, logger),
	}
	envelope := builder.mustBuild(builder.attributes(etnaTestTime, txs...))
	for _, n := range []*etnaNode{builder, serial} {
		block := n.extend(envelope)
		header := block.Header()

		if len(block.Transactions()) != 3 {
			t.Fatalf("block has %d transactions, want 3", len(block.Transactions()))
		}
		if header.Difficulty.Sign() != 0 {
			t.Errorf("difficulty = %v, want 0", header.Difficulty)
		}
		if header.SlotNumber == nil || *header.SlotNumber != 2 {
			t.Errorf("slot number = %v, want 2", header.SlotNumber)
		}
		if header.ParentBeaconRoot == nil || *header.ParentBeaconRoot != etnaRoot {
			t.Errorf("beacon root = %v, want %v", header.ParentBeaconRoot, etnaRoot)
		}
		if header.RequestsHash == nil || *header.RequestsHash != types.EmptyRequestsHash {
			t.Errorf("requests hash = %v", header.RequestsHash)
		}
		if header.BlockAccessListHash == nil {
			t.Error("no block access list hash")
		}
		// The coinbase gets everything the senders paid, the treasury nothing.
		var paid big.Int
		receipts := n.eth.BlockChain().GetReceiptsByHash(block.Hash())
		for i, receipt := range receipts {
			if receipt.Status != types.ReceiptStatusSuccessful {
				t.Errorf("transaction %d failed", i)
			}
			paid.Add(&paid, new(big.Int).Mul(receipt.EffectiveGasPrice, new(big.Int).SetUint64(receipt.GasUsed)))
		}
		if have := new(big.Int).Sub(n.balance(etnaCoinbase), coinbaseBefore); have.Cmp(&paid) != 0 {
			t.Errorf("coinbase earned %v, want %v", have, &paid)
		}
		if envelope.BlockValue.Cmp(&paid) != 0 {
			t.Errorf("block value = %v, want %v", envelope.BlockValue, &paid)
		}
		if have := n.balance(etnaTreasury); have.Cmp(treasuryBefore) != 0 {
			t.Errorf("treasury balance = %v, want unchanged %v", have, treasuryBefore)
		}
		// The block-start call left its writes. Its log is in no receipt.
		for slot, want := range []*big.Int{big.NewInt(1), big.NewInt(5), params.SystemAddress.Big(), big.NewInt(39_999_998)} {
			if have := n.storage(etnaStaking, int64(slot)); have.Cmp(want) != 0 {
				t.Errorf("staking slot %d = %v, want %v", slot, have, want)
			}
		}
		if have := n.storage(etnaSink, 0); have.Int64() != 2 {
			t.Errorf("sink slot 0 = %v, want the slot number 2", have)
		}
		if len(receipts[2].Logs) != 1 || receipts[2].Logs[0].Index != 0 || len(receipts[0].Logs)+len(receipts[1].Logs) != 0 {
			t.Errorf("logs = %v %v %v, want one with index 0 in the last receipt", receipts[0].Logs, receipts[1].Logs, receipts[2].Logs)
		}
		if header.Bloom != types.CreateBloom(receipts[2]) {
			t.Error("the header bloom covers more than the receipts")
		}
		// Nothing about an L1 origin is recorded for a candidate.
		if origin, err := rawdb.ReadL1Origin(n.eth.ChainDb(), header.Number); err == nil && origin != nil {
			t.Errorf("unexpected L1 origin %v", origin)
		}
	}
	// An empty block makes the call as well, with its own arguments.
	attrs := builder.attributes(etnaTestTime + 1)
	attrs.BlockMetadata.ExtraData = etnaExtra(2, 6)
	envelope = builder.mustBuild(attrs)
	for _, n := range []*etnaNode{builder, serial} {
		if block := n.extend(envelope); block.GasUsed() != 0 || len(block.Transactions()) != 0 {
			t.Errorf("empty block used %d gas with %d transactions", block.GasUsed(), len(block.Transactions()))
		}
		if g, m := n.storage(etnaStaking, 0), n.storage(etnaStaking, 1); g.Int64() != 2 || m.Int64() != 6 {
			t.Errorf("staking got generation %v and miss bitmap %v, want 2 and 6", g, m)
		}
	}
	// Tracing replays the call without showing it.
	var traces []any
	if err := builder.rpc.Call(&traces, "debug_traceBlockByNumber", "0x2", map[string]string{"tracer": "callTracer"}); err != nil {
		t.Fatal(err)
	}
	if len(traces) != 3 {
		t.Errorf("%d traces, want 3", len(traces))
	}
}

// TestEtnaSync imports blocks the way a syncing node gets them, across the fork and
// without their access lists.
func TestEtnaSync(t *testing.T) {
	var (
		genesis = etnaTestGenesis(nil)
		builder = startEtnaNode(t, genesis)
		syncing = startEtnaNode(t, genesis)
	)
	builder.extendUnzen(builder.unzenPayload(etnaTestTime-1, 3))
	unzen := builder.eth.BlockChain().GetBlockByNumber(1)

	// The staking contract logs in the block-start call, the transaction after it.
	logger := []byte{byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0)}
	etna := builder.extend(builder.mustBuild(builder.attributes(etnaTestTime, builder.tx(testKey, 0, nil, 1_000_000, logger))))
	etna = types.NewBlockWithHeader(etna.Header()).WithBody(*etna.Body()) // drops the access list

	feed := make(chan []*types.Log, 1)
	defer syncing.eth.BlockChain().SubscribeLogsEvent(feed).Unsubscribe()
	if _, err := syncing.eth.BlockChain().InsertChain(types.Blocks{unzen, etna}); err != nil {
		t.Fatal(err)
	}
	if head := syncing.head(); head.Hash() != etna.Hash() {
		t.Errorf("head = %v, want %v", head.Hash(), etna.Hash())
	}
	select {
	case logs := <-feed:
		if len(logs) != 1 || logs[0].Index != 0 {
			t.Errorf("logs = %v, want one with index 0", logs)
		}
	case <-time.After(10 * time.Second):
		t.Error("no logs")
	}
}

// TestEtnaTreasuryStaysOutOfAccessList checks that no fee handling touches the
// treasury, which would add it to the block access list.
func TestEtnaTreasuryStaysOutOfAccessList(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	envelope := n.mustBuild(n.attributes(etnaTestTime, n.tx(testKey, 0, &etnaTarget, 21_000, nil)))

	accounts := make(map[common.Address]bool)
	for _, account := range decodeAccessList(t, envelope) {
		accounts[account.Address] = true
	}
	for _, addr := range []common.Address{testAddr, etnaTarget, etnaCoinbase, etnaStaking, etnaSink, params.BeaconRootsAddress, params.HistoryStorageAddress} {
		if !accounts[addr] {
			t.Errorf("%v is not in the access list", addr)
		}
	}
	for _, addr := range []common.Address{etnaTreasury, params.SystemAddress, taiko.GoldenTouchAccount} {
		if accounts[addr] {
			t.Errorf("%v is in the access list", addr)
		}
	}
}

func decodeAccessList(t *testing.T, envelope *engine.ExecutionPayloadEnvelope) bal.BlockAccessList {
	t.Helper()
	var list bal.BlockAccessList
	if err := rlp.DecodeBytes(envelope.ExecutionPayload.BlockAccessList, &list); err != nil {
		t.Fatal(err)
	}
	return list
}

func TestEtnaFailedBlockStartCall(t *testing.T) {
	var (
		genesis = etnaTestGenesis(nil)
		builder = startEtnaNode(t, genesis)
		serial  = startEtnaNode(t, genesis)
	)
	serial.serial = true

	attrs := builder.attributes(etnaTestTime, builder.tx(testKey, 0, &etnaTarget, 21_000, nil))
	attrs.BlockMetadata.ExtraData = etnaExtra(0xdead, 5)
	envelope := builder.mustBuild(attrs)

	// The writes are gone, what the call read before it reverted is not.
	var sink *bal.AccountAccess
	for _, account := range decodeAccessList(t, envelope) {
		if account.Address == etnaSink {
			sink = &account
		}
	}
	if sink == nil || len(sink.StorageChanges) != 0 || len(sink.StorageReads) != 1 {
		t.Fatalf("access of the sink = %+v, want one read and no write", sink)
	}
	for _, n := range []*etnaNode{builder, serial} {
		if block := n.extend(envelope); len(block.Transactions()) != 1 {
			t.Errorf("block has %d transactions, want 1", len(block.Transactions()))
		}
		for slot := int64(0); slot < 4; slot++ {
			if have := n.storage(etnaStaking, slot); have.Sign() != 0 {
				t.Errorf("staking slot %d = %v after a reverted call", slot, have)
			}
		}
	}
}

// TestEtnaBlockStartWithoutContract checks that a block needs no contract at the
// staking address, and that the call leaves an account without code alone.
func TestEtnaBlockStartWithoutContract(t *testing.T) {
	slot := common.BigToHash(common.Big1)
	for _, alloc := range []types.GenesisAlloc{
		{},
		{etnaStaking: {Balance: common.Big1, Storage: map[common.Hash]common.Hash{slot: slot}}},
	} {
		genesis := etnaTestGenesis(alloc)
		if len(alloc) == 0 {
			delete(genesis.Alloc, etnaStaking)
		}
		var (
			builder = startEtnaNode(t, genesis)
			serial  = startEtnaNode(t, genesis)
		)
		serial.serial = true
		envelope := builder.mustBuild(builder.attributes(etnaTestTime, builder.tx(testKey, 0, &etnaTarget, 21_000, nil)))
		for _, n := range []*etnaNode{builder, serial} {
			n.extend(envelope)
			state, err := n.eth.BlockChain().State()
			if err != nil {
				t.Fatal(err)
			}
			if have, want := state.Exist(etnaStaking), len(alloc) != 0; have != want {
				t.Errorf("account exists: %v, want %v", have, want)
			}
			if have, want := state.GetState(etnaStaking, slot) == slot, len(alloc) != 0; have != want {
				t.Errorf("storage exists: %v, want %v", have, want)
			}
		}
	}
}

// TestEtnaBlockStartDelegated checks that a proxy which is a delegated account pays
// for the access to the account it takes its code from.
func TestEtnaBlockStartDelegated(t *testing.T) {
	for _, tt := range []struct {
		delegate common.Address
		cost     int64
	}{
		{common.Address{0xc0, 0xde}, 3000},
		{etnaCoinbase, 100}, // warm from the start
	} {
		genesis := etnaTestGenesis(types.GenesisAlloc{
			etnaStaking: {Nonce: 1, Code: types.AddressToEIP7702Delegation(tt.delegate), Balance: common.Big0},
			tt.delegate: {Nonce: 1, Code: []byte{byte(vm.GAS), byte(vm.PUSH1), 0, byte(vm.SSTORE)}, Balance: common.Big0},
		})
		var (
			builder = startEtnaNode(t, genesis)
			serial  = startEtnaNode(t, genesis)
		)
		serial.serial = true
		envelope := builder.mustBuild(builder.attributes(etnaTestTime))
		for _, n := range []*etnaNode{builder, serial} {
			n.extend(envelope)
			if have, want := n.storage(etnaStaking, 0).Int64(), 40_000_000-tt.cost-2; have != want {
				t.Errorf("delegate %v: starts with %d gas, want %d", tt.delegate, have, want)
			}
		}
	}
}

// TestEtnaHugeGasLimit checks that nothing but the block gas limit bounds the gas
// limit of a transaction.
func TestEtnaHugeGasLimit(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	attrs := n.attributes(etnaTestTime, n.tx(testKey, 0, &etnaTarget, 1<<32, nil))
	gasLimit := uint64(1 << 33)
	attrs.TargetGasLimit, attrs.BlockMetadata.GasLimit = &gasLimit, gasLimit
	if block := n.extend(n.mustBuild(attrs)); len(block.Transactions()) != 1 {
		t.Errorf("block has %d transactions, want 1", len(block.Transactions()))
	}
	if err := n.eth.TxPool().Sync(); err != nil {
		t.Fatal(err)
	}
	if err := n.eth.TxPool().Add([]*types.Transaction{n.tx(testKey, 1, &etnaTarget, 1<<32, nil)}, true)[0]; err != nil {
		t.Errorf("transaction pool: %v", err)
	}
}

func TestEtnaGivenList(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	var (
		first  = n.tx(goldenTouchKey, 0, &etnaTarget, 21_000, nil)
		second = n.tx(testKey, 0, &etnaTarget, 21_000, nil)
		third  = n.tx(testKey, 1, &etnaTarget, 21_000, nil)
		blob   = types.MustSignNewTx(testKey, types.LatestSigner(n.conf), &types.BlobTx{BlobHashes: []common.Hash{{1}}})
		// Too large for the block, though it pays for its calldata.
		large = n.tx(testKey, 1, &etnaTarget, 5_000_000, make([]byte, params.EtnaMaxBlockBytes))
		// More gas than the block has.
		greedy = n.tx(goldenTouchKey, 1, &etnaTarget, etnaTestGas+1, nil)
		// Signed for another chain, its sender can't be recovered.
		foreign = types.MustSignNewTx(testKey, types.LatestSignerForChainID(common.Big1), &types.AccessListTx{ChainID: common.Big1, Gas: 21_000})
	)
	envelope := n.mustBuild(n.attributes(etnaTestTime, foreign, first, blob, first, second, large, greedy, third))
	block := n.extend(envelope)

	var have []common.Hash
	for _, tx := range block.Transactions() {
		have = append(have, tx.Hash())
	}
	want := []common.Hash{first.Hash(), second.Hash(), third.Hash()}
	if len(have) != len(want) || have[0] != want[0] || have[1] != want[1] || have[2] != want[2] {
		t.Errorf("block has transactions %v, want %v", have, want)
	}
}

// etnaBlockBytes measures what the byte limit of an Etna block applies to,
// independently of the builder.
func etnaBlockBytes(t *testing.T, block *types.Block) int {
	t.Helper()
	txs := make([][]byte, 0)
	for _, tx := range block.Transactions() {
		enc, err := tx.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		txs = append(txs, enc)
	}
	enc, err := rlp.EncodeToBytes([]any{block.Header(), txs})
	if err != nil {
		t.Fatal(err)
	}
	return len(enc)
}

// TestEtnaByteLimit fills blocks up to the last byte: with the largest transaction
// that still fits the block has exactly the maximum size, with one more byte the
// transaction is left out.
func TestEtnaByteLimit(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	build := func(size int, others ...*types.Transaction) *types.Block {
		tx := n.tx(testKey, 0, &etnaTarget, 10_000_000, bytes.Repeat([]byte{1}, size))
		envelope := n.mustBuild(n.attributes(etnaTestTime, append([]*types.Transaction{tx}, others...)...))
		if status, err := n.newPayload(*envelope.ExecutionPayload); err != nil || status.Status != engine.VALID {
			t.Fatalf("newPayloadV5: %+v (%v), error %v", status, validationError(status), err)
		}
		block, err := engine.ExecutableDataToBlock(*envelope.ExecutionPayload, nil, &etnaRoot, [][]byte{})
		if err != nil {
			t.Fatal(err)
		}
		return block
	}
	const limit = 124_000
	fits := 100_000 + limit - etnaBlockBytes(t, build(100_000))

	block := build(fits)
	if len(block.Transactions()) != 1 {
		t.Fatalf("the block with %d bytes of calldata has no transaction", fits)
	}
	if size := etnaBlockBytes(t, block); size != limit {
		t.Errorf("block size = %d, want %d", size, limit)
	}
	// Only its gas used makes the header too long for this one, so it has been
	// executed when it turns out not to fit. The next one uses the same nonce.
	next := n.tx(testKey, 0, &etnaTarget, 21_000, nil)
	if block := build(fits+1, next); len(block.Transactions()) != 1 || block.Transactions()[0].Hash() != next.Hash() {
		t.Errorf("block with %d transactions and %d bytes, want only the one that fits", len(block.Transactions()), etnaBlockBytes(t, block))
	}
}

func TestEtnaPoolBuild(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	// Move the pool to the Etna rules first.
	n.extend(n.mustBuild(n.attributes(etnaTestTime)))

	pooled := []*types.Transaction{
		n.tx(testKey, 0, &etnaTarget, 21_000, nil),
		n.tx(testKey, 1, &etnaTarget, 21_000, nil),
		n.tx(goldenTouchKey, 0, &etnaTarget, 21_000, nil),
	}
	for i, err := range n.eth.TxPool().Add(pooled, true) {
		if err != nil {
			t.Fatalf("pool rejects transaction %d: %v", i, err)
		}
	}
	attrs := n.attributes(etnaTestTime + 1)
	attrs.BlockMetadata.TxList = nil
	envelope := n.mustBuild(attrs)
	if have := len(envelope.ExecutionPayload.Transactions); have != len(pooled) {
		t.Fatalf("block has %d transactions, want %d", have, len(pooled))
	}
	// An empty list is not a missing one, and the payload ids differ.
	given := n.mustBuild(n.attributes(etnaTestTime + 1))
	if have := len(given.ExecutionPayload.Transactions); have != 0 {
		t.Fatalf("block from an empty list has %d transactions", have)
	}
	// The lists for proposers include the golden touch account as well.
	lists, err := n.eth.Miner().BuildTransactionsLists(etnaCoinbase, big.NewInt(10_000_000), etnaTestGas, 100_000, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 1 || len(lists[0].TxList) != len(pooled) {
		t.Fatalf("transactions lists = %+v, want one with %d transactions", lists, len(pooled))
	}
	n.extend(envelope)
}

// TestTxPoolContentLocals checks that a proposer can leave out the local accounts. The
// Go client sends null then.
func TestTxPoolContentLocals(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	tx := n.tx(testKey, 0, &etnaTarget, 21_000, nil)
	if err := n.eth.TxPool().Add([]*types.Transaction{tx}, true)[0]; err != nil {
		t.Fatal(err)
	}
	for name, locals := range map[string][]string{"null": nil, "empty": {}, "one": {testAddr.Hex()}} {
		for method, minTip := range map[string][]any{
			"taikoAuth_txPoolContent":           nil,
			"taikoAuth_txPoolContentWithMinTip": {uint64(1)},
		} {
			args := append([]any{etnaCoinbase, big.NewInt(10_000_000), uint64(etnaTestGas), uint64(100_000), locals, uint64(1)}, minTip...)
			var lists []*miner.PreBuiltTxList
			if err := n.rpc.Call(&lists, method, args...); err != nil {
				t.Errorf("%s, %s locals: %v", method, name, err)
			} else if len(lists) != 1 || len(lists[0].TxList) != 1 || lists[0].TxList[0].Hash() != tx.Hash() {
				t.Errorf("%s, %s locals: lists = %+v, want one with the pooled transaction", method, name, lists)
			}
		}
	}
}

// TestEtnaAccessListBound covers the EIP-7928 limit of one item per 2000 gas. A block
// from a given list is built past it, import rejects that block, and a block from the
// pool is not built at all.
func TestEtnaAccessListBound(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	attributes := func(gasLimit uint64) *engine.PayloadAttributes {
		attrs := n.attributes(etnaTestTime)
		attrs.TargetGasLimit, attrs.BlockMetadata.GasLimit = &gasLimit, gasLimit
		return attrs
	}
	var items uint64
	for _, account := range decodeAccessList(t, n.mustBuild(attributes(etnaTestGas))) {
		items += 1 + uint64(len(account.StorageChanges)+len(account.StorageReads))
	}
	atBound := n.mustBuild(attributes(items * 2000))
	if status, err := n.newPayload(*atBound.ExecutionPayload); err != nil || status.Status != engine.VALID {
		t.Errorf("block at the bound: %+v (%v), error %v", status, validationError(status), err)
	}
	over := n.mustBuild(attributes(items*2000 - 1))
	if status, err := n.newPayload(*over.ExecutionPayload); err != nil || status.Status != engine.INVALID {
		t.Errorf("block past the bound: %+v, error %v, want INVALID", status, err)
	}
	attrs := attributes(items*2000 - 1)
	attrs.BlockMetadata.TxList = nil
	if _, err := n.build(attrs); errorCode(err) != -32603 {
		t.Errorf("pool build past the bound: error %v, want code -32603", err)
	}
}

func TestEtnaPayloadAttributes(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	for _, tt := range []struct {
		name string
		edit func(*engine.PayloadAttributes)
		code int
	}{
		{"before the fork", func(a *engine.PayloadAttributes) { a.Timestamp-- }, -38005},
		{"no withdrawals", func(a *engine.PayloadAttributes) { a.Withdrawals = nil }, -38003},
		{"no beacon root", func(a *engine.PayloadAttributes) { a.BeaconRoot = nil }, -38003},
		{"no slot number", func(a *engine.PayloadAttributes) { a.SlotNumber = nil }, -38003},
		{"metadata timestamp", func(a *engine.PayloadAttributes) { a.BlockMetadata.Timestamp++ }, -32602},
		{"zero beacon root", func(a *engine.PayloadAttributes) { a.BeaconRoot = new(common.Hash) }, -32602},
		{"anchor transaction", func(a *engine.PayloadAttributes) { a.AnchorTransaction = []byte{} }, -32602},
		{"withdrawal", func(a *engine.PayloadAttributes) { a.Withdrawals = []*types.Withdrawal{{}} }, -32602},
		{"short extraData", func(a *engine.PayloadAttributes) { a.BlockMetadata.ExtraData = a.BlockMetadata.ExtraData[:28] }, -32602},
		{"base fee share", func(a *engine.PayloadAttributes) { a.BlockMetadata.ExtraData[0] = 99 }, -32602},
		{"no target gas limit", func(a *engine.PayloadAttributes) { a.TargetGasLimit = nil }, -32602},
		{"other target gas limit", func(a *engine.PayloadAttributes) { a.BlockMetadata.GasLimit++ }, -32602},
		{"undecodable list", func(a *engine.PayloadAttributes) { a.BlockMetadata.TxList = []byte{0xc1} }, -32602},
		{"trailing bytes after the list", func(a *engine.PayloadAttributes) { a.BlockMetadata.TxList = []byte{0xc0, 0xc0} }, -32602},
		{"empty list bytes", func(a *engine.PayloadAttributes) { a.BlockMetadata.TxList = []byte{} }, -32602},
		{"wide base fee", func(a *engine.PayloadAttributes) { a.BaseFeePerGas = new(big.Int).Lsh(common.Big1, 64) }, -32602},
		{"slot number", func(a *engine.PayloadAttributes) { *a.SlotNumber++ }, -38003},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attrs := n.attributes(etnaTestTime)
			tt.edit(attrs)
			if _, err := n.build(attrs); errorCode(err) != tt.code {
				t.Errorf("error %v, want code %d", err, tt.code)
			}
		})
	}
	// The attributes that all cases start from are fine.
	envelope := n.mustBuild(n.attributes(etnaTestTime))
	n.extend(envelope)

	// Time may stand still but not go back.
	n.extend(n.mustBuild(n.attributes(etnaTestTime + 5)))
	if _, err := n.build(n.attributes(etnaTestTime + 4)); errorCode(err) != -38003 {
		t.Errorf("timestamp before the head: error %v, want code -38003", err)
	}
}

func TestEtnaEngineVersions(t *testing.T) {
	var (
		n   = startEtnaNode(t, etnaTestGenesis(nil))
		ctx = context.Background()
		at  = func(hash common.Hash) engine.ForkchoiceStateV1 { return engine.ForkchoiceStateV1{HeadBlockHash: hash} }
		gen = n.head().Hash()
	)
	unzen := n.unzenPayload(etnaTestTime-1, 3)
	etna := n.mustBuild(n.attributes(etnaTestTime))

	// Every version refuses the payloads of the other side.
	if _, err := n.api.ForkchoiceUpdatedV2(ctx, at(gen), n.attributes(etnaTestTime)); errorCode(err) != -38005 {
		t.Errorf("forkchoiceUpdatedV2 with Etna attributes: error %v, want -38005", err)
	}
	poolBuild := n.attributes(etnaTestTime)
	poolBuild.BlockMetadata.TxList = nil
	if _, err := n.api.ForkchoiceUpdatedV2(ctx, at(gen), poolBuild); errorCode(err) != -38005 {
		t.Errorf("forkchoiceUpdatedV2 with Etna attributes and no list: error %v, want -38005", err)
	}
	if _, err := n.api.NewPayloadV2(ctx, *etna.ExecutionPayload); errorCode(err) != -38005 {
		t.Errorf("newPayloadV2 with an Etna payload: error %v, want -38005", err)
	}
	if _, err := n.api.NewPayloadV5(ctx, *unzen, []common.Hash{}, &etnaRoot, []hexutil.Bytes{}); err == nil {
		t.Error("newPayloadV5 accepts an Unzen payload")
	}
	resp, err := n.api.ForkchoiceUpdatedV4(ctx, at(gen), n.attributes(etnaTestTime), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.api.GetPayloadV2(*resp.PayloadID); errorCode(err) != -38005 {
		t.Errorf("getPayloadV2 of an Etna payload: error %v, want -38005", err)
	}
	if _, err := n.api.GetPayloadV6(engine.PayloadID{2}); errorCode(err) != -38001 {
		t.Errorf("getPayloadV6 of an unknown payload: error %v, want -38001", err)
	}
	// Without attributes both versions move the head on both sides of the fork.
	n.extend(etna)
	for _, hash := range []common.Hash{gen, etna.ExecutionPayload.BlockHash} {
		if resp, err := n.api.ForkchoiceUpdatedV4(ctx, at(hash), nil, nil); err != nil || resp.PayloadStatus.Status != engine.VALID {
			t.Errorf("forkchoiceUpdatedV4: %+v, error %v", resp, err)
		}
		if n.head().Hash() != hash {
			t.Errorf("head = %v, want %v", n.head().Hash(), hash)
		}
	}
	// The list stays a required field before Etna.
	attrs := n.attributes(etnaTestTime - 1)
	attrs.BlockMetadata.TxList = nil
	if _, err := n.api.ForkchoiceUpdatedV2(ctx, at(gen), attrs); errorCode(err) != -32602 {
		t.Errorf("Unzen attributes without a list: error %v, want -32602", err)
	}
}

func TestEtnaNewPayload(t *testing.T) {
	var (
		n     = startEtnaNode(t, etnaTestGenesis(nil))
		ctx   = context.Background()
		valid = *n.mustBuild(n.attributes(etnaTestTime, n.tx(testKey, 0, &etnaTarget, 21_000, nil))).ExecutionPayload
		one   = uint64(1)
	)
	// Requests that no Etna block can make valid.
	for _, tt := range []struct {
		name string
		call func(data engine.ExecutableData) error
	}{
		{"zero beacon root", func(data engine.ExecutableData) error {
			_, err := n.api.NewPayloadV5(ctx, data, []common.Hash{}, new(common.Hash), []hexutil.Bytes{})
			return err
		}},
		{"blob hash", func(data engine.ExecutableData) error {
			_, err := n.api.NewPayloadV5(ctx, data, []common.Hash{{1}}, &etnaRoot, []hexutil.Bytes{})
			return err
		}},
		{"request", func(data engine.ExecutableData) error {
			_, err := n.api.NewPayloadV5(ctx, data, []common.Hash{}, &etnaRoot, []hexutil.Bytes{{1, 2}})
			return err
		}},
		{"withdrawal", func(data engine.ExecutableData) error {
			data.Withdrawals = []*types.Withdrawal{{}}
			_, err := n.newPayload(data)
			return err
		}},
		{"blob gas used", func(data engine.ExecutableData) error {
			data.BlobGasUsed = &one
			_, err := n.newPayload(data)
			return err
		}},
		{"excess blob gas", func(data engine.ExecutableData) error {
			data.ExcessBlobGas = &one
			_, err := n.newPayload(data)
			return err
		}},
		{"no access list", func(data engine.ExecutableData) error {
			data.BlockAccessList = nil
			_, err := n.newPayload(data)
			return err
		}},
		{"no slot number", func(data engine.ExecutableData) error {
			data.SlotNumber = nil
			_, err := n.newPayload(data)
			return err
		}},
	} {
		if err := tt.call(valid); errorCode(err) != -32602 {
			t.Errorf("%s: error %v, want code -32602", tt.name, err)
		}
	}
	// Blocks with a matching hash that break an Etna rule.
	for _, tt := range []struct {
		name string
		edit func(data *engine.ExecutableData)
	}{
		{"short extraData", func(data *engine.ExecutableData) { data.ExtraData = data.ExtraData[:28] }},
		{"base fee share", func(data *engine.ExecutableData) { data.ExtraData = append([]byte{99}, data.ExtraData[1:]...) }},
		{"slot number", func(data *engine.ExecutableData) { slot := *data.SlotNumber + 1; data.SlotNumber = &slot }},
		{"base fee", func(data *engine.ExecutableData) {
			data.BaseFeePerGas = new(big.Int).Add(data.BaseFeePerGas, common.Big1)
		}},
		{"state root", func(data *engine.ExecutableData) { data.StateRoot[0]++ }},
		{"receipts root", func(data *engine.ExecutableData) { data.ReceiptsRoot[0]++ }},
		{"gas used", func(data *engine.ExecutableData) { data.GasUsed++ }},
		{"timestamp of the parent", func(data *engine.ExecutableData) { data.Timestamp = n.head().Time }},
		{"empty access list", func(data *engine.ExecutableData) { data.BlockAccessList = []byte{0xc0} }},
		{"dropped transaction", func(data *engine.ExecutableData) { data.Transactions = [][]byte{} }},
		{"generation", func(data *engine.ExecutableData) { data.ExtraData = etnaExtra(2, 5) }},
	} {
		data := valid
		tt.edit(&data)
		block, err := engine.ExecutableDataToBlockNoHash(data, nil, &etnaRoot, [][]byte{})
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		data.BlockHash = block.Hash()
		status, err := n.newPayload(data)
		if tt.name == "timestamp of the parent" {
			// This one is not an Etna block any more.
			if errorCode(err) != -38005 {
				t.Errorf("%s: error %v, want code -38005", tt.name, err)
			}
			continue
		}
		if err != nil || status.Status != engine.INVALID {
			t.Errorf("%s: status %+v, error %v, want INVALID", tt.name, status, err)
		}
	}
	// A hash that does not match has no valid ancestor either.
	data := valid
	data.BlockHash[0]++
	if status, err := n.newPayload(data); err != nil || status.Status != engine.INVALID || status.LatestValidHash != nil {
		t.Errorf("block hash: status %+v, error %v", status, err)
	}
	if status, err := n.newPayload(valid); err != nil || status.Status != engine.VALID {
		t.Errorf("valid payload: status %+v (%v), error %v", status, validationError(status), err)
	}
}

// TestEtnaInvalidFirstBlock checks that a bad first Etna block does not condemn the
// Unzen chain below it, whose blocks have a difficulty.
func TestEtnaInvalidFirstBlock(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	n.extendUnzen(n.unzenPayload(etnaTestTime-1, 3))
	parent := n.head()
	if parent.Difficulty.Sign() == 0 {
		t.Fatal("the Unzen parent has no difficulty")
	}
	attrs := n.attributes(etnaTestTime)
	attrs.BaseFeePerGas = new(big.Int).Add(attrs.BaseFeePerGas, common.Big1)
	bad := *n.mustBuild(attrs).ExecutionPayload

	for _, name := range []string{"first import", "second import"} {
		status, err := n.newPayload(bad)
		if err != nil || status.Status != engine.INVALID {
			t.Fatalf("%s: status %+v, error %v, want INVALID", name, status, err)
		}
		if status.LatestValidHash == nil || *status.LatestValidHash != parent.Hash() {
			t.Errorf("%s: latest valid hash = %v, want %v", name, status.LatestValidHash, parent.Hash())
		}
	}
	// The good block has the same payload id, which does not cover the base fee.
	n.extend(n.mustBuild(n.attributes(etnaTestTime)))
}

// TestNextBaseFeeRPC checks that eth_baseFee returns the base fee of the next block.
func TestNextBaseFeeRPC(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	for i, timestamp := range []uint64{
		etnaTestTime - 9, etnaTestTime - 6, etnaTestTime - 5,
		etnaTestTime, etnaTestTime + 1, etnaTestTime + 6,
	} {
		var have hexutil.Big
		if err := n.rpc.Call(&have, "eth_baseFee"); err != nil {
			t.Fatal(err)
		}
		if timestamp < etnaTestTime {
			n.extendUnzen(n.unzenPayload(timestamp, byte(i+1)))
		} else {
			n.extend(n.mustBuild(n.attributes(timestamp)))
		}
		// The node cannot know that the next block is the first one of Etna.
		if want := n.head().BaseFee; timestamp != etnaTestTime && have.ToInt().Cmp(want) != 0 {
			t.Errorf("eth_baseFee before block %d = %v, want %v", n.head().Number, have.ToInt(), want)
		}
	}
}

func TestEtnaRPC(t *testing.T) {
	n := startEtnaNode(t, etnaTestGenesis(nil))
	// Another node builds the Unzen blocks, so that this one has no record of their
	// proposals and searches the chain for them.
	builder := startEtnaNode(t, etnaTestGenesis(nil))
	for i, proposal := range []byte{3, 4} {
		unzen := builder.unzenPayload(etnaTestTime-2+uint64(i), proposal)
		builder.extendUnzen(unzen)
		n.extendUnzen(unzen)
	}
	n.extend(n.mustBuild(n.attributes(etnaTestTime, n.tx(testKey, 0, &etnaTarget, 21_000, nil))))
	n.extend(n.mustBuild(n.attributes(etnaTestTime + 1)))

	var staking *common.Address
	if err := n.rpc.Call(&staking, "taikoAuth_etnaStakingAddress"); err != nil || staking == nil || *staking != etnaStaking {
		t.Errorf("taikoAuth_etnaStakingAddress = %v, error %v, want %v", staking, err, etnaStaking)
	}
	// The lookup of a proposal skips the Etna blocks above it.
	for proposal, block := range map[int64]uint64{3: 1, 4: 2} {
		var have hexutil.Big
		if err := n.rpc.Call(&have, "taikoAuth_lastBlockIDByBatchID", hexutil.EncodeBig(big.NewInt(proposal))); err != nil {
			t.Errorf("taikoAuth_lastBlockIDByBatchID(%d): %v", proposal, err)
		} else if have.ToInt().Uint64() != block {
			t.Errorf("taikoAuth_lastBlockIDByBatchID(%d) = %v, want %d", proposal, have.ToInt(), block)
		}
	}
	// A block simulated on an Etna parent continues its beacon root and extraData.
	var blocks []struct {
		Root      *common.Hash   `json:"parentBeaconBlockRoot"`
		ExtraData hexutil.Bytes  `json:"extraData"`
		Slot      hexutil.Uint64 `json:"slotNumber"`
		Number    hexutil.Uint64 `json:"number"`
	}
	calls := map[string]any{"blockStateCalls": []any{map[string]any{"blockOverrides": map[string]any{"number": "0x6"}}}}
	if err := n.rpc.Call(&blocks, "eth_simulateV1", calls, "latest"); err != nil {
		t.Fatalf("eth_simulateV1: %v", err)
	}
	if len(blocks) != 2 {
		t.Fatalf("%d simulated blocks, want 2", len(blocks))
	}
	for _, block := range blocks {
		if block.Root == nil || *block.Root != etnaRoot || !bytes.Equal(block.ExtraData, etnaExtra(1, 5)) || block.Slot != block.Number {
			t.Errorf("simulated block = %+v", block)
		}
	}
	// There is no beacon root for a pending block, calls on it run on the head.
	var pending any
	if err := n.rpc.Call(&pending, "eth_getBlockByNumber", "pending", false); err != nil || pending != nil {
		t.Errorf("pending block = %v, error %v, want null", pending, err)
	}
	var estimate hexutil.Uint64
	call := map[string]any{"from": testAddr, "to": etnaTarget}
	if err := n.rpc.Call(&estimate, "eth_estimateGas", call, "pending"); err != nil || estimate == 0 {
		t.Errorf("eth_estimateGas = %d, error %v", estimate, err)
	}
	// The execution witness covers the block-start call, also when it is replayed.
	var witness any
	if err := n.rpc.Call(&witness, "debug_executionWitness", "0x3"); err != nil {
		t.Errorf("debug_executionWitness: %v", err)
	}
}
