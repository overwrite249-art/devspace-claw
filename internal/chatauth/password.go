// Package chatauth signs the person at the phone in to the chat page through the
// tunnel (TODO #336): a password kept only as an argon2id hash, an optional TOTP
// code, sessions kept only as hashes of their tokens, and limits on guessing.
//
// The chat is as strong as a shell: a message makes the agents run commands. So
// every part here fails closed, and nothing a request carries is trusted before
// it is checked.
package chatauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// The argon2id parameters (RFC 9106's second recommendation): 64 MiB, three
// passes, one lane. A leaked hash then costs a guesser 64 MiB and a fraction of
// a second per try; the server verifies at most two at once (Limits).
const (
	argonMemory  = 64 * 1024 // KiB
	argonTime    = 3
	argonThreads = 1
	saltBytes    = 16
	keyBytes     = 32

	// maxArgonMemory bounds a stored hash's memory cost (KiB): with two
	// verifications at once a planted hash could otherwise make each sign-in
	// take gigabytes on a machine that swaps under builds (Dionysus #353).
	maxArgonMemory = 256 * 1024

	// MinPassword is the fewest characters an own password may have.
	MinPassword = 12
)

// ErrBadHash says a stored hash is not one this package wrote.
var ErrBadHash = errors.New("the stored chat password is damaged: set it again with mcp-coder config chat-password")

var phcBase64 = base64.RawStdEncoding

// HashPassword returns password's argon2id hash in PHC form,
// $argon2id$v=19$m=65536,t=3,p=1$<salt>$<key>, with a fresh random salt.
func HashPassword(password string) (string, error) {
	if utf8.RuneCountInString(password) < MinPassword {
		return "", fmt.Errorf("the password needs at least %d characters", MinPassword)
	}
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, keyBytes)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		phcBase64.EncodeToString(salt), phcBase64.EncodeToString(key)), nil
}

// VerifyPassword reports whether password is the one hash was made from. The
// comparison takes the same time whatever the password.
func VerifyPassword(hash, password string) (bool, error) {
	p, err := parsePHC(hash)
	if err != nil {
		return false, err
	}
	key := argon2.IDKey([]byte(password), p.salt, p.time, p.memory, p.threads, uint32(len(p.key)))
	return subtle.ConstantTimeCompare(key, p.key) == 1, nil
}

// Fingerprint names a stored hash without giving it away: sessions remember the
// password they were signed in with, so a new password ends every one of them.
func Fingerprint(hash string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(hash)))
	return hex.EncodeToString(sum[:8])
}

// GeneratePassword returns a new passphrase: four groups of five lower-case
// letters and digits (crypto/rand's base32 alphabet, which has no 0, 1, 8 or 9 to
// mistake for letters), 100 bits, easy to type on a phone.
func GeneratePassword() string {
	text := strings.ToLower(rand.Text())
	groups := make([]string, 0, 4)
	for i := range 4 {
		groups = append(groups, text[i*5:i*5+5])
	}
	return strings.Join(groups, "-")
}

// phc is a parsed argon2id hash.
type phc struct {
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	key     []byte
}

// parsePHC reads a hash HashPassword wrote. Its costs are bounded, so a
// planted hash cannot make one sign-in take gigabytes or minutes.
func parsePHC(hash string) (phc, error) {
	parts := strings.Split(strings.TrimSpace(hash), "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return phc{}, ErrBadHash
	}
	var p phc
	for _, field := range strings.Split(parts[3], ",") {
		name, value, ok := strings.Cut(field, "=")
		n, err := strconv.ParseUint(value, 10, 32)
		if !ok || err != nil {
			return phc{}, ErrBadHash
		}
		switch name {
		case "m":
			p.memory = uint32(n)
		case "t":
			p.time = uint32(n)
		case "p":
			if n > 255 {
				return phc{}, ErrBadHash
			}
			p.threads = uint8(n)
		default:
			return phc{}, ErrBadHash
		}
	}
	var err error
	if p.salt, err = phcBase64.DecodeString(parts[4]); err != nil {
		return phc{}, ErrBadHash
	}
	if p.key, err = phcBase64.DecodeString(parts[5]); err != nil {
		return phc{}, ErrBadHash
	}
	if p.memory < 8*1024 || p.memory > maxArgonMemory || p.time < 1 || p.time > 10 || p.threads < 1 || p.threads > 16 ||
		len(p.salt) < 8 || len(p.key) < 16 || len(p.key) > 64 {
		return phc{}, ErrBadHash
	}
	return p, nil
}
