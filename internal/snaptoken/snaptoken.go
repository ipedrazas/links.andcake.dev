// Package snaptoken issues and checks the short-lived tokens that grant
// access to one snapshot on the snapshot origin. That origin never sees the
// app's session cookie, so the token in the URL is the only credential.
package snaptoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrInvalid is returned for any token that should not be honoured: wrong
// shape, wrong signature or past its expiry. Callers get no more detail.
var ErrInvalid = errors.New("invalid snapshot token")

const (
	idSize     = 16
	expirySize = 8
	macSize    = sha256.Size
	tokenSize  = idSize + expirySize + macSize
)

// Signer issues and verifies tokens with one secret key.
type Signer struct {
	key []byte
	now func() time.Time
}

// NewSigner returns a signer. The key must be at least 32 bytes.
func NewSigner(key []byte) (*Signer, error) {
	if len(key) < 32 {
		return nil, errors.New("snapshot token key must be at least 32 bytes")
	}
	return &Signer{key: key, now: time.Now}, nil
}

// Issue returns a token that grants access to the snapshot until ttl passes.
func (s *Signer) Issue(snapshotID uuid.UUID, ttl time.Duration) string {
	token := make([]byte, 0, tokenSize)
	token = append(token, snapshotID[:]...)
	token = binary.BigEndian.AppendUint64(token, uint64(s.now().Add(ttl).Unix())) //nolint:gosec // times after 1970
	token = append(token, s.mac(token)...)
	return encoding.EncodeToString(token)
}

// encoding is strict: the last character of a token has bits to spare, and
// a lenient decoder would take several spellings of it for the same token.
// There is one spelling of each token, the one Issue returns.
var encoding = base64.RawURLEncoding.Strict()

// Verify returns the snapshot a token grants access to.
func (s *Signer) Verify(token string) (uuid.UUID, error) {
	raw, err := encoding.DecodeString(token)
	if err != nil || len(raw) != tokenSize {
		return uuid.Nil, ErrInvalid
	}
	body, mac := raw[:idSize+expirySize], raw[idSize+expirySize:]
	if !hmac.Equal(mac, s.mac(body)) {
		return uuid.Nil, ErrInvalid
	}
	expiry := time.Unix(int64(binary.BigEndian.Uint64(body[idSize:])), 0) //nolint:gosec // value we wrote
	if !s.now().Before(expiry) {
		return uuid.Nil, ErrInvalid
	}
	return uuid.UUID(body[:idSize]), nil
}

func (s *Signer) mac(body []byte) []byte {
	h := hmac.New(sha256.New, s.key)
	h.Write(body)
	return h.Sum(nil)
}
