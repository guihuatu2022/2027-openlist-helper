package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const encPrefix = "enc:v1:"

type SecretBox struct {
	key        []byte
	mu         sync.RWMutex
	redactions []string
}

func NewSecretBox(dataDir string) (*SecretBox, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	keyFile := filepath.Join(dataDir, ".master.key")
	var rawKey []byte
	b, err := os.ReadFile(keyFile)
	if err == nil && len(b) >= 32 {
		sum := sha256.Sum256(b)
		rawKey = sum[:]
	} else {
		gen := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, gen); err != nil {
			return nil, err
		}
		if err := os.WriteFile(keyFile, gen, 0600); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(gen)
		rawKey = sum[:]
	}
	return &SecretBox{key: rawKey}, nil
}

func (s *SecretBox) Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if strings.HasPrefix(plain, encPrefix) {
		return plain, nil
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return encPrefix + base64.StdEncoding.EncodeToString(ct), nil
}

func (s *SecretBox) Decrypt(val string) (string, error) {
	if val == "" {
		return "", nil
	}
	if !strings.HasPrefix(val, encPrefix) {
		return val, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(val, encPrefix))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("invalid ciphertext")
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

func (s *SecretBox) RegisterSecret(secret string) {
	secret = strings.TrimSpace(secret)
	if len(secret) < 4 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.redactions {
		if existing == secret {
			return
		}
	}
	s.redactions = append(s.redactions, secret)
}

func (s *SecretBox) Mask(text string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := text
	for _, sec := range s.redactions {
		if sec != "" && strings.Contains(out, sec) {
			out = strings.ReplaceAll(out, sec, "***")
		}
	}
	return out
}
