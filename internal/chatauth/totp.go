package chatauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238's default, what every authenticator app uses; HMAC-SHA-1 is not broken.
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// TOTP codes as RFC 6238 and every authenticator app make them: HMAC-SHA-1,
// six digits, 30-second steps. A code of the step before or after is accepted
// too, for a phone's clock a little off.
const (
	totpDigits      = 6
	totpPeriod      = 30
	totpSecretBytes = 20
	totpIssuer      = "devspace"
)

var totpBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a fresh secret in base32, as authenticator apps take it.
func NewTOTPSecret() (string, error) {
	secret := make([]byte, totpSecretBytes)
	if _, err := rand.Read(secret); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return totpBase32.EncodeToString(secret), nil
}

// TOTPURI is the otpauth:// address an authenticator app adds secret from.
func TOTPURI(secret, account string) string {
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", totpIssuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(totpDigits))
	q.Set("period", fmt.Sprint(totpPeriod))
	return "otpauth://totp/" + url.PathEscape(totpIssuer+":"+account) + "?" + q.Encode()
}

// CheckTOTP returns the step code is right for at now, one step of drift either
// way. A step at or before used (the last one signed in with) is refused, so a
// code seen over a shoulder cannot be used again.
func CheckTOTP(secret, code string, now time.Time, used int64) (int64, bool) {
	key, err := totpBase32.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil || len(key) == 0 {
		return 0, false
	}
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != totpDigits {
		return 0, false
	}
	step := now.Unix() / totpPeriod
	for _, s := range []int64{step - 1, step, step + 1} {
		if s <= used || s < 0 {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hotp(key, uint64(s), totpDigits)), []byte(code)) == 1 {
			return s, true
		}
	}
	return 0, false
}

// TOTPCode is the code for secret at, as the phone's app shows it then (the
// terminal checks one when TOTP is switched on; tests sign in with it).
func TOTPCode(secret string, at time.Time) (string, error) {
	key, err := totpBase32.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil || len(key) == 0 {
		return "", ErrBadSecret
	}
	return hotp(key, uint64(at.Unix()/totpPeriod), totpDigits), nil
}

// ErrBadSecret says a stored TOTP secret is not base32.
var ErrBadSecret = errors.New("the stored TOTP secret is damaged: switch TOTP on again with mcp-coder config chat-totp on")

// hotp is RFC 4226's code for counter.
func hotp(key []byte, counter uint64, digits int) string {
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(message[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	modulus := uint32(1)
	for range digits {
		modulus *= 10
	}
	return fmt.Sprintf("%0*d", digits, value%modulus)
}
