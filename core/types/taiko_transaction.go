package types

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/rlp"
)

// DecodeTaikoTxList decodes an RLP list of transactions as a whole-list
// rlp.DecodeBytes into Transactions did before decoding began rejecting chain
// IDs and signature values wider than 256 bits. Such a transaction decodes
// without that check and keeps its list position, so a caller that assigns
// roles by position (the anchor at index 0) and drops transactions whose
// sender cannot be recovered builds the same block as before. Any other
// decoding error fails the whole list.
func DecodeTaikoTxList(b []byte) (Transactions, error) {
	r := bytes.NewReader(b)
	s := rlp.NewStream(r, uint64(len(b)))
	if _, err := s.List(); err != nil {
		return nil, err
	}
	txs := Transactions{}
	for {
		elem, err := s.Raw()
		if errors.Is(err, rlp.EOL) {
			break
		} else if err != nil {
			return nil, err
		}
		tx := new(Transaction)
		if err := rlp.DecodeBytes(elem, tx); err != nil {
			if !errors.Is(err, errOversizedSigValue) {
				return nil, err
			}
			if err := tx.decodeUnvalidated(elem); err != nil {
				return nil, err
			}
		}
		txs = append(txs, tx)
	}
	if err := s.ListEnd(); err != nil {
		return nil, err
	}
	if r.Len() > 0 {
		return nil, rlp.ErrMoreThanOneValue
	}
	return txs, nil
}

// DecodeEtnaTxList decodes the RLP transaction list an Etna block is built from.
// The list fails as a whole unless every element is a transaction in its
// consensus form whose fields have the width the reference client gives them, so
// that both clients reject the same lists.
func DecodeEtnaTxList(b []byte) (Transactions, error) {
	txs := Transactions{}
	if err := rlp.DecodeBytes(b, &txs); err != nil {
		return nil, err
	}
	for i, tx := range txs {
		if err := tx.checkFieldWidths(); err != nil {
			return nil, fmt.Errorf("transaction %d: %w", i, err)
		}
	}
	return txs, nil
}

// checkFieldWidths rejects the values that this package's integers can hold but
// the consensus encoding of a transaction cannot.
func (tx *Transaction) checkFieldWidths() error {
	v, _, _ := tx.RawSignatureValues()
	if tx.Type() == LegacyTxType {
		// Unprotected signatures have 27 or 28, protected ones 35 and up.
		if !v.IsUint64() || v.Uint64() >= 35 {
			if deriveChainId(v).BitLen() > 64 {
				return errors.New("chain id exceeds 64 bits")
			}
		} else if v.Uint64() != 27 && v.Uint64() != 28 {
			return ErrInvalidSig
		}
	} else {
		if v.BitLen() > 1 {
			return ErrInvalidYParity
		}
		if tx.ChainId().BitLen() > 64 {
			return errors.New("chain id exceeds 64 bits")
		}
	}
	if tx.GasFeeCap().BitLen() > 128 || tx.GasTipCap().BitLen() > 128 {
		return errors.New("fee exceeds 128 bits")
	}
	if tx.BlobGasFeeCap() != nil && tx.BlobGasFeeCap().BitLen() > 128 {
		return errors.New("blob fee exceeds 128 bits")
	}
	if tx.Value().BitLen() > 256 {
		return errors.New("value exceeds 256 bits")
	}
	if tx.BlobTxSidecar() != nil {
		return errors.New("transaction carries a blob sidecar")
	}
	return nil
}

// decodeUnvalidated decodes one RLP-encoded transaction like DecodeRLP, but
// without validateDecoded, recording the same size DecodeRLP would.
func (tx *Transaction) decodeUnvalidated(elem []byte) error {
	kind, content, rest, err := rlp.Split(elem)
	switch {
	case err != nil:
		return err
	case len(rest) > 0:
		return rlp.ErrMoreThanOneValue
	case kind == rlp.List:
		var inner LegacyTx
		if err := rlp.DecodeBytes(elem, &inner); err != nil {
			return err
		}
		tx.setDecoded(&inner, rlp.ListSize(uint64(len(content))))
		return nil
	case kind == rlp.Byte || len(content) <= 1:
		return errShortTypedTx
	}
	// The type switch of decodeTyped.
	var inner TxData
	switch content[0] {
	case AccessListTxType:
		inner = new(AccessListTx)
	case DynamicFeeTxType:
		inner = new(DynamicFeeTx)
	case BlobTxType:
		inner = new(BlobTx)
	case SetCodeTxType:
		inner = new(SetCodeTx)
	default:
		return ErrTxTypeNotSupported
	}
	if err := inner.decode(content[1:]); err != nil {
		return err
	}
	tx.setDecoded(inner, uint64(len(content)))
	return nil
}

func (tx *Transaction) MarkAsAnchor() error {
	return tx.inner.markAsAnchor()
}

func (tx *Transaction) IsAnchor() bool {
	return tx.inner.isAnchorTx()
}

func (tx *DynamicFeeTx) isAnchorTx() bool {
	return tx.isAnchor
}

func (tx *LegacyTx) isAnchorTx() bool {
	return false
}

func (tx *AccessListTx) isAnchorTx() bool {
	return false
}

func (tx *BlobTx) isAnchorTx() bool {
	return false
}

func (tx *SetCodeTx) isAnchorTx() bool {
	return false
}

func (tx *DynamicFeeTx) markAsAnchor() error {
	tx.isAnchor = true
	return nil
}

func (tx *LegacyTx) markAsAnchor() error {
	return ErrTxTypeNotSupported
}

func (tx *AccessListTx) markAsAnchor() error {
	return ErrTxTypeNotSupported
}

func (tx *BlobTx) markAsAnchor() error {
	return ErrTxTypeNotSupported
}

func (tx *SetCodeTx) markAsAnchor() error {
	return ErrTxTypeNotSupported
}
