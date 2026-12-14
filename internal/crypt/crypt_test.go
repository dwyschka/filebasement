package crypt

import (
	"strings"
	"testing"
)

func testBox(t *testing.T) *Box {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	box, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func TestSealOpenRoundTrip(t *testing.T) {
	box := testBox(t)
	secret := "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----"
	sealed, err := box.Seal(secret)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "BEGIN") {
		t.Fatal("ciphertext leaks the plaintext")
	}
	opened, err := box.Open(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if opened != secret {
		t.Fatalf("round trip mismatch: %q", opened)
	}
}

func TestSealEmptyStaysEmpty(t *testing.T) {
	box := testBox(t)
	sealed, err := box.Seal("")
	if err != nil || sealed != "" {
		t.Fatalf("unexpected result %q, %v", sealed, err)
	}
	opened, err := box.Open("")
	if err != nil || opened != "" {
		t.Fatalf("unexpected result %q, %v", opened, err)
	}
}

func TestOpenRejectsTamperedCiphertext(t *testing.T) {
	box := testBox(t)
	sealed, err := box.Seal("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	broken := sealed[:len(sealed)-2] + "AA"
	if _, err := box.Open(broken); err == nil {
		t.Fatal("tampered ciphertext opened successfully")
	}
}

func TestOpenRejectsUnknownFormat(t *testing.T) {
	box := testBox(t)
	if _, err := box.Open("plain:secret"); err == nil {
		t.Fatal("expected an error for an unsupported format")
	}
}

func TestDifferentKeysCannotOpen(t *testing.T) {
	box := testBox(t)
	sealed, err := box.Seal("value")
	if err != nil {
		t.Fatal(err)
	}
	other := testBox(t)
	otherKey := make([]byte, 32)
	for i := range otherKey {
		otherKey[i] = byte(255 - i)
	}
	other, err = New(otherKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Open(sealed); err == nil {
		t.Fatal("a different key opened the ciphertext")
	}
}

func TestHashTokenIsStableAndOpaque(t *testing.T) {
	a := HashToken("fbt_abc")
	b := HashToken("fbt_abc")
	if a != b {
		t.Fatal("hash is not deterministic")
	}
	if len(a) != 64 {
		t.Fatalf("expected a hex sha256, got %q", a)
	}
	if HashToken("fbt_abd") == a {
		t.Fatal("different tokens hash the same")
	}
}

func TestRandomTokenLength(t *testing.T) {
	token := RandomToken(24)
	if token == "" {
		t.Fatal("empty token")
	}
	if RandomToken(24) == token {
		t.Fatal("tokens repeat")
	}
}
