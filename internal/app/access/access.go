// Package access decides who may call the gateway. It keeps an in-memory
// snapshot of every active API key and its team, so authenticating a
// request costs a hash and a map lookup, never a database round trip. A
// Syncer keeps the snapshot current from the control plane's database.
package access

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/tenancy"
)

// ErrInvalidKey means the key is unknown, revoked or expired, or its team
// is archived. Callers are not told which.
var ErrInvalidKey = errors.New("invalid API key")

// Team is what the gateway needs to know about a caller's team.
type Team struct {
	ID           string
	Slug         string
	Limits       tenancy.Limits
	BudgetMicros int64 // monthly budget; 0 means none
}

// Caller is who made a request: the key it used and that key's team.
type Caller struct {
	KeyID string
	Team  Team
}

// Credential is an active key with its team, as the Loader reads it.
type Credential struct {
	KeyID     string
	KeyHash   string     // tenancy.HashKey of the plaintext
	ExpiresAt *time.Time // nil: never
	Team      Team
}

// Loader reads every active credential: keys not revoked, of teams not
// archived. postgres.Repository is one.
type Loader interface {
	Credentials(ctx context.Context) ([]Credential, error)
}

// Snapshot is a read-only view of the active credentials at one moment.
type Snapshot struct {
	byHash map[string]Credential
}

// NewSnapshot indexes credentials by key hash.
func NewSnapshot(credentials []Credential) *Snapshot {
	byHash := make(map[string]Credential, len(credentials))
	for _, credential := range credentials {
		byHash[credential.KeyHash] = credential
	}
	return &Snapshot{byHash: byHash}
}

// Authenticate returns the caller holding the key plaintext at now. The
// lookup is by SHA-256 of the key, so its timing reveals nothing about
// stored keys.
func (s *Snapshot) Authenticate(plaintext string, now time.Time) (Caller, error) {
	credential, ok := s.byHash[tenancy.HashKey(plaintext)]
	if !ok || (credential.ExpiresAt != nil && !now.Before(*credential.ExpiresAt)) {
		return Caller{}, ErrInvalidKey
	}
	return Caller{KeyID: credential.KeyID, Team: credential.Team}, nil
}

// Len is the number of active keys.
func (s *Snapshot) Len() int { return len(s.byHash) }

// Store holds the current snapshot. It is safe for concurrent use: readers
// never wait for a reload.
type Store struct {
	current  atomic.Pointer[Snapshot]
	loadedAt atomic.Int64 // Unix nanoseconds of the last load
}

// Current returns the latest snapshot, or nil before the first load.
func (s *Store) Current() *Snapshot { return s.current.Load() }

// Ready reports whether a snapshot has been loaded.
func (s *Store) Ready() bool { return s.current.Load() != nil }

// LoadedAt is when the current snapshot was loaded; false before the
// first load.
func (s *Store) LoadedAt() (time.Time, bool) {
	if !s.Ready() {
		return time.Time{}, false
	}
	return time.Unix(0, s.loadedAt.Load()), true
}

func (s *Store) set(snapshot *Snapshot, at time.Time) {
	s.loadedAt.Store(at.UnixNano())
	s.current.Store(snapshot)
}
