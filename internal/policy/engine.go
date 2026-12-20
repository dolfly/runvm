package policy

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Engine evaluates tool calls against the configured policy.
//
// It holds the current resolved Config in an atomic snapshot and re-reads the
// policy file before deciding, so a hot-reloaded edit takes effect without a
// restart. The judgement itself is an in-memory pure function: no network
// round-trip, and the file change check is throttled so the hot path stays
// cheap.
type Engine struct {
	path string

	// mu guards the reload bookkeeping (lastStat/lastMod/lastSize/lastErr).
	// cfg is an atomic pointer so Check can read it without taking mu.
	mu       sync.Mutex
	cfg      atomic.Pointer[Config]
	lastStat time.Time
	lastMod  time.Time
	lastSize int64
	lastErr  error

	approvals *approvalStore
}

// statCooldown bounds how often Check re-stats the policy file, keeping the
// hot path cheap while still picking up edits within the cooldown window.
const statCooldown = 250 * time.Millisecond

// NewDefaultEngine builds an engine over the environment defaults only (no
// policy file). Dangerous actions default to ask.
func NewDefaultEngine() *Engine {
	cfg, err := defaultConfig()
	if err != nil {
		// defaultConfig cannot fail for valid constants, but keep a last resort.
		cfg = Config{Default: DecisionAsk, AllowShell: true, AllowUpload: true}
	}
	return newEngine("", cfg, err)
}

// NewEngine builds an engine over the policy file at path, loading it now and
// failing on an invalid initial file. The file is re-read on later changes.
func NewEngine(path string) (*Engine, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := parseConfig(data)
	if err != nil {
		return nil, err
	}
	e := newEngine(path, cfg, nil)
	if fi, err := os.Stat(path); err == nil {
		e.lastMod, e.lastSize = fi.ModTime(), fi.Size()
	}
	return e, nil
}

func newEngine(path string, cfg Config, loadErr error) *Engine {
	e := &Engine{path: path, approvals: newApprovalStore(), lastErr: loadErr}
	e.cfg.Store(&cfg)
	return e
}

// Reload re-reads the policy file now. On a parse error it keeps the last good
// config and records the error, so a bad edit cannot silently drop protection.
func (e *Engine) Reload() error {
	if e.path == "" {
		return nil
	}
	data, err := os.ReadFile(e.path)
	if err != nil {
		e.setErr(err)
		return err
	}
	cfg, err := parseConfig(data)
	if err != nil {
		e.setErr(err)
		return err
	}
	e.cfg.Store(&cfg)
	e.setErr(nil)
	e.mu.Lock()
	if fi, err := os.Stat(e.path); err == nil {
		e.lastMod, e.lastSize = fi.ModTime(), fi.Size()
	}
	e.mu.Unlock()
	return nil
}

// maybeReload re-reads the file when it has changed since the last check,
// throttled by statCooldown so the hot path does not stat on every call.
func (e *Engine) maybeReload() {
	if e.path == "" {
		return
	}
	now := time.Now()
	e.mu.Lock()
	if now.Sub(e.lastStat) < statCooldown {
		e.mu.Unlock()
		return
	}
	e.lastStat = now
	e.mu.Unlock()

	fi, err := os.Stat(e.path)
	if err != nil {
		return // file gone or unreadable: keep the last good config
	}
	e.mu.Lock()
	changed := !fi.ModTime().Equal(e.lastMod) || fi.Size() != e.lastSize
	e.mu.Unlock()
	if !changed {
		return
	}
	_ = e.Reload() // Reload records the error itself
}

func (e *Engine) setErr(err error) {
	e.mu.Lock()
	e.lastErr = err
	e.mu.Unlock()
}

// Config returns the current resolved snapshot (for status and tests).
func (e *Engine) Config() Config { return *e.cfg.Load() }

// LoadError returns the last reload/parse error, if any, so runvm_status can
// report that the policy is running on its last good config.
func (e *Engine) LoadError() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastErr
}

// Path returns the configured policy file path ("" when env-only).
func (e *Engine) Path() string { return e.path }

// Check decides one tool call. It re-reads the current config (subject to the
// stat cooldown) so switches, rules and grants are never cached at startup.
func (e *Engine) Check(call Call) Outcome {
	e.maybeReload()
	cfg := e.Config()

	// 1. Capability gate: any needed axis switched off denies the call
	// regardless of rules or grants.
	if reason, ok := axisDenied(cfg, call.Axes); ok {
		return Outcome{Decision: DecisionDeny, Reason: reason}
	}

	// 2. A re-send with an approval id consumes the single-use approval after
	// re-checking the binding (TOCTOU guard).
	if call.ApprovalID != "" {
		return e.checkApproval(call)
	}

	// 3. A safe action is always allowed: it has no dangerous-action category,
	// so no rule or grant can name it.
	if call.Action == ActionNone {
		return Outcome{Decision: DecisionAllow}
	}

	// 4. Explicit rules, first match wins. An ask here goes through the same
	// mint-approval flow as the default ask, so a rule-level ask is approvable.
	if r, ok := matchRule(cfg, call); ok {
		return e.decide(call, r.Decision, r.Reason)
	}

	// 5. No rule matched: the default applies. A standing grant may upgrade a
	// default ask for its exact agent×env×site×action scope only.
	if grantMatches(cfg.Grants, call) && cfg.Default == DecisionAsk {
		return Outcome{Decision: DecisionGrant, Reason: "standing grant"}
	}
	return e.decide(call, cfg.Default, "")
}

// decide turns a rule/default decision into an outcome, minting an approval
// when the decision is ask.
func (e *Engine) decide(call Call, d Decision, reason string) Outcome {
	switch d {
	case DecisionAllow:
		return Outcome{Decision: DecisionAllow}
	case DecisionDeny:
		if reason == "" {
			reason = fmt.Sprintf("denied by policy: %s", call.Action)
		}
		return Outcome{Decision: DecisionDeny, Reason: reason}
	default: // ask
		id := randomID(16)
		e.approvals.put(approval{
			id:          id,
			agent:       call.Agent,
			env:         call.Env,
			tool:        call.Tool,
			site:        call.Site,
			fingerprint: fingerprint(call),
			createdAt:   time.Now(),
		})
		if reason == "" {
			reason = "approval required"
		}
		return Outcome{Decision: DecisionAsk, ApprovalID: id, Reason: reason}
	}
}

// checkApproval validates and consumes a re-send. A mismatch between what was
// approved and what is now being asked returns stale and the action must not
// run; an expired or unknown id is refused.
func (e *Engine) checkApproval(call Call) Outcome {
	a, status := e.approvals.take(call.ApprovalID)
	switch status {
	case takeExpired:
		return Outcome{Decision: DecisionDeny, Reason: "approval expired; ask again"}
	case takeNotFound:
		return Outcome{Decision: DecisionDeny, Reason: "approval not found or already used (single-use)"}
	}
	if a.agent != call.Agent || a.env != call.Env || a.tool != call.Tool || a.site != call.Site || a.fingerprint != fingerprint(call) {
		return Outcome{Decision: DecisionStale, ApprovalID: call.ApprovalID, Reason: "target or parameters changed since approval; re-approve"}
	}
	return Outcome{Decision: DecisionAllow, Reason: "approved"}
}

// axisDenied reports the first disabled axis a call needs.
func axisDenied(cfg Config, axes Axis) (string, bool) {
	switch {
	case axes&AxisShell != 0 && !cfg.AllowShell:
		return "capability axis shell is disabled", true
	case axes&AxisUpload != 0 && !cfg.AllowUpload:
		return "capability axis upload is disabled", true
	case axes&AxisCredentials != 0 && !cfg.AllowCredentials:
		return "capability axis credentials is disabled", true
	}
	return "", false
}

// matchRule returns the first rule whose action, site and context all match.
func matchRule(cfg Config, call Call) (Rule, bool) {
	for _, r := range cfg.Rules {
		if r.Action != call.Action {
			continue
		}
		if !siteMatches(r.Site, call.Site) {
			continue
		}
		if !contextMatches(r.Context, call) {
			continue
		}
		return r, true
	}
	return Rule{}, false
}

// grantMatches reports whether a standing grant covers the call. All four
// dimensions must match; site supports glob patterns like rules do.
func grantMatches(grants []Grant, call Call) bool {
	for _, g := range grants {
		if g.Action != call.Action {
			continue
		}
		if g.Agent != call.Agent || g.Env != call.Env {
			continue
		}
		if !siteMatches(g.Site, call.Site) {
			continue
		}
		return true
	}
	return false
}

// contextMatches reports whether a rule's context constraints all hold. A nil
// context constrains nothing.
func contextMatches(c *RuleContext, call Call) bool {
	if c == nil {
		return true
	}
	if c.AmountGT != nil && !(call.Amount > *c.AmountGT) {
		return false
	}
	if c.AmountGTE != nil && !(call.Amount >= *c.AmountGTE) {
		return false
	}
	if c.NewTab != nil && call.NewTab != *c.NewTab {
		return false
	}
	if c.Download != nil && call.Download != *c.Download {
		return false
	}
	return true
}

// siteMatches reports whether site matches pattern: an empty pattern matches
// anything, and otherwise a '*' glob (e.g. "*.example.com"). Matching is
// case-insensitive, since hosts are.
func siteMatches(pattern, site string) bool {
	if pattern == "" {
		return true
	}
	// A bare "*" matches any site that actually has a target, not the
	// absence of one: a rule scoped to a site should not fire when the call
	// names no target at all.
	if pattern == "*" {
		return site != ""
	}
	return globMatch(strings.ToLower(pattern), strings.ToLower(site))
}

// globMatch implements '*' wildcard matching. It is the classic iterative
// two-pointer algorithm, so long inputs cannot blow the stack.
func globMatch(pattern, s string) bool {
	p, q := 0, 0
	star, match := -1, 0
	for q < len(s) {
		switch {
		case p < len(pattern) && pattern[p] == s[q]:
			p++
			q++
		case p < len(pattern) && pattern[p] == '*':
			star = p
			match = q
			p++
		default:
			if star == -1 {
				return false
			}
			p = star + 1
			match++
			q = match
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
