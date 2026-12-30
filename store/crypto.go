package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const gcmNonceSize = 12

// Cipher encrypts and decrypts email provider credentials using the exact
// wire format of Java's CredentialEncryptionService:
//
//	base64(12-byte IV) + ":" + base64(ciphertext || 16-byte GCM tag)
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher builds an AES-GCM cipher from a standard base64-encoded key
// (16, 24, or 32 bytes; Java defaults to 32 zero bytes in dev).
func NewCipher(base64Key string) (*Cipher, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(base64Key))
	if err != nil {
		return nil, fmt.Errorf("decode ENCRYPTION_KEY: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	return &Cipher{aead: aead}, nil
}

// Encrypt seals plaintext using a fresh random 12-byte nonce.
func (c *Cipher) Encrypt(plaintext string) (string, error) {
	nonce := make([]byte, gcmNonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := c.aead.Seal(nil, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(nonce) + ":" + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt opens a Java-compatible "base64(iv):base64(ciphertext+tag)" value.
func (c *Cipher) Decrypt(encoded string) (string, error) {
	ivB64, ctB64, ok := strings.Cut(encoded, ":")
	if !ok {
		return "", errors.New("decrypt: missing ':' separator")
	}
	nonce, err := base64.StdEncoding.DecodeString(ivB64)
	if err != nil {
		return "", fmt.Errorf("decrypt: decode iv: %w", err)
	}
	if len(nonce) != gcmNonceSize {
		return "", fmt.Errorf("decrypt: unexpected iv length %d", len(nonce))
	}
	ciphertext, err := base64.StdEncoding.DecodeString(ctB64)
	if err != nil {
		return "", fmt.Errorf("decrypt: decode ciphertext: %w", err)
	}
	plain, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt: open: %w", err)
	}
	return string(plain), nil
}
