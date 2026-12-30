package stream

import (
	"errors"
	"testing"
	"time"
)

func TestTokenOneTimeBinding(t *testing.T) {
	s := NewTokenStore(time.Minute, nil)
	tok, err := s.Issue("sess-1", "op")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if tok.Value == "" || tok.Target != "sess-1" {
		t.Fatalf("bad token: %+v", tok)
	}

	// First consume binds the token to the viewer and succeeds.
	if err := s.Consume(tok.Value, "viewer-a"); err != nil {
		t.Fatalf("first Consume: %v", err)
	}
	// A reload by the already-bound viewer is not a new use.
	if err := s.Consume(tok.Value, "viewer-a"); err != nil {
		t.Fatalf("re-Consume by bound viewer: %v", err)
	}
	// A second consume by anyone else must be refused: one-time token.
	if err := s.Consume(tok.Value, "viewer-b"); !errors.Is(err, ErrTokenUsed) {
		t.Fatalf("second Consume = %v, want ErrTokenUsed", err)
	}
	// Authorize passes only for the bound viewer.
	if err := s.Authorize(tok.Value, "viewer-a"); err != nil {
		t.Fatalf("Authorize(bound viewer): %v", err)
	}
	if err := s.Authorize(tok.Value, "viewer-b"); !errors.Is(err, ErrTokenUsed) {
		t.Fatalf("Authorize(other viewer) = %v, want ErrTokenUsed", err)
	}
}

func TestTokenExpiryAndRevoke(t *testing.T) {
	s := NewTokenStore(time.Minute, nil)
	now := time.Now()
	s.now = func() time.Time { return now }

	tok, _ := s.Issue("sess-1", "op")

	// Advance past the TTL: an unconsumed token must be refused as expired.
	now = now.Add(2 * time.Minute)
	if err := s.Consume(tok.Value, "viewer-a"); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expired Consume = %v, want ErrTokenExpired", err)
	}

	// A freshly issued token, revoked before use.
	now = time.Now()
	tok2, _ := s.Issue("sess-1", "op")
	if !s.Revoke(tok2.Value, "op") {
		t.Fatal("Revoke returned false for a live token")
	}
	if err := s.Consume(tok2.Value, "viewer-a"); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("revoked Consume = %v, want ErrTokenRevoked", err)
	}
	// Revoking an unknown token reports false.
	if s.Revoke("deadbeef", "op") {
		t.Fatal("Revoke returned true for an unknown token")
	}
}

func TestTokenPurge(t *testing.T) {
	s := NewTokenStore(time.Minute, nil)
	now := time.Now()
	s.now = func() time.Time { return now }

	_, _ = s.Issue("sess-1", "op") // will expire
	_, _ = s.Issue("sess-2", "op") // will expire
	if n := s.Purge(); n != 0 {
		t.Fatalf("Purge before TTL = %d, want 0", n)
	}
	now = now.Add(2 * time.Minute)
	if n := s.Purge(); n != 2 {
		t.Fatalf("Purge after TTL = %d, want 2", n)
	}
	if s.Len() != 0 {
		t.Fatalf("Len after purge = %d, want 0", s.Len())
	}
}
