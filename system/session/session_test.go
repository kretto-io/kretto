package session

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/internal/contracts"
)

// newTestIdentity builds an identity for a console session: method + name.
// Other login methods fill the same type with their own values.
func newTestIdentity(username string) contracts.Identity {
	return contracts.Identity{
		Method:   contracts.MethodSession,
		Username: username,
	}
}

// TestStore_CreateAndGet checks creating a session and getting it by token.
// After creation the session must be available with the correct username/token and an unexpired lifetime.
//
// Route: Create session -> Get session -> Check username/token/expires
func TestStore_CreateAndGet(t *testing.T) {
	store := NewStore(8 * time.Hour)

	token, err := store.Create(newTestIdentity("admin"))
	require.NoError(t, err)
	require.NotEmpty(t, token)

	sess, ok := store.Get(token)
	require.True(t, ok)
	assert.Equal(t, "admin", sess.Identity.Username)
	assert.Equal(t, contracts.MethodSession, sess.Identity.Method)
	assert.True(t, sess.Identity.IsUI())
	assert.Equal(t, token, sess.Token)
	assert.True(t, sess.ExpiresAt.After(time.Now()))
}

// TestStore_GetUnknownToken checks that getting a session by an unknown token returns false.
//
// Route: Get unknown token -> Check not found
func TestStore_GetUnknownToken(t *testing.T) {
	store := NewStore(8 * time.Hour)

	_, ok := store.Get("unknown-token")
	assert.False(t, ok)
}

// TestStore_GetExpired checks that an expired session is unavailable by token.
//
// Route: Create session with short TTL -> Wait -> Get session -> Check not found (expired)
func TestStore_GetExpired(t *testing.T) {
	store := NewStore(1 * time.Millisecond)

	token, err := store.Create(newTestIdentity("admin"))
	require.NoError(t, err)

	time.Sleep(10 * time.Millisecond)

	_, ok := store.Get(token)
	assert.False(t, ok)
}

// TestStore_Delete checks that a deleted session is unavailable by token (logout).
//
// Route: Create session -> Delete session -> Get session -> Check not found
func TestStore_Delete(t *testing.T) {
	store := NewStore(8 * time.Hour)

	token, err := store.Create(newTestIdentity("admin"))
	require.NoError(t, err)

	store.Delete(token)

	_, ok := store.Get(token)
	assert.False(t, ok)
}

// TestStore_TokensAreUnique checks that every new session gets a unique token.
//
// Route: Create session 1 -> Create session 2 -> Check tokens are different
func TestStore_TokensAreUnique(t *testing.T) {
	store := NewStore(8 * time.Hour)

	token1, err := store.Create(newTestIdentity("admin"))
	require.NoError(t, err)
	token2, err := store.Create(newTestIdentity("admin"))
	require.NoError(t, err)

	assert.NotEqual(t, token1, token2)
}

// TestStore_Extra checks the opaque slot: OSS stores the value but does not interpret it.
//
// Route: Create -> GetExtra(empty) -> SetExtra -> GetExtra -> Delete -> GetExtra(no session)
func TestStore_Extra(t *testing.T) {
	store := NewStore(time.Hour)

	token, err := store.Create(newTestIdentity("admin"))
	require.NoError(t, err)

	extra, ok := store.GetExtra(token)
	require.True(t, ok, "the session exists — ok must be true")
	assert.Nil(t, extra, "the value is not set — nil")

	type testExtra struct {
		Key    string
		Values []string
	}

	want := testExtra{Key: "any-value", Values: []string{"one", "two"}}
	require.True(t, store.SetExtra(token, want))

	got, ok := store.GetExtra(token)
	require.True(t, ok)
	assert.Equal(t, want, got)

	store.Delete(token)

	_, ok = store.GetExtra(token)
	assert.False(t, ok)

	assert.False(t, store.SetExtra(token, want), "SetExtra for a non-existent session returns false")
}
