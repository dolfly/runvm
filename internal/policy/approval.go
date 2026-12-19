package policy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// approval is one outstanding, single-use authorization. An ask mints one; the
// re-send with its id consumes it exactly once, after re-checking that the
// call still matches what was approved.
type approval struct {
	id          string
	agent       string
	env         string
	tool        string
	site        string
	fingerprint string
	createdAt   time.Time
}

// approvalStore holds outstanding approvals. It is bounded, so a caller that
// asks forever cannot grow memory without limit; the oldest unused approvals
// are evicted first.
type approvalStore struct {
	mu    sync.Mutex
	byID  map[string]approval
	order []string // insertion order, oldest first
}

// maxApprovals bounds outstanding approvals before eviction.
const maxApprovals = 1024

func newApprovalStore() *approvalStore {
	return &approvalStore{byID: make(map[string]approval)}
}

// put records one approval.
func (s *approvalStore) put(a approval) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[a.id] = a
	s.order = append(s.order, a.id)
	for len(s.order) > maxApprovals {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.byID, oldest)
	}
}

// take consumes an approval exactly once, returning it. The second take of the
// same id reports ok=false, so a replay cannot pass.
func (s *approvalStore) take(id string) (approval, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.byID[id]
	if !ok {
		return approval{}, false
	}
	delete(s.byID, id)
	return a, true
}

// len reports the number of outstanding approvals (for tests and status).
func (s *approvalStore) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byID)
}

// fingerprint is the binding of a call: what the approval re-check compares.
// It covers the tool, the target site and the raw arguments, so a change to
// any of them — including a target the arguments re-derive — reads as stale.
func fingerprint(call Call) string {
	h := sha256.New()
	h.Write([]byte(call.Tool))
	h.Write([]byte{0})
	h.Write([]byte(call.Site))
	h.Write([]byte{0})
	h.Write(call.Params)
	return hex.EncodeToString(h.Sum(nil))
}

// randomID returns n random bytes as hex (2n characters). It backs approval ids
// and process-instance identities; crypto/rand is not expected to fail.
func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand failure is not recoverable
	}
	return hex.EncodeToString(b)
}
