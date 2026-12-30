package stream

import (
	"sync"
	"time"
)

// SourceFactory turns a target (an h5 session id) into a frame Source. The
// caller wires it to the live h5 store; it exists so the hub stays free of a
// dependency on any backend.
type SourceFactory func(target string) (Source, error)

// Hub is the registry of live views: it mints tokens, builds streams, and owns
// their lifecycle. One hub serves the whole `runvm http` process.
type Hub struct {
	cfg     Config
	tokens  *TokenStore
	audit   *Audit
	factory SourceFactory

	mu      sync.Mutex
	streams map[string]*Stream

	done      chan struct{}
	closeOnce sync.Once
}

// NewHub builds a hub with defaults applied for any zero Config field.
func NewHub(cfg Config, audit *Audit, factory SourceFactory) *Hub {
	if cfg.TokenTTL <= 0 {
		cfg.TokenTTL = 5 * time.Minute
	}
	if cfg.Width <= 0 {
		cfg.Width = 1280
	}
	if cfg.Height <= 0 {
		cfg.Height = 720
	}
	if cfg.FPS <= 0 {
		cfg.FPS = 15
	}
	h := &Hub{
		cfg:     cfg,
		tokens:  NewTokenStore(cfg.TokenTTL, audit),
		audit:   audit,
		factory: factory,
		streams: map[string]*Stream{},
		done:    make(chan struct{}),
	}
	go h.reapLoop()
	return h
}

// Create opens a frame source for target, mints a one-time token and registers
// the stream. who is the console operator asking for the link (audited).
func (h *Hub) Create(target, who string) (Token, error) {
	src, err := h.factory(target)
	if err != nil {
		return Token{}, err
	}
	tok, err := h.tokens.Issue(target, who)
	if err != nil {
		_ = src.Close()
		return Token{}, err
	}
	s := newStream(tok, src, h.cfg, h.audit, time.Now)
	h.mu.Lock()
	h.streams[tok.Value] = s
	h.mu.Unlock()
	return tok, nil
}

// Consume performs the one-time token exchange and returns the target the
// token points at. It is called when the viewer first opens the URL.
func (h *Hub) Consume(token, viewer string) (string, error) {
	if err := h.tokens.Consume(token, viewer); err != nil {
		return "", err
	}
	target, _ := h.tokens.Target(token)
	return target, nil
}

// Signal authorizes the viewer and runs the offer/answer exchange, returning
// the complete answer SDP for the viewer to set as its remote description.
func (h *Hub) Signal(token, viewer string, offer []byte) ([]byte, error) {
	if err := h.tokens.Authorize(token, viewer); err != nil {
		return nil, err
	}
	h.mu.Lock()
	s := h.streams[token]
	h.mu.Unlock()
	if s == nil {
		return nil, ErrNoSuchToken
	}
	return s.Signal(viewer, offer)
}

// Revoke invalidates a token and tears down its stream, if any.
func (h *Hub) Revoke(token, who string) bool {
	h.mu.Lock()
	s := h.streams[token]
	delete(h.streams, token)
	h.mu.Unlock()
	if s != nil {
		s.Close()
	}
	return h.tokens.Revoke(token, who)
}

// Close closes every stream and the audit sink. It is the process shutdown
// path; after it the hub serves nothing.
func (h *Hub) Close() {
	h.closeOnce.Do(func() { close(h.done) })
	h.mu.Lock()
	streams := make([]*Stream, 0, len(h.streams))
	for _, s := range h.streams {
		streams = append(streams, s)
	}
	h.streams = map[string]*Stream{}
	h.mu.Unlock()
	for _, s := range streams {
		s.Close()
	}
	if h.audit != nil {
		_ = h.audit.Close()
	}
}

// reapLoop periodically reclaims streams whose token expired without a first
// use. Without it an expired token that no one ever opens leaks its encoder
// and frame source until process shutdown.
func (h *Hub) reapLoop() {
	interval := h.cfg.TokenTTL / 2
	if interval < time.Second {
		interval = time.Second
	}
	if interval > time.Minute {
		interval = time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-h.done:
			return
		case <-t.C:
			h.reapExpired()
		}
	}
}

func (h *Hub) reapExpired() {
	for _, v := range h.tokens.ExpiredUnconsumed() {
		h.mu.Lock()
		s := h.streams[v]
		delete(h.streams, v)
		h.mu.Unlock()
		if s != nil {
			s.Close()
		}
	}
	h.tokens.Purge()
}

// Audit returns the current audit ring, oldest first.
func (h *Hub) Audit() []Entry {
	if h.audit == nil {
		return nil
	}
	return h.audit.Entries()
}
