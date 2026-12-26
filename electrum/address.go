package electrum

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
)

const (
	cashAddrPrefix      = "bitcoincash"
	cashAddrCharset     = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"
	cashAddrChecksumLen = 8
)

// ErrInvalidCashAddr is returned for an address that is neither a legacy address nor a valid mainnet CashAddr.
var ErrInvalidCashAddr = errors.New("invalid CashAddr")

// AddressToElectrumScriptHash converts valid bitcoin address to electrum scriptHash sha256 encoded, reversed and encoded in hex
// https://electrumx.readthedocs.io/en/latest/protocol-basics.html#script-hashes
//
// It accepts legacy addresses and mainnet CashAddr addresses, with or without the "bitcoincash:" prefix.
// Bitcoin segwit addresses (bc1...) are rejected, because they do not exist on Bitcoin Cash.
// A token-aware CashAddr (z... or r...) has the same script hash as its plain form (q... or p...).
func AddressToElectrumScriptHash(addressStr string) (string, error) {
	script, err := addressToScript(addressStr)
	if err != nil {
		return "", err
	}

	hashSum := sha256.Sum256(script)

	for i, j := 0, len(hashSum)-1; i < j; i, j = i+1, j-1 {
		hashSum[i], hashSum[j] = hashSum[j], hashSum[i]
	}

	return hex.EncodeToString(hashSum[:]), nil
}

// addressToScript returns the locking script that a legacy or CashAddr address stands for.
func addressToScript(addressStr string) ([]byte, error) {
	address, legacyErr := btcutil.DecodeAddress(addressStr, &chaincfg.MainNetParams)
	if legacyErr == nil {
		switch address.(type) {
		case *btcutil.AddressPubKeyHash, *btcutil.AddressScriptHash, *btcutil.AddressPubKey:
		default: // bc1...
			return nil, fmt.Errorf("%w: segwit addresses do not exist on Bitcoin Cash", ErrInvalidCashAddr)
		}
		return txscript.PayToAddrScript(address)
	}
	script, err := cashAddrToScript(addressStr)
	if err != nil {
		return nil, fmt.Errorf("%w (as a legacy address: %w)", err, legacyErr)
	}
	return script, nil
}

// cashAddrToScript decodes a mainnet CashAddr and returns its locking script.
// https://github.com/bitcoincashorg/bitcoincash.org/blob/master/spec/cashaddr.md
// https://github.com/cashtokens/cashtokens#cashaddress-token-support
func cashAddrToScript(addressStr string) ([]byte, error) {
	lower := strings.ToLower(addressStr)
	if addressStr != lower && addressStr != strings.ToUpper(addressStr) {
		return nil, fmt.Errorf("%w: mixed upper and lower case", ErrInvalidCashAddr)
	}

	payload := lower
	if prefix, rest, found := strings.Cut(lower, ":"); found {
		if prefix != cashAddrPrefix {
			return nil, fmt.Errorf("%w: prefix %q is not %q", ErrInvalidCashAddr, prefix, cashAddrPrefix)
		}
		payload = rest
	}
	if len(payload) <= cashAddrChecksumLen {
		return nil, fmt.Errorf("%w: too short", ErrInvalidCashAddr)
	}

	values := make([]byte, len(payload))
	for i := range len(payload) {
		v := strings.IndexByte(cashAddrCharset, payload[i])
		if v < 0 {
			return nil, fmt.Errorf("%w: character %q", ErrInvalidCashAddr, payload[i])
		}
		values[i] = byte(v)
	}
	if !cashAddrChecksumValid(values) {
		return nil, fmt.Errorf("%w: checksum mismatch", ErrInvalidCashAddr)
	}

	// Regroup the 5-bit values into bytes. What is left over must be zero padding.
	var data []byte
	var acc, bits uint
	for _, v := range values[:len(values)-cashAddrChecksumLen] {
		acc = acc<<5 | uint(v)
		bits += 5
		if bits >= 8 {
			bits -= 8
			data = append(data, byte(acc>>bits))
			acc &= 1<<bits - 1
		}
	}
	if bits >= 5 || acc != 0 {
		return nil, fmt.Errorf("%w: padding", ErrInvalidCashAddr)
	}

	// The version byte holds the address type (upper five bits) and the hash size (lower three bits).
	typ, size, hash := data[0]>>3, data[0]&7, data[1:]
	switch {
	case (typ == 0 || typ == 2) && size == 0 && len(hash) == 20: // P2PKH, plain or token-aware
		return txscript.NewScriptBuilder().AddOp(txscript.OP_DUP).AddOp(txscript.OP_HASH160).
			AddData(hash).AddOp(txscript.OP_EQUALVERIFY).AddOp(txscript.OP_CHECKSIG).Script()
	case (typ == 1 || typ == 3) && size == 0 && len(hash) == 20: // P2SH, plain or token-aware
		return txscript.NewScriptBuilder().AddOp(txscript.OP_HASH160).
			AddData(hash).AddOp(txscript.OP_EQUAL).Script()
	case (typ == 1 || typ == 3) && size == 3 && len(hash) == 32: // P2SH32, plain or token-aware
		return txscript.NewScriptBuilder().AddOp(txscript.OP_HASH256).
			AddData(hash).AddOp(txscript.OP_EQUAL).Script()
	}
	return nil, fmt.Errorf("%w: version byte %d with a %d-byte hash", ErrInvalidCashAddr, data[0], len(hash))
}

// cashAddrChecksumValid checks the 40-bit BCH code over the prefix and the 5-bit values, checksum included.
func cashAddrChecksumValid(values []byte) bool {
	c := uint64(1)
	update := func(d byte) {
		c0 := c >> 35
		c = (c&0x07ffffffff)<<5 ^ uint64(d)
		for i, g := range [5]uint64{0x98f2bc8e61, 0x79b76d99e2, 0xf33e5fb3c4, 0xae2eabe2a8, 0x1e4f43e470} {
			if c0>>i&1 == 1 {
				c ^= g
			}
		}
	}
	for i := range len(cashAddrPrefix) {
		update(cashAddrPrefix[i] & 0x1f)
	}
	update(0) // the separator
	for _, v := range values {
		update(v)
	}
	return c == 1
}
