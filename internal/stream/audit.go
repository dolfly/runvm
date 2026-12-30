package stream

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

// defaultAuditCap bounds the in-memory audit ring so a busy server cannot grow
// it without bound; the durable copy (when a file is configured) is append-only
// and unbounded.
const defaultAuditCap = 1024

// Audit is an in-memory ring of live-view events with an optional JSONL file
// sink. It records who, when, which target, and the result of every token and
// stream lifecycle event, so a rejected token is always explainable after the
// fact (acceptance criterion 4).
type Audit struct {
	mu      sync.Mutex
	entries []Entry
	cap     int
	file    *os.File
}

// Entry is one audit record.
type Entry struct {
	Time   time.Time `json:"time"`
	Who    string    `json:"who"`
	Target string    `json:"target"`
	Action string    `json:"action"`
	Detail string    `json:"detail,omitempty"`
}

// NewAudit returns an in-memory audit log, optionally appending to path as
// JSONL. A path that cannot be opened is not fatal: the in-memory ring still
// records, and callers see the error rather than a silent gap.
func NewAudit(path string) (*Audit, error) {
	a := &Audit{cap: defaultAuditCap}
	if path == "" {
		return a, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return a, err
	}
	a.file = f
	return a, nil
}

// Record appends one event.
func (a *Audit) Record(who, target, action, detail string) {
	e := Entry{Time: time.Now().UTC(), Who: who, Target: target, Action: action, Detail: detail}
	a.mu.Lock()
	a.entries = append(a.entries, e)
	if len(a.entries) > a.cap {
		a.entries = a.entries[len(a.entries)-a.cap:]
	}
	if a.file != nil {
		b, err := json.Marshal(e)
		if err == nil {
			_, _ = a.file.Write(append(b, '\n'))
		}
	}
	a.mu.Unlock()
}

// Entries returns a copy of the ring, oldest first.
func (a *Audit) Entries() []Entry {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Entry, len(a.entries))
	copy(out, a.entries)
	return out
}

// Close flushes and closes the file sink, if any.
func (a *Audit) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file != nil {
		err := a.file.Close()
		a.file = nil
		return err
	}
	return nil
}
