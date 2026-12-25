package core

import (
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
)

// SetBasefeeSharingPctg copies the base fee share that header grants the
// coinbase into msg. TransactionToMessage does not see the header, so every
// caller that executes a block's transactions has to do this itself. Etna needs
// no share, the state transition grants the coinbase the whole base fee.
func SetBasefeeSharingPctg(msg *Message, config *params.ChainConfig, header *types.Header) {
	if config.IsShasta(header.Time) {
		msg.BasefeeSharingPctg = DecodeShastaBasefeeSharingPctg(header.Extra)
	} else if config.IsOntake(header.Number) {
		msg.BasefeeSharingPctg = DecodeOntakeExtraData(header.Extra)
	}
}
