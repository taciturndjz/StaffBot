// Package secret 提供渠道凭据的信封加密（AES-256-GCM，AGENTS §5.13）。
// 只负责加解密与掩码；密钥来源由 pkg/config 统一解析。
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

type Box struct {
	aead cipher.AEAD
}

// New 用任意长度的密钥材料派生 32 字节密钥。
func New(keyMaterial string) (*Box, error) {
	if keyMaterial == "" {
		return nil, errors.New("secret: empty key material")
	}
	sum := sha256.Sum256([]byte(keyMaterial))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

func (b *Box) Seal(plain []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plain, nil), nil
}

func (b *Box) Open(sealed []byte) ([]byte, error) {
	ns := b.aead.NonceSize()
	if len(sealed) < ns {
		return nil, errors.New("secret: ciphertext too short")
	}
	return b.aead.Open(nil, sealed[:ns], sealed[ns:], nil)
}

// SealString / OpenString 方便 JSON 凭据字段。
func (b *Box) SealString(s string) ([]byte, error) { return b.Seal([]byte(s)) }

func (b *Box) OpenString(sealed []byte) (string, error) {
	raw, err := b.Open(sealed)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// Mask 是凭据的唯一读侧表示（契约 §4：只写不读）。
func Mask() string { return "***" }
