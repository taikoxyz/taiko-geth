package params

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
)

// To make taiko-geth compatible with the op-service library, we need to define the following constants and functions.
type ProtocolVersion [32]byte
type ProtocolVersionComparison int

func (p ProtocolVersion) String() string {
	return ""
}

func (p ProtocolVersion) Compare(other ProtocolVersion) (cmp ProtocolVersionComparison) {
	return 0
}

type ProtocolVersionV0 struct {
	Build                           [8]byte
	Major, Minor, Patch, PreRelease uint32
}

func (v ProtocolVersionV0) Encode() (out ProtocolVersion) {
	copy(out[8:16], v.Build[:])
	binary.BigEndian.PutUint32(out[16:20], v.Major)
	binary.BigEndian.PutUint32(out[20:24], v.Minor)
	binary.BigEndian.PutUint32(out[24:28], v.Patch)
	binary.BigEndian.PutUint32(out[28:32], v.PreRelease)
	return
}

func u64(val uint64) *uint64 { return &val }

// Network IDs
var (
	TaikoMainnetNetworkID  = big.NewInt(167000)
	TaikoInternalNetworkID = big.NewInt(167001)
	TaikoHoodiNetworkID    = big.NewInt(167013)
)

var networkIDToChainConfig = map[*big.Int]*ChainConfig{
	TaikoMainnetNetworkID:      TaikoChainConfig,
	TaikoInternalNetworkID:     TaikoChainConfig,
	TaikoHoodiNetworkID:        TaikoChainConfig,
	MainnetChainConfig.ChainID: MainnetChainConfig,
	SepoliaChainConfig.ChainID: SepoliaChainConfig,
	TestChainConfig.ChainID:    TestChainConfig,
	NonActivatedConfig.ChainID: NonActivatedConfig,
}

func NetworkIDToChainConfigOrDefault(networkID *big.Int) *ChainConfig {
	if config, ok := networkIDToChainConfig[networkID]; ok {
		return config
	}

	return AllEthashProtocolChanges
}

// IsPostMergeHeader reports whether a header with the given difficulty is past
// the merge, for deriving its fork rules. Upstream treats a non-zero difficulty
// as pre-merge, but every Taiko block is post-merge and Unzen stores the block
// zk gas in the difficulty field, so on Taiko the difficulty is not consulted.
func (c *ChainConfig) IsPostMergeHeader(difficulty *big.Int) bool {
	return c.Taiko || difficulty.Sign() == 0
}

// HasAnchorTx reports whether the first transaction of a block at the given time
// is the anchor transaction, with the privileges that come with it. Etna blocks
// have none.
func (c *ChainConfig) HasAnchorTx(time uint64) bool {
	return c.Taiko && !c.IsEtna(time)
}

// HasZkGas reports whether blocks at the given time are metered in zk gas and
// store it in their difficulty. Only Unzen blocks are, Etna drops the meter.
func (c *ChainConfig) HasZkGas(time uint64) bool {
	return c.IsUnzen(time) && !c.IsEtna(time)
}

// Layout of the extraData of an Etna block:
// base fee share (1) | generation (6) | anchor block number (6) | miss bitmap (16).
const (
	EtnaExtraDataLen = 29

	// EtnaBasefeeSharingPctg is the only base fee share an Etna block may
	// declare: the coinbase receives the whole base fee.
	EtnaBasefeeSharingPctg = 100

	etnaGenerationOffset = 1
	etnaMissBitmapOffset = 13
)

const (
	// EtnaMaxBlockBytes bounds rlp([header, [tx...]]) of an Etna block, with
	// every transaction in it as the byte string of its EIP-2718 encoding, so
	// that the block fits into the space one proposal has. Only building
	// enforces it.
	EtnaMaxBlockBytes = 124_000

	// EtnaBlockStartGas is the gas of the staking call at the start of every
	// Etna block, shared by execution and state gas.
	EtnaBlockStartGas uint64 = 40_000_000
)

// etnaBlockStartSelector is the selector of onBlockStart(uint48,uint128).
var etnaBlockStartSelector = [4]byte{0xea, 0x98, 0x75, 0x92}

// ValidateEtnaExtraData checks the parts of an Etna block's extraData that the
// execution layer is responsible for: its length and the fixed base fee share.
func ValidateEtnaExtraData(extra []byte) error {
	if len(extra) != EtnaExtraDataLen {
		return fmt.Errorf("invalid Etna extra-data length: have %d, want %d", len(extra), EtnaExtraDataLen)
	}
	if extra[0] != EtnaBasefeeSharingPctg {
		return fmt.Errorf("invalid Etna base fee share: have %d, want %d", extra[0], EtnaBasefeeSharingPctg)
	}
	return nil
}

// EtnaBlockStartInput encodes the onBlockStart(generation, missBitmap) call an
// Etna block with the given extraData starts with.
func EtnaBlockStartInput(extra []byte) ([]byte, error) {
	if err := ValidateEtnaExtraData(extra); err != nil {
		return nil, err
	}
	input := make([]byte, 0, 68)
	input = append(input, etnaBlockStartSelector[:]...)
	input = append(input, common.LeftPadBytes(extra[etnaGenerationOffset:etnaGenerationOffset+6], 32)...)
	input = append(input, common.LeftPadBytes(extra[etnaMissBitmapOffset:EtnaExtraDataLen], 32)...)
	return input, nil
}

// EtnaStakingAddress returns the EtnaStaking proxy every Etna block of the chain
// calls first: the decimal chain id, zero padding, and a 10003 suffix. It returns
// false for the public networks, whose address is not decided yet.
func EtnaStakingAddress(chainID *big.Int) (common.Address, bool) {
	if chainID == nil || chainID.Cmp(TaikoMainnetNetworkID) == 0 || chainID.Cmp(TaikoHoodiNetworkID) == 0 {
		return common.Address{}, false
	}
	const suffix = "10003"
	prefix := chainID.String()
	if len(prefix)+len(suffix) > common.AddressLength*2 {
		return common.Address{}, false
	}
	padding := strings.Repeat("0", common.AddressLength*2-len(prefix)-len(suffix))
	return common.HexToAddress(prefix + padding + suffix), true
}

// checkEtnaSchedule rejects a configuration whose Etna blocks could not execute.
// Etna builds on the Amsterdam rules, so the two activate together, and it can
// only follow Unzen.
func (c *ChainConfig) checkEtnaSchedule() error {
	if !c.Taiko {
		if c.EtnaTime != nil {
			return errors.New("unsupported fork configuration: etnaTime is only valid on Taiko chains")
		}
		return nil
	}
	if !configTimestampEqual(c.EtnaTime, c.AmsterdamTime) {
		return fmt.Errorf("unsupported fork configuration: etnaTime (%s) and amsterdamTime (%s) must be equal",
			timestampString(c.EtnaTime), timestampString(c.AmsterdamTime))
	}
	if c.EtnaTime == nil {
		return nil
	}
	if c.UnzenTime == nil || *c.UnzenTime > *c.EtnaTime {
		return fmt.Errorf("unsupported fork ordering: unzenTime (%s) must not be after etnaTime (%d)",
			timestampString(c.UnzenTime), *c.EtnaTime)
	}
	if _, ok := EtnaStakingAddress(c.ChainID); !ok {
		return fmt.Errorf("unsupported fork configuration: Etna is scheduled on chain %v, which has no EtnaStaking proxy address", c.ChainID)
	}
	return nil
}

// timestampString formats an optional fork timestamp for error messages.
func timestampString(t *uint64) string {
	if t == nil {
		return "unset"
	}
	return fmt.Sprint(*t)
}

var TaikoChainConfig = &ChainConfig{
	ChainID:                 TaikoInternalNetworkID, // Use Internal Devnet network ID by default.
	HomesteadBlock:          common.Big0,
	EIP150Block:             common.Big0,
	EIP155Block:             common.Big0,
	EIP158Block:             common.Big0,
	ByzantiumBlock:          common.Big0,
	ConstantinopleBlock:     common.Big0,
	PetersburgBlock:         common.Big0,
	IstanbulBlock:           common.Big0,
	BerlinBlock:             common.Big0,
	LondonBlock:             common.Big0,
	ShanghaiTime:            u64(0),
	MergeNetsplitBlock:      nil,
	TerminalTotalDifficulty: common.Big0,
	Taiko:                   true,
	BlobScheduleConfig: &BlobScheduleConfig{
		Cancun: DefaultCancunBlobConfig,
		Prague: DefaultPragueBlobConfig,
		BPO1:   DefaultBPO1BlobConfig,
		BPO2:   DefaultBPO2BlobConfig,
	},
}
