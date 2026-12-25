package params

import (
	"bytes"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestEtnaStakingAddress(t *testing.T) {
	for _, tt := range []struct {
		chainID *big.Int
		want    string // empty if the chain has none
	}{
		{TaikoMainnetNetworkID, ""},
		{TaikoHoodiNetworkID, ""},
		{TaikoInternalNetworkID, "0x1670010000000000000000000000000000010003"},
		{big.NewInt(1), "0x1000000000000000000000000000000000010003"},
		{new(big.Int).SetUint64(1<<64 - 1), "0x1844674407370955161500000000000000010003"},
		{new(big.Int).Exp(big.NewInt(10), big.NewInt(35), nil), ""}, // no room for the suffix
	} {
		addr, ok := EtnaStakingAddress(tt.chainID)
		if ok != (tt.want != "") || (ok && addr != common.HexToAddress(tt.want)) {
			t.Errorf("chain %v: address %v, %v, want %q", tt.chainID, addr, ok, tt.want)
		}
	}
}

func TestEtnaBlockStartInput(t *testing.T) {
	extra := common.FromHex("64" + "010203040506" + "0708090a0b0c" + "101112131415161718191a1b1c1d1e1f")
	want := common.FromHex("ea987592" +
		"0000000000000000000000000000000000000000000000000000010203040506" +
		"00000000000000000000000000000000101112131415161718191a1b1c1d1e1f")

	have, err := EtnaBlockStartInput(extra)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(have, want) {
		t.Errorf("input = %x, want %x", have, want)
	}
	otherShare := append([]byte{99}, extra[1:]...)
	for _, invalid := range [][]byte{nil, extra[:28], append(extra[:29:29], 0), otherShare} {
		if _, err := EtnaBlockStartInput(invalid); err == nil {
			t.Errorf("extraData %x is accepted", invalid)
		}
	}
}

func TestEtnaSchedule(t *testing.T) {
	at := func(time uint64) *uint64 { return &time }
	for _, tt := range []struct {
		name                   string
		edit                   func(c *ChainConfig)
		unzen, amsterdam, etna *uint64
		err                    string // empty if the configuration is valid
	}{
		{name: "unscheduled", unzen: at(5)},
		{name: "after Unzen", unzen: at(5), amsterdam: at(9), etna: at(9)},
		{name: "together with Unzen", unzen: at(5), amsterdam: at(5), etna: at(5)},
		{name: "without Amsterdam", unzen: at(5), etna: at(9), err: "must be equal"},
		{name: "Amsterdam alone", unzen: at(5), amsterdam: at(9), err: "must be equal"},
		{name: "Amsterdam later", unzen: at(5), amsterdam: at(10), etna: at(9), err: "must be equal"},
		{name: "without Unzen", amsterdam: at(9), etna: at(9), err: "unzenTime (unset)"},
		{name: "before Unzen", unzen: at(10), amsterdam: at(9), etna: at(9), err: "unzenTime (10)"},
		{
			name: "chain without a staking address", unzen: at(5), amsterdam: at(9), etna: at(9), err: "no EtnaStaking proxy address",
			edit: func(c *ChainConfig) { c.ChainID = TaikoHoodiNetworkID },
		},
		{
			name: "not a Taiko chain", amsterdam: at(9), etna: at(9), err: "only valid on Taiko chains",
			edit: func(c *ChainConfig) { c.Taiko = false },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := *TaikoChainConfig
			config.ShanghaiTime, config.CancunTime, config.PragueTime, config.OsakaTime = at(5), at(5), at(5), at(5)
			config.UnzenTime, config.AmsterdamTime, config.EtnaTime = tt.unzen, tt.amsterdam, tt.etna
			if tt.edit != nil {
				tt.edit(&config)
			}
			err := config.CheckConfigForkOrder()
			if tt.err == "" && err != nil || tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)) {
				t.Errorf("error %v, want %q", err, tt.err)
			}
		})
	}
}

// TestEtnaEra pins which rules of the Unzen era end with it.
func TestEtnaEra(t *testing.T) {
	unzen, etna := uint64(5), uint64(9)
	config := &ChainConfig{Taiko: true, LondonBlock: common.Big0, UnzenTime: &unzen, EtnaTime: &etna}
	for _, tt := range []struct {
		time                     uint64
		isEtna, hasAnchor, hasZk bool
	}{
		{4, false, true, false},
		{5, false, true, true},
		{8, false, true, true},
		{9, true, false, false},
	} {
		if have := config.IsEtna(tt.time); have != tt.isEtna {
			t.Errorf("time %d: IsEtna = %v", tt.time, have)
		}
		if have := config.HasAnchorTx(tt.time); have != tt.hasAnchor {
			t.Errorf("time %d: HasAnchorTx = %v", tt.time, have)
		}
		if have := config.HasZkGas(tt.time); have != tt.hasZk {
			t.Errorf("time %d: HasZkGas = %v", tt.time, have)
		}
	}
	if (&ChainConfig{}).HasAnchorTx(0) {
		t.Error("a chain other than Taiko has anchor transactions")
	}
}
