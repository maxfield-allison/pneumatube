// Package resulthandle stores bounded JSON results for reuse by the same caller and profile.
package resulthandle

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	idBytes            = 24
	idLength           = 32 // 24 random bytes encoded with unpadded base64url.
	maxScopeFieldBytes = 256
)

var (
	// ErrInvalidScope means the caller did not supply a bounded profile and principal.
	ErrInvalidScope = errors.New("result handle requires a profile and a caller identity")
	// ErrInvalidValue means the result is not valid UTF-8 JSON.
	ErrInvalidValue = errors.New("result handle requires a JSON value")
	// ErrValueTooLarge means the result exceeds the individual byte limit.
	ErrValueTooLarge = errors.New("result exceeds the handle value limit")
	// ErrCapacity means the store has reached its entry or total payload byte limit.
	ErrCapacity = errors.New("result handle store is full")
)

// Limits bounds live entries, retained JSON bytes, and the lifetime after each put.
type Limits struct {
	MaxEntries    int
	MaxTotalBytes int
	MaxValueBytes int
	TTL           time.Duration
}

// Scope identifies an authenticated caller and profile. Principal is an opaque identifier
// derived by the caller from trusted context. Neither field should contain a credential.
// Both fields take 1 to 256 bytes and are matched exactly.
type Scope struct {
	Profile   string
	Principal string
}

// Descriptor is the opaque reference and type-only metadata of a stored JSON value.
type Descriptor struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Bytes int    `json:"bytes"`
}

type entry struct {
	scope   Scope
	value   json.RawMessage
	stored  time.Time
	expires time.Time
}

// Store keeps JSON values in memory for a fixed lifetime. It is safe for concurrent use.
// Create it with New. The store has no background worker and reclaims expired entries on puts.
type Store struct {
	limits Limits
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]entry
	bytes   int
}

// New creates an empty store. All bounds are required. MaxValueBytes must fit MaxTotalBytes.
func New(limits Limits) (*Store, error) {
	if limits.MaxEntries <= 0 || limits.MaxTotalBytes <= 0 || limits.MaxValueBytes <= 0 || limits.TTL <= 0 {
		return nil, errors.New("result handle limits and lifetime must be positive")
	}
	if limits.MaxValueBytes > limits.MaxTotalBytes {
		return nil, errors.New("result handle value limit exceeds the store byte limit")
	}
	return &Store{limits: limits, now: time.Now, entries: make(map[string]entry)}, nil
}

// Put copies the complete JSON value into the store, stored now. A full store retains its
// live entries and refuses new ones until there is space.
func (s *Store) Put(scope Scope, value json.RawMessage) (Descriptor, error) {
	return s.put(scope, value, func(now time.Time) time.Time { return now })
}

// PutDerived is Put for a value made from stored values, the oldest of which was stored at
// oldest; a zero oldest means that time is unknown. The entry keeps that stored time, so that
// storing old data again does not make it look new. Its lifetime still starts now.
func (s *Store) PutDerived(scope Scope, value json.RawMessage, oldest time.Time) (Descriptor, error) {
	return s.put(scope, value, func(time.Time) time.Time { return oldest })
}

func (s *Store) put(scope Scope, value json.RawMessage, storedAt func(now time.Time) time.Time) (Descriptor, error) {
	switch {
	case !scope.valid():
		return Descriptor{}, ErrInvalidScope
	case len(value) > s.limits.MaxValueBytes:
		return Descriptor{}, ErrValueTooLarge
	case !utf8.Valid(value) || !json.Valid(value):
		return Descriptor{}, ErrInvalidValue
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for id, saved := range s.entries {
		if !now.Before(saved.expires) {
			s.remove(id, saved)
		}
	}
	if len(s.entries) >= s.limits.MaxEntries || len(value) > s.limits.MaxTotalBytes-s.bytes {
		return Descriptor{}, ErrCapacity
	}

	var random [idBytes]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Descriptor{}, fmt.Errorf("generating a result handle: %w", err)
	}
	id := base64.RawURLEncoding.EncodeToString(random[:])
	if _, exists := s.entries[id]; exists {
		return Descriptor{}, errors.New("generating a unique result handle failed")
	}
	s.entries[id] = entry{
		scope:   Scope{Profile: strings.Clone(scope.Profile), Principal: strings.Clone(scope.Principal)},
		value:   bytes.Clone(value),
		stored:  storedAt(now),
		expires: now.Add(s.limits.TTL),
	}
	s.bytes += len(value)
	return Descriptor{ID: id, Type: rootType(value), Bytes: len(value)}, nil
}

// ValidID reports whether id has the form of an ID this package makes. Check it before an ID from
// a script goes anywhere but the store, such as into a URL.
func ValidID(id string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return err == nil && len(id) == idLength && len(raw) == idBytes
}

// Get returns an independent copy of an unexpired value in scope, and when it was stored
// (zero when unknown; see PutDerived). Missing, expired and out-of-scope handles all produce
// the same result. Reads do not renew the lifetime.
func (s *Store) Get(scope Scope, id string) (value json.RawMessage, stored time.Time, found bool) {
	if !scope.valid() || len(id) != idLength {
		return nil, time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, found := s.entries[id]
	if !found || saved.scope != scope {
		return nil, time.Time{}, false
	}
	if !s.now().Before(saved.expires) {
		s.remove(id, saved)
		return nil, time.Time{}, false
	}
	return bytes.Clone(saved.value), saved.stored, true
}

func (s *Store) remove(id string, saved entry) {
	delete(s.entries, id)
	s.bytes -= len(saved.value)
}

func (scope Scope) valid() bool {
	return len(scope.Profile) > 0 && len(scope.Profile) <= maxScopeFieldBytes &&
		len(scope.Principal) > 0 && len(scope.Principal) <= maxScopeFieldBytes
}

// rootType runs only after validation and can use the first non-whitespace byte.
func rootType(value json.RawMessage) string {
	switch bytes.TrimSpace(value)[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	default:
		return "number"
	}
}
