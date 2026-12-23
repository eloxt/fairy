package model

import (
	"errors"
	"sync"

	"github.com/egoist/mygo"
)

var ErrSecretNotFound = errors.New("secret not found")

// SecretStore abstracts OS Keychain storage for sensitive credentials (Refresh Token).
// Refresh tokens are NEVER written to plaintext SQLite or config files.
type SecretStore interface {
	Get(key string) (string, error)
	Set(key, value string) error
	Delete(key string) error
}

// KeychainSecretStore delegates to mygo.Secrets (macOS Keychain / Linux Secret Service / Windows Credential Manager).
type KeychainSecretStore struct {
	prefix string
}

func NewKeychainSecretStore(prefix string) *KeychainSecretStore {
	if prefix == "" {
		prefix = "fairy.v1."
	}
	return &KeychainSecretStore{prefix: prefix}
}

func (k *KeychainSecretStore) Get(key string) (string, error) {
	b, err := mygo.Secrets.Get(k.prefix + key)
	if err != nil {
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return "", ErrSecretNotFound
		}
		return "", err
	}
	return string(b), nil
}

func (k *KeychainSecretStore) Set(key, value string) error {
	return mygo.Secrets.Set(k.prefix+key, []byte(value))
}

func (k *KeychainSecretStore) Delete(key string) error {
	err := mygo.Secrets.Delete(k.prefix + key)
	if err != nil && errors.Is(err, mygo.ErrSecretNotFound) {
		return nil
	}
	return err
}

// MemorySecretStore is an in-memory SecretStore for unit/integration/headless tests.
type MemorySecretStore struct {
	mu   sync.RWMutex
	data map[string]string
}

func NewMemorySecretStore() *MemorySecretStore {
	return &MemorySecretStore{data: make(map[string]string)}
}

func (m *MemorySecretStore) Get(key string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[key]
	if !ok {
		return "", ErrSecretNotFound
	}
	return v, nil
}

func (m *MemorySecretStore) Set(key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
	return nil
}

func (m *MemorySecretStore) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
	return nil
}
