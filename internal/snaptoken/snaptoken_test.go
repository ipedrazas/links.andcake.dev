package snaptoken

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func newSigner(t *testing.T, key byte) *Signer {
	t.Helper()
	signer, err := NewSigner(bytes.Repeat([]byte{key}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestIssueAndVerify(t *testing.T) {
	signer := newSigner(t, 1)
	id := uuid.New()

	got, err := signer.Verify(signer.Issue(id, time.Minute))
	if err != nil || got != id {
		t.Fatalf("Verify = %v, %v; want %v", got, err, id)
	}
}

func TestVerifyRejects(t *testing.T) {
	signer := newSigner(t, 1)
	id := uuid.New()
	valid := signer.Issue(id, time.Minute)

	flipped := func(index int) string {
		raw, _ := base64.RawURLEncoding.DecodeString(valid)
		raw[index] ^= 1
		return base64.RawURLEncoding.EncodeToString(raw)
	}

	expired := newSigner(t, 1)
	expired.now = func() time.Time { return time.Now().Add(2 * time.Minute) }

	tests := map[string]struct {
		verifier *Signer
		token    string
	}{
		"empty":                     {signer, ""},
		"not base64":                {signer, "!!!"},
		"too short":                 {signer, valid[:len(valid)-4]},
		"too long":                  {signer, valid + "AAAA"},
		"snapshot id changed":       {signer, flipped(0)},
		"expiry extended":           {signer, flipped(idSize + expirySize - 1)},
		"signature changed":         {signer, flipped(tokenSize - 1)},
		"signed with another key":   {newSigner(t, 2), valid},
		"past its expiry":           {expired, valid},
		"issued already expired":    {signer, signer.Issue(id, -time.Second)},
		"issued with zero lifetime": {signer, signer.Issue(id, 0)},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got, err := tt.verifier.Verify(tt.token); !errors.Is(err, ErrInvalid) || got != uuid.Nil {
				t.Errorf("Verify = %v, %v; want ErrInvalid", got, err)
			}
		})
	}
}

func TestNewSignerRejectsShortKeys(t *testing.T) {
	if _, err := NewSigner(make([]byte, 31)); err == nil {
		t.Error("a 31-byte key was accepted")
	}
}

// A token is 56 bytes, so its last character carries four bits and two to
// spare. Whatever that character is, no other may stand in for it.
func TestEveryOtherSpellingOfATokenIsRefused(t *testing.T) {
	signer, err := NewSigner([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	seen := map[byte]bool{}
	// Different snapshots give different last characters; try enough to
	// meet most of the sixteen there can be.
	for range 200 {
		token := signer.Issue(uuid.New(), time.Minute)
		if _, err := signer.Verify(token); err != nil {
			t.Fatalf("a fresh token is refused: %v", err)
		}
		last := token[len(token)-1]
		seen[last] = true
		for i := range len(alphabet) {
			if alphabet[i] == last {
				continue
			}
			altered := token[:len(token)-1] + string(alphabet[i])
			if _, err := signer.Verify(altered); err == nil {
				t.Fatalf("token ending %q is also accepted ending %q", last, alphabet[i])
			}
		}
	}
	if len(seen) < 8 {
		t.Errorf("only %d different last characters were tried", len(seen))
	}
}
