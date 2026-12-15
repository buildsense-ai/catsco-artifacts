package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	encPrefixV1          = "enc:v1:"
	defaultDevEncryptKey = "catsco-artifacts-dev-grant-encryption-key-v1"
)

// tokenCipher encrypts and decrypts Session Grant tokens at rest using AES-256-GCM.
type tokenCipher struct {
	aead cipher.AEAD
}

func newTokenCipher(rawKey string) (*tokenCipher, error) {
	material := strings.TrimSpace(rawKey)
	if material == "" {
		material = defaultDevEncryptKey
	}
	key := sha256.Sum256([]byte(material))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("init aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	return &tokenCipher{aead: aead}, nil
}

func (c *tokenCipher) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", errors.New("grant token must not be empty")
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return encPrefixV1 + base64.StdEncoding.EncodeToString(sealed), nil
}

func (c *tokenCipher) Decrypt(encoded string) (string, error) {
	if !strings.HasPrefix(encoded, encPrefixV1) {
		return "", errors.New("unsupported encrypted grant token format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, encPrefixV1))
	if err != nil {
		return "", fmt.Errorf("decode grant token ciphertext: %w", err)
	}
	nonceSize := c.aead.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("corrupted grant token ciphertext")
	}
	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plain, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt grant token: %w", err)
	}
	return string(plain), nil
}
