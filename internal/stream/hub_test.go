package stream

import (
	"errors"
	"testing"
	"time"
)

func testFactory(w, h int) SourceFactory {
	return func(target string) (Source, error) {
		if target == "" {
			return nil, ErrNoFrameSource
		}
		return NewTestSource(w, h, time.Millisecond), nil
	}
}

func TestHubCreateConsumeRevoke(t *testing.T) {
	h := NewHub(Config{TokenTTL: time.Minute}, nil, testFactory(4, 4))
	defer h.Close()

	tok, err := h.Create("sess-1", "op")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	target, err := h.Consume(tok.Value, "viewer-a")
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	if target != "sess-1" {
		t.Fatalf("Consume target = %q, want sess-1", target)
	}

	// Second consume refused: one-time token.
	if _, err := h.Consume(tok.Value, "viewer-b"); !errors.Is(err, ErrTokenUsed) {
		t.Fatalf("second Consume = %v, want ErrTokenUsed", err)
	}

	// Revoke tears the stream down and the token is gone.
	if !h.Revoke(tok.Value, "op") {
		t.Fatal("Revoke returned false")
	}
	if _, err := h.Consume(tok.Value, "viewer-a"); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("Consume after revoke = %v, want ErrTokenRevoked", err)
	}
}

func TestHubCreateUnknownTarget(t *testing.T) {
	h := NewHub(Config{}, nil, testFactory(4, 4))
	defer h.Close()
	if _, err := h.Create("", "op"); !errors.Is(err, ErrNoFrameSource) {
		t.Fatalf("Create(empty target) = %v, want ErrNoFrameSource", err)
	}
}

func TestHubAuditWithSink(t *testing.T) {
	a, err := NewAudit("")
	if err != nil {
		t.Fatalf("NewAudit: %v", err)
	}
	h := NewHub(Config{TokenTTL: time.Minute}, a, testFactory(4, 4))
	defer h.Close()

	tok, _ := h.Create("sess-1", "op")
	_, _ = h.Consume(tok.Value, "viewer-a")
	_, _ = h.Consume(tok.Value, "viewer-b") // rejected

	actions := map[string]bool{}
	for _, e := range h.Audit() {
		actions[e.Action] = true
	}
	if !actions["issued"] || !actions["consumed"] || !actions["rejected"] {
		t.Fatalf("audit actions missing: %v", actions)
	}
}
