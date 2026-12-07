package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
)

// DecodeEncryptionKey reads a 32-byte key from its text form: 64
// hexadecimal characters, or base64 (standard or URL alphabet, with or
// without padding: 44 or 43 characters). The length chooses the encoding,
// so no value has two readings: 64 characters are hexadecimal or refused,
// never taken as base64 of a longer key. Deploy platforms differ in what
// they can generate; both forms carry the same 256 bits.
func DecodeEncryptionKey(raw string) ([]byte, error) {
	invalid := errors.New("an encryption key is 32 bytes as 64 hexadecimal characters or as base64")
	var key []byte
	var err error
	switch len(raw) {
	case 64:
		key, err = hex.DecodeString(raw)
	case 44:
		if key, err = base64.StdEncoding.DecodeString(raw); err != nil {
			key, err = base64.URLEncoding.DecodeString(raw)
		}
	case 43:
		if key, err = base64.RawStdEncoding.DecodeString(raw); err != nil {
			key, err = base64.RawURLEncoding.DecodeString(raw)
		}
	default:
		return nil, invalid
	}
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, invalid
	}
	return key, nil
}
