package sso

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	_ "crypto/sha1" // #nosec G505 -- OAEP digest and MGF1 default of XML Encryption 1.0
	_ "crypto/sha256"
	"encoding/base64"
	"strings"

	"github.com/beevik/etree"

	"github.com/m7gtw/gateway/internal/config"
)

// XML Encryption algorithms accepted for EncryptedAssertion. Anything
// else, including RSA PKCS#1 v1.5 key transport (Bleichenbacher), Triple DES
// and AES-192, is refused before any key is used.
const (
	samlKeyRSAOAEP     = "http://www.w3.org/2001/04/xmlenc#rsa-oaep-mgf1p"
	samlKeyRSAOAEP11   = "http://www.w3.org/2009/xmlenc11#rsa-oaep"
	samlDataAES128GCM  = "http://www.w3.org/2009/xmlenc11#aes128-gcm"
	samlDataAES256GCM  = "http://www.w3.org/2009/xmlenc11#aes256-gcm"
	samlDataAES128CBC  = "http://www.w3.org/2001/04/xmlenc#aes128-cbc"
	samlDataAES256CBC  = "http://www.w3.org/2001/04/xmlenc#aes256-cbc"
	samlDigestSHA1     = "http://www.w3.org/2000/09/xmldsig#sha1"
	samlDigestSHA256   = "http://www.w3.org/2001/04/xmlenc#sha256"
	samlMGF1SHA1       = "http://www.w3.org/2009/xmlenc11#mgf1sha1"
	samlMGF1SHA256     = "http://www.w3.org/2009/xmlenc11#mgf1sha256"
	samlXMLEnc11NS     = "http://www.w3.org/2009/xmlenc11#"
	samlElementContent = "http://www.w3.org/2001/04/xmlenc#Element"
)

func samlDataKeySize(algorithm string) (int, bool, bool) {
	switch algorithm {
	case samlDataAES128GCM:
		return 16, true, true
	case samlDataAES256GCM:
		return 32, true, true
	case samlDataAES128CBC:
		return 16, false, true
	case samlDataAES256CBC:
		return 32, false, true
	}
	return 0, false, false
}

// samlOAEP reads the key transport method: only RSA-OAEP, with SHA-1 or
// SHA-256 digests and MGF1.
func samlOAEP(method *etree.Element) (*rsa.OAEPOptions, bool) {
	algorithm := method.SelectAttrValue("Algorithm", "")
	if algorithm != samlKeyRSAOAEP && algorithm != samlKeyRSAOAEP11 {
		return nil, false
	}
	options := &rsa.OAEPOptions{Hash: crypto.SHA1, MGFHash: crypto.SHA1}
	for _, child := range method.ChildElements() {
		switch {
		case child.Tag == "DigestMethod" && child.NamespaceURI() == samlSignatureNS:
			switch child.SelectAttrValue("Algorithm", "") {
			case samlDigestSHA1:
				options.Hash = crypto.SHA1
			case samlDigestSHA256:
				options.Hash = crypto.SHA256
			default:
				return nil, false
			}
		case child.Tag == "MGF" && child.NamespaceURI() == samlXMLEnc11NS && algorithm == samlKeyRSAOAEP11:
			switch child.SelectAttrValue("Algorithm", "") {
			case samlMGF1SHA1:
				options.MGFHash = crypto.SHA1
			case samlMGF1SHA256:
				options.MGFHash = crypto.SHA256
			default:
				return nil, false
			}
		default:
			// OAEPparams (a label) and anything unknown are refused.
			return nil, false
		}
	}
	// xmlenc#rsa-oaep-mgf1p always uses MGF1 with SHA-1, whatever the digest.
	if algorithm == samlKeyRSAOAEP {
		options.MGFHash = crypto.SHA1
	}
	return options, true
}

func samlCipherValue(parent *etree.Element) ([]byte, bool) {
	data, e := samlOne(parent, samlXMLEncNS, "CipherData")
	if e != nil || len(data.ChildElements()) != 1 {
		return nil, false
	}
	value, e := samlOne(data, samlXMLEncNS, "CipherValue")
	if e != nil || len(value.ChildElements()) != 0 {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(value.Text()), ""))
	return raw, err == nil && len(raw) > 0
}

// samlDecryptAssertion decrypts one EncryptedAssertion of a Response whose
// signature was already verified. Each configured key pair is tried in order
// (current, then previous, for rotation); every failure is the same opaque
// error, and the caller answers it with the same generic refusal as any
// invalid response.
func samlDecryptAssertion(encrypted *etree.Element, keys []config.SAMLKeyPair, maxBytes int64) ([]byte, *config.SAMLKeyPair, error) {
	data, e := samlOne(encrypted, samlXMLEncNS, "EncryptedData")
	if e != nil {
		return nil, nil, errSAMLAssertion
	}
	if kind := data.SelectAttrValue("Type", samlElementContent); kind != samlElementContent {
		return nil, nil, errSAMLAssertion
	}
	method, e := samlOne(data, samlXMLEncNS, "EncryptionMethod")
	if e != nil || len(method.ChildElements()) != 0 {
		return nil, nil, errSAMLAssertion
	}
	size, gcm, ok := samlDataKeySize(method.SelectAttrValue("Algorithm", ""))
	if !ok {
		return nil, nil, errSAMLAssertion
	}
	// The EncryptedKey sits inside EncryptedData/KeyInfo or beside
	// EncryptedData; the profile scan already allowed exactly one.
	var key *etree.Element
	if info := samlOptional(data, samlSignatureNS, "KeyInfo"); info != nil {
		key = samlOptional(info, samlXMLEncNS, "EncryptedKey")
	}
	if key == nil {
		key = samlOptional(encrypted, samlXMLEncNS, "EncryptedKey")
	}
	if key == nil {
		return nil, nil, errSAMLAssertion
	}
	keyMethod, e := samlOne(key, samlXMLEncNS, "EncryptionMethod")
	if e != nil {
		return nil, nil, errSAMLAssertion
	}
	options, ok := samlOAEP(keyMethod)
	if !ok {
		return nil, nil, errSAMLAssertion
	}
	wrapped, ok := samlCipherValue(key)
	if !ok {
		return nil, nil, errSAMLAssertion
	}
	body, ok := samlCipherValue(data)
	if !ok || int64(len(body)) > maxBytes+64 {
		return nil, nil, errSAMLAssertion
	}
	for i := range keys {
		pair := &keys[i]
		if pair.Key == nil || len(wrapped) != pair.Key.Size() {
			continue
		}
		secret, err := pair.Key.Decrypt(rand.Reader, wrapped, options)
		if err != nil || len(secret) != size {
			continue
		}
		plain, ok := samlDecryptContent(secret, body, gcm)
		if !ok || int64(len(plain)) > maxBytes {
			return nil, nil, errSAMLAssertion
		}
		return plain, pair, nil
	}
	return nil, nil, errSAMLAssertion
}

func samlDecryptContent(secret, body []byte, gcm bool) ([]byte, bool) {
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, false
	}
	if gcm {
		aead, err := cipher.NewGCM(block)
		if err != nil || len(body) < aead.NonceSize()+aead.Overhead() {
			return nil, false
		}
		plain, err := aead.Open(nil, body[:aead.NonceSize()], body[aead.NonceSize():], nil)
		return plain, err == nil
	}
	// AES-CBC carries no integrity of its own; it is acceptable here only
	// because the enclosing Response signature was verified first.
	if len(body) < 2*aes.BlockSize || len(body)%aes.BlockSize != 0 {
		return nil, false
	}
	plain := make([]byte, len(body)-aes.BlockSize)
	cipher.NewCBCDecrypter(block, body[:aes.BlockSize]).CryptBlocks(plain, body[aes.BlockSize:])
	// XML Encryption padding: the last byte is the pad length; the other pad
	// bytes are arbitrary.
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(plain) {
		return nil, false
	}
	return plain[:len(plain)-pad], true
}
