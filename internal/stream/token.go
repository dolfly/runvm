package stream

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// Token is the handle a viewer presents. Value is the random part that goes in
// the URL path; the full link is "<scheme>://<host>/v/<Value>".
type Token struct {
	Value     string
	Target    string
	ExpiresAt time.Time
}

// tokenState is the mutable half of a token: whether it was consumed, revoked,
// and which viewer cookie it bound to on first use.
type tokenState struct {
	target   string
	issued   time.Time
	expires  time.Time
	consumed bool
	viewer   string
	revoked  bool
}

// TokenStore issues and validates one-time tokens. A token is consumed by
// exactly one viewer: the first Consume binds it to a viewer cookie, and any
// later use is refused and audited.
type TokenStore struct {
	mu     sync.Mutex
	tokens map[string]*tokenState
	audit  *Audit
	ttl    time.Duration
	now    func() time.Time
}

// NewTokenStore returns an empty store with the given token TTL and audit sink
// (nil audit is tolerated: events are simply dropped, but the store still
// enforces the lifecycle).
func NewTokenStore(ttl time.Duration, audit *Audit) *TokenStore {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &TokenStore{
		tokens: map[string]*tokenState{},
		audit:  audit,
		ttl:    ttl,
		now:    time.Now,
	}
}

func (s *TokenStore) record(who, target, action, detail string) {
	if s.audit != nil {
		s.audit.Record(who, target, action, detail)
	}
}

// Issue mints a fresh token for target. who identifies the operator that asked
// for it (console user, not the future viewer).
func (s *TokenStore) Issue(target, who string) (Token, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Token{}, err
	}
	value := hex.EncodeToString(b[:])
	now := s.now()
	s.mu.Lock()
	s.tokens[value] = &tokenState{target: target, issued: now, expires: now.Add(s.ttl)}
	s.mu.Unlock()
	s.record(who, target, "issued", "")
	return Token{Value: value, Target: target, ExpiresAt: now.Add(s.ttl)}, nil
}

// Consume performs the one-time exchange: the first valid use binds viewer and
// succeeds; any further use fails with a reason. The reason is one of the
// exported sentinel errors and is audited.
func (s *TokenStore) Consume(value, viewer string) error {
	s.mu.Lock()
	st, ok := s.tokens[value]
	if !ok {
		s.mu.Unlock()
		s.record(viewer, "", "rejected", ErrNoSuchToken.Error())
		return ErrNoSuchToken
	}
	target := st.target
	switch {
	case st.revoked:
		s.mu.Unlock()
		s.record(viewer, target, "rejected", ErrTokenRevoked.Error())
		return ErrTokenRevoked
	case s.now().After(st.expires):
		delete(s.tokens, value)
		s.mu.Unlock()
		s.record(viewer, target, "rejected", ErrTokenExpired.Error())
		return ErrTokenExpired
	case st.consumed:
		if st.viewer == viewer {
			s.mu.Unlock()
			return nil // a reload by the already-bound viewer is not a new use
		}
		s.mu.Unlock()
		s.record(viewer, target, "rejected", ErrTokenUsed.Error())
		return ErrTokenUsed
	}
	st.consumed = true
	st.viewer = viewer
	s.mu.Unlock()
	s.record(viewer, target, "consumed", "")
	return nil
}

// Authorize checks that value was consumed and is bound to viewer. It is the
// gate the signaling endpoint re-runs on every offer, so a stolen URL cannot
// reuse the token even after the real viewer consumed it.
func (s *TokenStore) Authorize(value, viewer string) error {
	s.mu.Lock()
	st, ok := s.tokens[value]
	s.mu.Unlock()
	if !ok {
		return ErrNoSuchToken
	}
	if st.revoked {
		return ErrTokenRevoked
	}
	if !st.consumed {
		return ErrTokenUsed // consumed on the viewer page before signaling
	}
	if st.viewer != viewer {
		return ErrTokenUsed // a different cookie than the one that consumed it
	}
	return nil
}

// Revoke invalidates a token immediately; returns whether it existed.
func (s *TokenStore) Revoke(value, who string) bool {
	s.mu.Lock()
	st, ok := s.tokens[value]
	if ok && !st.revoked {
		st.revoked = true
	}
	target := ""
	if st != nil {
		target = st.target
	}
	s.mu.Unlock()
	if ok {
		s.record(who, target, "revoked", "")
	}
	return ok
}

// Target reports the target bound to a token, when known.
func (s *TokenStore) Target(value string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.tokens[value]
	if !ok {
		return "", false
	}
	return st.target, true
}

// Purge drops expired, unconsumed tokens. Called opportunistically; the TTL is
// also enforced on Consume, so this only reclaims memory.
func (s *TokenStore) Purge() int {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for v, st := range s.tokens {
		if !st.consumed && now.After(st.expires) {
			delete(s.tokens, v)
			n++
		}
	}
	return n
}

// Len reports the number of live (not purged) tokens.
func (s *TokenStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.tokens)
}
