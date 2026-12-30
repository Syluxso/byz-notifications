package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type parityFixture struct {
	AESGCMVector struct {
		KeyBase64 string `json:"keyBase64"`
		Plaintext string `json:"plaintext"`
		Encoded   string `json:"encoded"`
	} `json:"aesGcmVector"`
}

func TestCipherMatchesJavaVector(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "parity_vectors.json"))
	if err != nil {
		t.Fatalf("read parity_vectors.json: %v", err)
	}
	var fx parityFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	c, err := NewCipher(fx.AESGCMVector.KeyBase64)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	got, err := c.Decrypt(fx.AESGCMVector.Encoded)
	if err != nil {
		t.Fatalf("Decrypt cross-language vector: %v", err)
	}
	if got != fx.AESGCMVector.Plaintext {
		t.Fatalf("plaintext mismatch:\n got: %s\nwant: %s", got, fx.AESGCMVector.Plaintext)
	}
	// Round-trip encrypt/decrypt produces a fresh nonce each time.
	enc1, err := c.Encrypt(fx.AESGCMVector.Plaintext)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	enc2, err := c.Encrypt(fx.AESGCMVector.Plaintext)
	if err != nil {
		t.Fatalf("Encrypt #2: %v", err)
	}
	if enc1 == enc2 {
		t.Fatal("expected random nonces to produce distinct ciphertexts")
	}
	dec, err := c.Decrypt(enc1)
	if err != nil || dec != fx.AESGCMVector.Plaintext {
		t.Fatalf("round-trip failed: %q err=%v", dec, err)
	}
}
