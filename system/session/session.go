package session

import (
	"crypto/rand"
	"encoding/base64"
	"time"

	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/system/ttlmap"
)

const (
	defaultTTL = 8 * time.Hour

	storeCapacity = 10000
)

// Session is an authenticated user session
type Session struct {
	Token     string
	Identity  contracts.Identity
	CreatedAt time.Time
	ExpiresAt time.Time
	Extra     any
}

// Store keeps sessions in memory with a TTL
type Store struct {
	ttl      time.Duration
	sessions *ttlmap.Map[string, *Session]
}

// NewStore creates a session store with the given TTL
func NewStore(ttl time.Duration) *Store {
	if ttl <= 0 {
		ttl = defaultTTL
	}

	return &Store{
		ttl: ttl,
		sessions: ttlmap.New[string, *Session](ttlmap.Options[string, *Session]{
			TTL:      ttl,
			Capacity: storeCapacity,
		}),
	}
}

// Create starts a new session and returns its token
func (s *Store) Create(id contracts.Identity) (string, error) {
	token, err := generateToken()
	if err != nil {
		return "", err
	}

	now := time.Now()
	s.sessions.Set(token, &Session{
		Token:     token,
		Identity:  id,
		CreatedAt: now,
		ExpiresAt: now.Add(s.ttl),
	})

	return token, nil
}

// Get returns the valid session of the token; expired sessions are removed lazily
func (s *Store) Get(token string) (*Session, bool) {
	return s.sessions.Get(token)
}

// Delete removes the session (logout)
func (s *Store) Delete(token string) {
	s.sessions.Delete(token)
}

// SetExtra puts a value into the opaque slot of an existing session
func (s *Store) SetExtra(token string, extra any) bool {
	sess, ok := s.sessions.Get(token)
	if !ok {
		return false
	}

	sess.Extra = extra

	return true
}

// GetExtra returns the value of the opaque slot
func (s *Store) GetExtra(token string) (any, bool) {
	sess, ok := s.sessions.Get(token)
	if !ok {
		return nil, false
	}

	return sess.Extra, true
}

func generateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}

	return base64.RawURLEncoding.EncodeToString(b), nil
}
