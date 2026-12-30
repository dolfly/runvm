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

// TestTokenBoundViewerReloadAfterTTL pins DO-807 F4: the token TTL bounds
// time-to-first-use only. Once a viewer is bound, that viewer stays bound (the
// viewer cookie carries its own TTL), so a reload after the token TTL elapsed
// must succeed, not come back "token expired".
func TestTokenBoundViewerReloadAfterTTL(t *testing.T) {
	s := NewTokenStore(100*time.Millisecond, nil)
	now := time.Now()
	s.now = func() time.Time { return now }

	tok, _ := s.Issue("sess-1", "op")
	if err := s.Consume(tok.Value, "viewer-a"); err != nil {
		t.Fatalf("first Consume: %v", err)
	}

	// Past the token TTL, within the (separate) viewer-cookie era.
	now = now.Add(150 * time.Millisecond)
	if err := s.Consume(tok.Value, "viewer-a"); err != nil {
		t.Fatalf("bound-viewer reload after TTL = %v, want nil", err)
	}
	if err := s.Authorize(tok.Value, "viewer-a"); err != nil {
		t.Fatalf("Authorize after TTL = %v, want nil", err)
	}
	// An expired token must still reject a *different* viewer.
	if err := s.Consume(tok.Value, "viewer-b"); !errors.Is(err, ErrTokenUsed) {
		t.Fatalf("foreign viewer after TTL = %v, want ErrTokenUsed", err)
	}
}

// TestTokenDoubleRevokeSingleAudit pins DO-807 F6: a repeated Revoke returns
// false and writes no duplicate "revoked" audit entry.
func TestTokenDoubleRevokeSingleAudit(t *testing.T) {
	a, err := NewAudit("")
	if err != nil {
		t.Fatalf("NewAudit: %v", err)
	}
	s := NewTokenStore(time.Minute, a)
	tok, _ := s.Issue("sess-1", "op")
	if !s.Revoke(tok.Value, "op") {
		t.Fatal("first Revoke = false")
	}
	if s.Revoke(tok.Value, "op") {
		t.Fatal("second Revoke = true, want false")
	}
	count := 0
	for _, e := range a.Entries() {
		if e.Action == "revoked" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("revoked audit entries = %d, want 1", count)
	}
}

// TestTokenExpiredUnconsumed lists only expired, unconsumed, unrevoked tokens.
func TestTokenExpiredUnconsumed(t *testing.T) {
	s := NewTokenStore(time.Minute, nil)
	now := time.Now()
	s.now = func() time.Time { return now }

	live, _ := s.Issue("sess-live", "op")
	cons, _ := s.Issue("sess-cons", "op")
	rev, _ := s.Issue("sess-rev", "op")
	if err := s.Consume(cons.Value, "v"); err != nil {
		t.Fatalf("Consume: %v", err)
	}
	s.Revoke(rev.Value, "op")

	now = now.Add(2 * time.Minute)
	got := s.ExpiredUnconsumed()
	want := map[string]bool{live.Value: true}
	if len(got) != 1 || !want[got[0]] {
		t.Fatalf("ExpiredUnconsumed = %v, want [%s]", got, live.Value)
	}
}
