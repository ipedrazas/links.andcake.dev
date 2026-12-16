package auth

import (
	"errors"
	"strings"
	"testing"
)

func TestCleanEmail(t *testing.T) {
	for raw, want := range map[string]string{
		"ana@example.com":        "ana@example.com",
		"  Ana@Example.com \n":   "Ana@Example.com",
		"a.b+tag@sub.example.io": "a.b+tag@sub.example.io",
	} {
		got, err := cleanEmail(raw)
		if err != nil || got != want {
			t.Errorf("cleanEmail(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"", "   ", "ana", "ana@", "@example.com", "ana@localhost", "ana@example.", "ana@.com",
		"Ana <ana@example.com>", "ana@example.com, eve@example.com", "ana@example.com\r\nBcc: eve@example.com",
		"ana smith@example.com", strings.Repeat("a", 250) + "@example.com",
	} {
		_, err := cleanEmail(raw)
		var input *InputError
		if !errors.As(err, &input) || input.Field != "email" {
			t.Errorf("cleanEmail(%q) = %v, want an email InputError", raw, err)
		}
	}
}

func TestCleanName(t *testing.T) {
	for raw, want := range map[string]string{
		"Ana":             "Ana",
		"  Ana   María  ": "Ana María",
		"李雷":              "李雷",
	} {
		got, err := cleanName(raw)
		if err != nil || got != want {
			t.Errorf("cleanName(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "  \t ", strings.Repeat("x", MaxNameLength+1), "Ana\x00", "Ana\u202eevil"} {
		_, err := cleanName(raw)
		var input *InputError
		if !errors.As(err, &input) || input.Field != "name" {
			t.Errorf("cleanName(%q) = %v, want a name InputError", raw, err)
		}
	}
}

func TestIPKey(t *testing.T) {
	for address, want := range map[string]string{
		"203.0.113.7":           "203.0.113.7",
		"::ffff:203.0.113.7":    "203.0.113.7",
		"2001:db8:1:2:3:4:5:6":  "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1":  "2001:db8:1:2::/64",
		"2001:db8:1:3::1":       "2001:db8:1:3::/64",
		"":                      "unknown",
		"not an address":        "unknown",
		"203.0.113.7, 10.0.0.1": "unknown",
	} {
		if got := ipKey(address); got != want {
			t.Errorf("ipKey(%q) = %q, want %q", address, got, want)
		}
	}
}

func TestTokensAreLongAndDiffer(t *testing.T) {
	first, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	second, _ := newToken()
	if len(first) != 43 || first == second {
		t.Errorf("tokens %q and %q", first, second)
	}
	if string(hash(first)) == string(hash(second)) || len(hash(first)) != 32 {
		t.Error("hashes should be 32 bytes and differ")
	}
}
