package main

import "testing"

func TestRecoveryCodeRoundtrip(t *testing.T) {
	code := genRecoveryCode()
	if len(code) != 19 { // XXXX-XXXX-XXXX-XXXX
		t.Fatalf("code length %d: %q", len(code), code)
	}
	h := hashRecoveryCode(code)
	// Typing variants must match: lowercase, spaces instead of dashes.
	if hashRecoveryCode("  "+code+"  ") != h {
		t.Fatal("trim variant mismatch")
	}
	lower := ""
	for _, r := range code {
		if r >= 'A' && r <= 'Z' {
			r += 32
		}
		if r == '-' {
			r = ' '
		}
		lower += string(r)
	}
	if hashRecoveryCode(lower) != h {
		t.Fatal("lowercase/space variant mismatch")
	}
	if hashRecoveryCode(genRecoveryCode()) == h {
		t.Fatal("different codes must hash differently")
	}
	if genTempPassword() == genTempPassword() {
		t.Fatal("temp passwords must differ")
	}
	if len(genTempPassword()) != 10 {
		t.Fatal("temp password length")
	}
}
