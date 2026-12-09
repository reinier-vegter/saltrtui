// Package cache persists small application-local JSON records: the shared
// release update check and the bounded per-context Jobs badge cache. Records
// are schema-versioned and may be guarded by a fixed lifetime evaluated at
// read time.
package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	schemaVersion  = 1
	updateCheckTTL = time.Hour

	// JobBadgeTTL is the fixed lifetime of one persisted conclusive Jobs
	// badge. Reading a badge never extends its lifetime.
	JobBadgeTTL = 48 * time.Hour
)

// ErrNotFound distinguishes an absent cache file from an unreadable one.
var ErrNotFound = errors.New("cache entry not found")

// ErrUnsupportedSchema indicates a cache file written by an incompatible version.
var ErrUnsupportedSchema = errors.New("unsupported cache schema")

// ErrExpired indicates that a cache entry exists but is outside its fixed
// lifetime at the time it was read.
var ErrExpired = errors.New("cache entry expired")

// UpdateCheck records the most recent GitHub release lookup.
type UpdateCheck struct {
	CheckedAt     time.Time `json:"checkedAt"`
	LatestVersion string    `json:"latestVersion"`
}

// Entry is one versioned cache value with the time it was last written.
type Entry[T any] struct {
	Value     T
	UpdatedAt time.Time
}

type entryEnvelope[T any] struct {
	SchemaVersion int       `json:"schemaVersion"`
	UpdatedAt     time.Time `json:"updatedAt"`
	Value         T         `json:"value"`
}

// Store provides access to the local, application-wide saltrtui cache. The
// mutex serializes in-process writers; atomic rename keeps readers safe.
type Store struct {
	directory string
	mu        sync.Mutex
}

// NewStore creates a store rooted at the user's cache directory, independent
// of any active Salt master configuration.
func NewStore() (*Store, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user cache directory: %w", err)
	}
	return &Store{directory: filepath.Join(cacheDir, "saltrtui")}, nil
}

// LoadEntry reads a versioned record without applying a lifetime check.
func LoadEntry[T any](s *Store, name string) (Entry[T], error) {
	var envelope entryEnvelope[T]
	if err := s.load(name, &envelope); err != nil {
		return Entry[T]{}, err
	}
	if envelope.SchemaVersion != schemaVersion {
		return Entry[T]{}, fmt.Errorf("%s: %w: %d", name, ErrUnsupportedSchema, envelope.SchemaVersion)
	}
	return Entry[T]{Value: envelope.Value, UpdatedAt: envelope.UpdatedAt}, nil
}

// SaveEntry atomically writes a versioned record and its accepted time.
func SaveEntry[T any](s *Store, name string, value T, updatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.save(name, entryEnvelope[T]{SchemaVersion: schemaVersion, UpdatedAt: updatedAt, Value: value})
}

// LoadTTL reads a versioned record and returns it only while it is valid at
// now for ttl. It returns ErrExpired for a zero, future-dated, or older time.
func LoadTTL[T any](s *Store, name string, now time.Time, ttl time.Duration) (Entry[T], error) {
	entry, err := LoadEntry[T](s, name)
	if err != nil {
		return Entry[T]{}, err
	}
	if !ValidAt(entry.UpdatedAt, now, ttl) {
		return Entry[T]{}, fmt.Errorf("%s: %w", name, ErrExpired)
	}
	return entry, nil
}

// ValidAt reports whether a record accepted at updatedAt is usable at now for
// the fixed lifetime ttl. Future, zero, and non-positive lifetimes are invalid.
func ValidAt(updatedAt, now time.Time, ttl time.Duration) bool {
	return ttl > 0 && !updatedAt.IsZero() && !updatedAt.After(now) && now.Sub(updatedAt) <= ttl
}

// LoadUpdateCheck reads the most recent release lookup.
func (s *Store) LoadUpdateCheck() (UpdateCheck, error) {
	entry, err := LoadEntry[UpdateCheck](s, "update-check.json")
	if err != nil {
		return UpdateCheck{}, err
	}
	return entry.Value, nil
}

// SaveUpdateCheck atomically saves the most recent release lookup.
func (s *Store) SaveUpdateCheck(check UpdateCheck) error {
	return SaveEntry(s, "update-check.json", check, check.CheckedAt)
}

// IsUpdateCheckFresh reports whether a release lookup was attempted within an hour.
func IsUpdateCheckFresh(check UpdateCheck, now time.Time) bool {
	return ValidAt(check.CheckedAt, now, updateCheckTTL)
}

func (s *Store) load(name string, destination any) error {
	contents, err := os.ReadFile(filepath.Join(s.directory, name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: %w", name, ErrNotFound)
		}
		return fmt.Errorf("read %s: %w", name, err)
	}
	if err := json.Unmarshal(contents, destination); err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}
	return nil
}

func (s *Store) save(name string, value any) error {
	contents, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}
	contents = append(contents, '\n')
	if err := os.MkdirAll(s.directory, 0o700); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}

	temporary, err := os.CreateTemp(s.directory, "."+name+"-*")
	if err != nil {
		return fmt.Errorf("create temporary %s: %w", name, err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)

	if _, err := temporary.Write(contents); err != nil {
		temporary.Close()
		return fmt.Errorf("write temporary %s: %w", name, err)
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("sync temporary %s: %w", name, err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary %s: %w", name, err)
	}
	if err := os.Rename(temporaryName, filepath.Join(s.directory, name)); err != nil {
		return fmt.Errorf("replace %s: %w", name, err)
	}
	return nil
}
