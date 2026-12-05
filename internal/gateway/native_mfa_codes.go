package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- RFC 6238 TOTP default algorithm; HMAC-SHA1 is not used for collision resistance
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash"
	"net/url"
	"strings"
	"time"

	"rsc.io/qr"
)

// RFC 6238 TOTP and one-time code helpers for native console MFA.

const totpSecretBytes = 20

// nativeMFANow is the TOTP clock; tests pin it to exercise exact timesteps.
var nativeMFANow = time.Now

var totpBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func totpHash(algorithm string) func() hash.Hash {
	switch algorithm {
	case "SHA256":
		return sha256.New
	case "SHA512":
		return sha512.New
	}
	return sha1.New
}

// totpCode computes the RFC 4226 HOTP value for one timestep.
func totpCode(secret []byte, algorithm string, digits int, step int64) string {
	mac := hmac.New(totpHash(algorithm), secret)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step)) // #nosec G115 -- timesteps are non-negative
	_, _ = mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	mod := uint32(1000000)
	if digits == 8 {
		mod = 100000000
	}
	return fmt.Sprintf("%0*d", digits, value%mod)
}

// totpMatch returns the matching timestep within the skew window, preferring
// the current step. It compares in constant time per candidate.
func totpMatch(secret []byte, algorithm string, digits, period, skew int, code string, now time.Time) (int64, bool) {
	if len(code) != digits || strings.Trim(code, "0123456789") != "" {
		return 0, false
	}
	current := now.Unix() / int64(period)
	found, step := false, int64(0)
	for _, d := range []int64{0, -1, 1, -2, 2} {
		if d < -int64(skew) || d > int64(skew) {
			continue
		}
		candidate := current + d
		if candidate < 1 {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, algorithm, digits, candidate)), []byte(code)) == 1 && !found {
			found, step = true, candidate
		}
	}
	return step, found
}

func newTOTPSecret() ([]byte, error) {
	b := make([]byte, totpSecretBytes)
	_, err := rand.Read(b)
	return b, err
}

// totpProvisioningURI is the Key Uri Format understood by common
// authenticator apps. The label and issuer are escaped; the URI is only ever
// returned once in a no-store response.
func totpProvisioningURI(issuer, account string, secret []byte, algorithm string, digits, period int) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", totpBase32.EncodeToString(secret))
	q.Set("issuer", issuer)
	q.Set("algorithm", algorithm)
	q.Set("digits", fmt.Sprint(digits))
	q.Set("period", fmt.Sprint(period))
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// totpQRDataURI encodes the provisioning URI as a PNG QR code locally; no
// secret ever reaches an external rendering service.
func totpQRDataURI(uri string) (string, error) {
	code, err := qr.Encode(uri, qr.M)
	if err != nil {
		return "", err
	}
	// PNG() applies Scale itself; Image() enlarges only its bounds and would
	// leave a one-pixel-per-module code in the corner.
	code.Scale = 6
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG()), nil
}

const (
	recoveryCodePrefix = "mfar_"
	ticketPrefix       = "mfae_"
)

// oneTimeSecret returns prefix + 43 base64url characters (32 random bytes).
func oneTimeSecret(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// oneTimeHash hashes a canonical one-time value. The values carry 256 random
// bits, so an unsalted domain-separated SHA-256 is not brute-forceable.
func oneTimeHash(domain, value string) []byte {
	sum := sha256.Sum256([]byte("gateway-native-mfa\x00" + domain + "\x00" + value))
	return sum[:]
}

// canonicalOneTime accepts exactly prefix + 43 base64url characters that
// decode to 32 bytes, so lookalike or padded inputs never reach SQL.
func canonicalOneTime(prefix, value string) bool {
	if len(value) != len(prefix)+43 || !strings.HasPrefix(value, prefix) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(value[len(prefix):])
	return err == nil && len(raw) == 32 && base64.RawURLEncoding.EncodeToString(raw) == value[len(prefix):]
}

func newRecoveryCodes(n int) ([]string, [][]byte, error) {
	codes, hashes := make([]string, 0, n), make([][]byte, 0, n)
	for i := 0; i < n; i++ {
		c, err := oneTimeSecret(recoveryCodePrefix)
		if err != nil {
			return nil, nil, err
		}
		codes = append(codes, c)
		hashes = append(hashes, oneTimeHash("recovery", c))
	}
	return codes, hashes, nil
}

// NewNativeMFATicket creates a one-time enrollment ticket and the hash the
// store keeps, for the maintenance reset command.
func NewNativeMFATicket() (string, []byte, error) {
	t, err := oneTimeSecret(ticketPrefix)
	if err != nil {
		return "", nil, err
	}
	return t, oneTimeHash("ticket", t), nil
}
