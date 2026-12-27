package storage

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/argon2"
)

const (
	argonTime    uint32 = 1
	argonMemory  uint32 = 64 * 1024
	argonThreads uint8  = 4
	argonKeyLen  uint32 = 32
	saltLen             = 16
	nonceLen            = 12
)

// ErrInvalidPassphrase is returned when a decryption passphrase is empty or invalid.
var ErrInvalidPassphrase = errors.New("invalid passphrase or corrupted encrypted profile")

// EncryptSecret encrypts plaintext with AES-256-GCM using a key derived via Argon2id.
func EncryptSecret(passphrase, plaintext string) (salt, nonce, ciphertext []byte, err error) {
	if passphrase == "" {
		return nil, nil, nil, errors.New("passphrase must not be empty")
	}

	salt = make([]byte, saltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, nil, nil, fmt.Errorf("generate salt: %w", err)
	}

	key := argon2.IDKey([]byte(passphrase), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("init aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("init gcm: %w", err)
	}

	nonce = make([]byte, nonceLen)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, nil, fmt.Errorf("generate nonce: %w", err)
	}

	ciphertext = gcm.Seal(nil, nonce, []byte(plaintext), nil)
	return salt, nonce, ciphertext, nil
}

// DecryptSecret decrypts AES-256-GCM ciphertext using a key derived via Argon2id.
func DecryptSecret(passphrase string, salt, nonce, ciphertext []byte) (string, error) {
	if passphrase == "" || len(salt) != saltLen || len(nonce) != nonceLen || len(ciphertext) == 0 {
		return "", ErrInvalidPassphrase
	}

	key := argon2.IDKey([]byte(passphrase), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("init aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("init gcm: %w", err)
	}

	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", ErrInvalidPassphrase
	}
	return string(plain), nil
}
