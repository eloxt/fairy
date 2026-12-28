package attachment

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	ErrInvalidStorageKey        = errors.New("invalid attachment storage key")
	ErrBlobNotFound             = errors.New("attachment blob not found")
	ErrStorageBucketMismatch    = errors.New("attachment storage bucket mismatch")
	ErrStorageDriverUnavailable = errors.New("attachment storage driver unavailable")
)

// StorageObjectRef identifies a physical blob across local, memory, and S3 storage drivers.
type StorageObjectRef struct {
	Driver string // "local" | "s3" | "memory"
	Bucket string // S3 bucket name; empty for local/memory
	Key    string
}

// storageKeyRegexp strictly constrains object keys to YYYY/MM/xx/<uuid>[_p1..5].(bin|jpg)
// preventing any path traversal, symlinks, control characters, or arbitrary filesystem writes.
var storageKeyRegexp = regexp.MustCompile(`^[0-9]{4}/[0-9]{2}/[0-9a-f]{2}/[0-9a-f-]+(?:_p[1-5])?\.(?:bin|jpg)$`)

// AttachmentStorage abstracts physical attachment blob persistence (local FS, S3, or in-memory).
type AttachmentStorage interface {
	Driver() string
	Bucket() string
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
}

// ValidateStorageKey validates key against the strict storage key pattern and rejects traversal.
func ValidateStorageKey(key string) error {
	if !storageKeyRegexp.MatchString(key) {
		return fmt.Errorf("%w: %q", ErrInvalidStorageKey, key)
	}
	if strings.Contains(key, "..") || strings.HasPrefix(key, "/") || strings.ContainsRune(key, '\\') {
		return fmt.Errorf("%w: %q", ErrInvalidStorageKey, key)
	}
	return nil
}

// BuildStorageKey constructs a sharded storage key: YYYY/MM/<id[:2]>/<id>.bin
func BuildStorageKey(now time.Time, attachmentID string) string {
	utc := now.UTC()
	id := strings.ToLower(strings.TrimSpace(attachmentID))
	shard := "00"
	if len(id) >= 2 {
		shard = id[:2]
	}
	return fmt.Sprintf("%04d/%02d/%s/%s.bin", utc.Year(), int(utc.Month()), shard, id)
}

// BuildScannedPageKey constructs a storage key for an extracted scanned PDF page JPEG (1-indexed page 1..5).
func BuildScannedPageKey(now time.Time, attachmentID string, page int) string {
	utc := now.UTC()
	id := strings.ToLower(strings.TrimSpace(attachmentID))
	shard := "00"
	if len(id) >= 2 {
		shard = id[:2]
	}
	return fmt.Sprintf("%04d/%02d/%s/%s_p%d.jpg", utc.Year(), int(utc.Month()), shard, id, page)
}

// LocalFSStorage persists attachment blobs on the local filesystem under baseDir.
// All temporary files are created strictly in the destination subdirectory under baseDir
// (never in os.TempDir() / /tmp), ensuring full compatibility with read_only: true containers
// and atomic same-filesystem os.Rename.
type LocalFSStorage struct {
	baseDir string
}

func NewLocalFSStorage(baseDir string) (*LocalFSStorage, error) {
	cleaned := strings.TrimSpace(baseDir)
	if cleaned == "" {
		return nil, errors.New("attachment storage baseDir is required")
	}
	absDir, err := filepath.Abs(cleaned)
	if err != nil {
		return nil, fmt.Errorf("resolve attachment storage baseDir: %w", err)
	}
	if err := os.MkdirAll(absDir, 0o700); err != nil {
		return nil, fmt.Errorf("create attachment storage baseDir: %w", err)
	}
	return &LocalFSStorage{baseDir: absDir}, nil
}

// NewLazyLocalFSStorage constructs a LocalFSStorage without eagerly creating baseDir on disk.
// This allows read_only: true containers running with activeDriver == "s3" to mount local storage
// for read-only historical fallback while performing zero filesystem writes unless Put is called.
func NewLazyLocalFSStorage(baseDir string) (*LocalFSStorage, error) {
	cleaned := strings.TrimSpace(baseDir)
	if cleaned == "" {
		return nil, errors.New("attachment storage baseDir is required")
	}
	absDir, err := filepath.Abs(cleaned)
	if err != nil {
		return nil, fmt.Errorf("resolve attachment storage baseDir: %w", err)
	}
	return &LocalFSStorage{baseDir: absDir}, nil
}

func (s *LocalFSStorage) BaseDir() string {
	return s.baseDir
}

func (s *LocalFSStorage) Driver() string {
	return "local"
}

func (s *LocalFSStorage) Bucket() string {
	return ""
}

func (s *LocalFSStorage) resolvePath(key string) (string, error) {
	if err := ValidateStorageKey(key); err != nil {
		return "", err
	}
	target := filepath.Clean(filepath.Join(s.baseDir, filepath.FromSlash(key)))
	rel, err := filepath.Rel(s.baseDir, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: escapes base directory", ErrInvalidStorageKey)
	}
	return target, nil
}

func (s *LocalFSStorage) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := s.resolvePath(key)
	if err != nil {
		return err
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create attachment shard dir: %w", err)
	}

	// Create temporary file strictly inside the destination directory (never /tmp) so it works
	// on read_only: true root filesystems and guarantees atomic same-volume rename.
	tmpFile, err := os.CreateTemp(dir, ".upload-*.tmp")
	if err != nil {
		return fmt.Errorf("create attachment temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod attachment temp file: %w", err)
	}
	written, err := io.Copy(tmpFile, r)
	if err != nil {
		return fmt.Errorf("write attachment blob: %w", err)
	}
	if size >= 0 && written != size {
		return fmt.Errorf("attachment write size mismatch: wrote %d, expected %d", written, size)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("sync attachment temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close attachment temp file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("chmod attachment blob: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename attachment blob: %w", err)
	}
	cleanup = false
	return nil
}

func (s *LocalFSStorage) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	target, err := s.resolvePath(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrBlobNotFound
		}
		return nil, err
	}
	return f, nil
}

func (s *LocalFSStorage) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := s.resolvePath(key)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *LocalFSStorage) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	target, err := s.resolvePath(key)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(target)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// MemoryAttachmentStorage is a thread-safe in-memory AttachmentStorage for unit and E2E tests
// with zero filesystem side effects.
type MemoryAttachmentStorage struct {
	mu    sync.RWMutex
	blobs map[string][]byte
}

func NewMemoryAttachmentStorage() *MemoryAttachmentStorage {
	return &MemoryAttachmentStorage{
		blobs: make(map[string][]byte),
	}
}

func (m *MemoryAttachmentStorage) Driver() string {
	return "memory"
}

func (m *MemoryAttachmentStorage) Bucket() string {
	return ""
}

func (m *MemoryAttachmentStorage) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateStorageKey(key); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if size >= 0 && int64(len(data)) != size {
		return fmt.Errorf("attachment write size mismatch: wrote %d, expected %d", len(data), size)
	}
	m.mu.Lock()
	m.blobs[key] = data
	m.mu.Unlock()
	return nil
}

func (m *MemoryAttachmentStorage) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateStorageKey(key); err != nil {
		return nil, err
	}
	m.mu.RLock()
	data, ok := m.blobs[key]
	if ok {
		data = append([]byte(nil), data...)
	}
	m.mu.RUnlock()
	if !ok {
		return nil, ErrBlobNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *MemoryAttachmentStorage) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateStorageKey(key); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.blobs, key)
	m.mu.Unlock()
	return nil
}

func (m *MemoryAttachmentStorage) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ValidateStorageKey(key); err != nil {
		return false, err
	}
	m.mu.RLock()
	_, ok := m.blobs[key]
	m.mu.RUnlock()
	return ok, nil
}

// Count returns the number of blobs currently held in memory (test helper).
func (m *MemoryAttachmentStorage) Count() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.blobs)
}
