package access

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/tenancy"
)

const (
	plaintext = "sk-sy-test-key"
	waitFor   = 2 * time.Second
	tick      = 5 * time.Millisecond
)

var errDown = errors.New("database down")

// testNow is the clock every snapshot test reads.
func testNow() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }

func testTeam() Team {
	return Team{ID: "team-1", Slug: "support-assist", Limits: tenancy.Limits{RPS: 20, Burst: 40}, BudgetMicros: 300}
}

func credential(expiresAt *time.Time) Credential {
	return Credential{KeyID: "key-1", KeyHash: tenancy.HashKey(plaintext), ExpiresAt: expiresAt, Team: testTeam()}
}

func TestSnapshot_Authenticate(t *testing.T) {
	t.Parallel()
	now := testNow()
	later, earlier := now.Add(time.Hour), now.Add(-time.Hour)
	tests := map[string]struct {
		credentials []Credential
		key         string
		wantErr     error
	}{
		"valid key":           {credentials: []Credential{credential(nil)}, key: plaintext},
		"valid until later":   {credentials: []Credential{credential(&later)}, key: plaintext},
		"unknown key":         {credentials: []Credential{credential(nil)}, key: "sk-sy-other", wantErr: ErrInvalidKey},
		"expired key":         {credentials: []Credential{credential(&earlier)}, key: plaintext, wantErr: ErrInvalidKey},
		"expires exactly now": {credentials: []Credential{credential(&now)}, key: plaintext, wantErr: ErrInvalidKey},
		"revoked or archived": {credentials: nil, key: plaintext, wantErr: ErrInvalidKey}, // the loader leaves them out
		"empty key":           {credentials: []Credential{credential(nil)}, key: "", wantErr: ErrInvalidKey},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := NewSnapshot(tc.credentials).Authenticate(tc.key, now)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, Caller{KeyID: "key-1", Team: testTeam()}, got)
		})
	}
}

func TestStore_ReadyAfterFirstSnapshot(t *testing.T) {
	t.Parallel()
	var store Store
	assert.False(t, store.Ready())
	assert.Nil(t, store.Current())
	_, loaded := store.LoadedAt()
	assert.False(t, loaded, "no load time before the first load")
	store.set(NewSnapshot([]Credential{credential(nil)}), time.Now())
	assert.True(t, store.Ready())
	assert.Equal(t, 1, store.Current().Len())
}

// fakeLoader returns the credentials it holds, or fails while failing is set.
type fakeLoader struct {
	mu          sync.Mutex
	credentials []Credential
	failing     bool
	calls       int
}

func (f *fakeLoader) Credentials(context.Context) ([]Credential, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failing {
		return nil, errDown
	}
	return f.credentials, nil
}

func (f *fakeLoader) set(credentials []Credential, failing bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.credentials, f.failing = credentials, failing
}

func (f *fakeLoader) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// startSyncer runs a syncer until the test ends.
func startSyncer(t *testing.T, loader *fakeLoader, opts SyncerOptions) (*Store, chan struct{}) {
	t.Helper()
	store, changes := &Store{}, make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewSyncer(loader, store, opts, slog.New(slog.DiscardHandler)).Run(ctx, changes)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return store, changes
}

func keys(store *Store) int {
	if snapshot := store.Current(); snapshot != nil {
		return snapshot.Len()
	}
	return -1
}

func TestSyncer_RetriesTheFirstLoad(t *testing.T) {
	t.Parallel()
	loader := &fakeLoader{failing: true}
	store, _ := startSyncer(t, loader, SyncerOptions{Poll: time.Hour, Retry: tick})
	require.Eventually(t, func() bool { return loader.callCount() >= 2 }, waitFor, tick)
	assert.False(t, store.Ready(), "not ready while the database is down")

	loader.set([]Credential{credential(nil)}, false)
	require.Eventually(t, store.Ready, waitFor, tick)
}

func TestSyncer_RecordsWhenTheSnapshotWasLoaded(t *testing.T) {
	t.Parallel()
	loadedAt := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	store, _ := startSyncer(t, &fakeLoader{}, SyncerOptions{Poll: time.Hour, Now: func() time.Time { return loadedAt }})
	require.Eventually(t, store.Ready, waitFor, tick)
	at, ok := store.LoadedAt()
	require.True(t, ok)
	assert.True(t, loadedAt.Equal(at))
}

func TestSyncer_ReloadsOnChange(t *testing.T) {
	t.Parallel()
	loader := &fakeLoader{credentials: []Credential{credential(nil)}}
	store, changes := startSyncer(t, loader, SyncerOptions{Poll: time.Hour})
	require.Eventually(t, store.Ready, waitFor, tick)

	loader.set(nil, false) // the key was revoked
	changes <- struct{}{}
	require.Eventually(t, func() bool { return keys(store) == 0 }, waitFor, tick)
}

func TestSyncer_ReloadsOnPoll(t *testing.T) {
	t.Parallel()
	loader := &fakeLoader{}
	store, _ := startSyncer(t, loader, SyncerOptions{Poll: tick})
	require.Eventually(t, store.Ready, waitFor, tick)

	loader.set([]Credential{credential(nil)}, false)
	require.Eventually(t, func() bool { return keys(store) == 1 }, waitFor, tick)
}

func TestSyncer_KeepsTheSnapshotWhenAReloadFails(t *testing.T) {
	t.Parallel()
	loader := &fakeLoader{credentials: []Credential{credential(nil)}}
	store, changes := startSyncer(t, loader, SyncerOptions{Poll: time.Hour})
	require.Eventually(t, store.Ready, waitFor, tick)
	before := loader.callCount()

	loader.set(nil, true)
	changes <- struct{}{}
	require.Eventually(t, func() bool { return loader.callCount() > before }, waitFor, tick)
	assert.Equal(t, 1, keys(store), "the old snapshot still serves")
}
