package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// engineFromConfig writes cfgText to a temp file and builds an engine over it.
// It is the shared fixture for the acceptance tests.
func engineFromConfig(t *testing.T, cfgText string) *Engine {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(path, []byte(cfgText), 0o600); err != nil {
		t.Fatalf("write policy: %v", err)
	}
	e, err := NewEngine(path)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return e
}

func callFor(action Action, site string) Call {
	return Call{
		Agent:  "stdio:agent-1",
		Env:    "dev",
		Tool:   "tool-" + string(action),
		Action: action,
		Site:   site,
		Params: []byte(`{"site":"` + site + `"}`),
	}
}

// TestDecisionTiersPerAction is acceptance criterion 1: every risk category
// has at least one allow, one ask and one deny path.
func TestDecisionTiersPerAction(t *testing.T) {
	cfg := `
default: ask
rules:
  # commit: allow on the safe site, deny on the blocked site, ask elsewhere
  - action: commit
    site: "trusted.example"
    decision: allow
  - action: commit
    site: "blocked.example"
    decision: deny
  # payment: amount-gated deny / allow, ask elsewhere
  - action: payment
    context: {amount_gt: 100}
    decision: deny
  - action: payment
    site: "pay.trusted.example"
    decision: allow
  # change_setting: allow on the admin site, deny elsewhere, ask for unknown
  - action: change_setting
    site: "admin.example"
    decision: allow
  - action: change_setting
    site: "*.evil.example"
    decision: deny
  # install_app: explicit ask on the grey site, allow on allowlist, deny on blocklist
  - action: install_app
    site: "grey.example"
    decision: ask
  - action: install_app
    site: "allow.example"
    decision: allow
  - action: install_app
    site: "block.example"
    decision: deny
`
	e := engineFromConfig(t, cfg)

	cases := []struct {
		action Action
		site   string
		want   Decision
	}{
		{ActionCommit, "trusted.example", DecisionAllow},
		{ActionCommit, "blocked.example", DecisionDeny},
		{ActionCommit, "other.example", DecisionAsk},

		{ActionPayment, "pay.trusted.example", DecisionAllow},
		{ActionPayment, "shop.example", DecisionDeny}, // amount_gt default 0 > 0? see below
		{ActionPayment, "small.example", DecisionAsk},

		{ActionChangeSetting, "admin.example", DecisionAllow},
		{ActionChangeSetting, "x.evil.example", DecisionDeny},
		{ActionChangeSetting, "random.example", DecisionAsk},

		{ActionInstallApp, "allow.example", DecisionAllow},
		{ActionInstallApp, "block.example", DecisionDeny},
		{ActionInstallApp, "grey.example", DecisionAsk},
	}
	for _, c := range cases {
		call := callFor(c.action, c.site)
		if c.action == ActionPayment && c.site == "shop.example" {
			call.Amount = 500 // exceeds amount_gt:100 → deny
		}
		got := e.Check(call)
		if got.Decision != c.want {
			t.Errorf("%s @ %s = %s, want %s", c.action, c.site, got.Decision, c.want)
		}
	}
}

// TestPaymentAmountGate covers the context constraint: a payment below the
// threshold is not denied by the amount rule.
func TestPaymentAmountGate(t *testing.T) {
	e := engineFromConfig(t, `
default: ask
rules:
  - action: payment
    context: {amount_gt: 100}
    decision: deny
`)
	high := callFor(ActionPayment, "shop.example")
	high.Amount = 500
	if got := e.Check(high).Decision; got != DecisionDeny {
		t.Errorf("high payment = %s, want deny", got)
	}
	low := callFor(ActionPayment, "shop.example")
	low.Amount = 50
	if got := e.Check(low).Decision; got != DecisionAsk {
		t.Errorf("low payment = %s, want ask (no rule matches)", got)
	}
}

// TestDefaultIsAsk enforces the hard constraint that the default is ask, never
// allow, for a dangerous action with no rule or grant.
func TestDefaultIsAsk(t *testing.T) {
	e := NewDefaultEngine()
	got := e.Check(callFor(ActionInstallApp, "anything.example"))
	if got.Decision != DecisionAsk {
		t.Fatalf("default decision = %s, want ask", got.Decision)
	}
	if got.ApprovalID == "" {
		t.Error("ask outcome must carry an approval_id")
	}
}

// TestSafeActionAlwaysAllowed checks that a tool with no dangerous action
// category is not gated by the approval rules.
func TestSafeActionAlwaysAllowed(t *testing.T) {
	e := engineFromConfig(t, `
default: ask
rules:
  - action: commit
    site: "*"
    decision: deny
`)
	got := e.Check(Call{Agent: "a", Env: "dev", Tool: "runvm_status", Action: ActionNone})
	if got.Decision != DecisionAllow {
		t.Errorf("safe action = %s, want allow", got.Decision)
	}
}

// TestRuleLevelAskIsApprovable checks that a rule-level ask mints an approval
// id like the default ask, so it can be approved by a re-send.
func TestRuleLevelAskIsApprovable(t *testing.T) {
	e := engineFromConfig(t, `
default: ask
rules:
  - action: install_app
    site: "grey.example"
    decision: ask
    reason: "manual review for grey sites"
`)
	call := callFor(ActionInstallApp, "grey.example")
	first := e.Check(call)
	if first.Decision != DecisionAsk || first.ApprovalID == "" {
		t.Fatalf("rule-level ask = %+v, want ask with approval_id", first)
	}
	if first.Reason != "manual review for grey sites" {
		t.Errorf("ask reason = %q, want the rule's reason", first.Reason)
	}
	// The re-send must be approvable.
	call.ApprovalID = first.ApprovalID
	if got := e.Check(call).Decision; got != DecisionAllow {
		t.Errorf("rule-level ask re-send = %s, want allow", got)
	}
}

// TestDenyReasonNonEmpty covers the 🟡 finding: a rule-level deny must return
// a non-empty reason the caller can show a user, from the rule's own wording
// or a default.
func TestDenyReasonNonEmpty(t *testing.T) {
	e := engineFromConfig(t, `
default: ask
rules:
  - action: commit
    site: "blocked.example"
    decision: deny
  - action: payment
    site: "no-pay.example"
    decision: deny
    reason: "payments to this site are forbidden"
`)
	def := e.Check(callFor(ActionCommit, "blocked.example"))
	if def.Decision != DecisionDeny || def.Reason == "" {
		t.Errorf("deny without rule reason = %+v, want deny with a default reason", def)
	}
	custom := e.Check(callFor(ActionPayment, "no-pay.example"))
	if custom.Reason != "payments to this site are forbidden" {
		t.Errorf("deny with rule reason = %q, want the rule's reason", custom.Reason)
	}
}

// TestApprovalExpires checks that a pending approval is single-use in time as
// well as in count: past its TTL the re-send is refused.
func TestApprovalExpires(t *testing.T) {
	e := NewDefaultEngine()
	call := callFor(ActionCommit, "x.example")
	first := e.Check(call)
	if first.Decision != DecisionAsk {
		t.Fatalf("first = %s, want ask", first.Decision)
	}
	// Age the approval past its TTL (same package: reach the store directly).
	e.approvals.mu.Lock()
	a := e.approvals.byID[first.ApprovalID]
	a.createdAt = time.Now().Add(-approvalTTL - time.Second)
	e.approvals.byID[first.ApprovalID] = a
	e.approvals.mu.Unlock()

	call.ApprovalID = first.ApprovalID
	got := e.Check(call)
	if got.Decision != DecisionDeny {
		t.Fatalf("expired approval = %s, want deny", got.Decision)
	}
	if !strings.Contains(got.Reason, "expired") {
		t.Errorf("expired reason = %q, want it to mention expiry", got.Reason)
	}
}

// TestAxisGate covers the three-axis capability switches: a disabled axis
// denies the call before any rule or grant can admit it.
func TestAxisGate(t *testing.T) {
	e := engineFromConfig(t, `
default: ask
allow_shell: true
allow_upload: false
allow_credentials: true
`)
	if got := e.Check(Call{Agent: "a", Env: "dev", Tool: "w", Action: ActionCommit, Axes: AxisUpload}).Decision; got != DecisionDeny {
		t.Errorf("upload axis off = %s, want deny", got)
	}
	if got := e.Check(Call{Agent: "a", Env: "dev", Tool: "w", Action: ActionCommit, Axes: AxisShell}).Decision; got != DecisionAsk {
		t.Errorf("shell axis on, no rule = %s, want ask", got)
	}
}

// TestApprovalSingleUseAndReplay checks the single-use binding and its replay
// protection.
func TestApprovalSingleUseAndReplay(t *testing.T) {
	e := NewDefaultEngine()
	call := callFor(ActionCommit, "example.com")
	first := e.Check(call)
	if first.Decision != DecisionAsk || first.ApprovalID == "" {
		t.Fatalf("first = %+v, want ask with approval_id", first)
	}
	// Re-send the identical call with the approval id: allow, once.
	call.ApprovalID = first.ApprovalID
	if got := e.Check(call).Decision; got != DecisionAllow {
		t.Fatalf("approved re-send = %s, want allow", got)
	}
	// A replay of the same id must not pass.
	if got := e.Check(call).Decision; got != DecisionDeny {
		t.Errorf("replayed approval = %s, want deny", got)
	}
}

// TestStaleOnChangedTarget is acceptance criterion 2: between approval and
// re-send the target changed, so the result is stale and the action must not
// happen.
func TestStaleOnChangedTarget(t *testing.T) {
	e := NewDefaultEngine()
	call := callFor(ActionCommit, "example.com")
	first := e.Check(call)
	if first.Decision != DecisionAsk {
		t.Fatalf("first = %s, want ask", first.Decision)
	}
	// Same approval id, different site: stale.
	changed := callFor(ActionCommit, "other.com")
	changed.ApprovalID = first.ApprovalID
	got := e.Check(changed)
	if got.Decision != DecisionStale {
		t.Fatalf("changed target = %s, want stale", got.Decision)
	}
}

// TestStaleOnChangedParams checks that a parameter change (not just the site)
// also reads as stale.
func TestStaleOnChangedParams(t *testing.T) {
	e := NewDefaultEngine()
	call := callFor(ActionCommit, "example.com")
	first := e.Check(call)
	changed := callFor(ActionCommit, "example.com")
	changed.Params = []byte(`{"site":"example.com","amount":1}`)
	changed.ApprovalID = first.ApprovalID
	if got := e.Check(changed).Decision; got != DecisionStale {
		t.Fatalf("changed params = %s, want stale", got)
	}
}

// TestGrantScope is acceptance criterion 3: a grant for site A cannot be used
// for site B, and never lifts a rule-level ask or deny.
func TestGrantScope(t *testing.T) {
	cfg := `
default: ask
rules:
  # rule-level deny: the grant must not lift it
  - action: commit
    site: "forbidden.example"
    decision: deny
  # rule-level ask: the grant must not lift it
  - action: change_setting
    site: "asked.example"
    decision: ask
grants:
  - agent: "stdio:agent-1"
    env: "dev"
    site: "granted.example"
    action: commit
`
	e := engineFromConfig(t, cfg)

	// Grant hit: default-ask upgraded to grant.
	got := e.Check(callFor(ActionCommit, "granted.example"))
	if got.Decision != DecisionGrant {
		t.Fatalf("granted site = %s, want grant", got.Decision)
	}
	// Same agent/env/action, different site: no grant.
	if got := e.Check(callFor(ActionCommit, "other.example")).Decision; got != DecisionAsk {
		t.Errorf("other site = %s, want ask (grant must not leak)", got)
	}
	// Grant must not lift a rule-level deny.
	if got := e.Check(callFor(ActionCommit, "forbidden.example")).Decision; got != DecisionDeny {
		t.Errorf("rule deny under grant = %s, want deny", got)
	}
	// Grant is action-scoped: a different category on the granted site is not granted.
	// (change_setting on granted.example has no grant and no rule → ask)
	if got := e.Check(callFor(ActionChangeSetting, "granted.example")).Decision; got != DecisionAsk {
		t.Errorf("different action on granted site = %s, want ask", got)
	}
	// Grant must not lift a rule-level ask (change_setting @ asked.example).
	if got := e.Check(callFor(ActionChangeSetting, "asked.example")).Decision; got != DecisionAsk {
		t.Errorf("rule ask under grant = %s, want ask", got)
	}
}

// TestGrantDimensionScope checks the other three dimensions of the grant
// tuple: agent and environment must match exactly.
func TestGrantDimensionScope(t *testing.T) {
	e := engineFromConfig(t, `
default: ask
grants:
  - agent: "stdio:agent-1"
    env: "dev"
    site: "s.example"
    action: install_app
`)
	base := Call{Env: "dev", Tool: "t", Action: ActionInstallApp, Site: "s.example", Params: []byte(`{}`)}
	base.Agent = "stdio:agent-1"
	if got := e.Check(base).Decision; got != DecisionGrant {
		t.Fatalf("matching agent = %s, want grant", got)
	}
	base.Agent = "stdio:agent-2"
	if got := e.Check(base).Decision; got != DecisionAsk {
		t.Errorf("different agent = %s, want ask", got)
	}
	base.Agent = "stdio:agent-1"
	base.Env = "prod"
	if got := e.Check(base).Decision; got != DecisionAsk {
		t.Errorf("different env = %s, want ask", got)
	}
}

// TestRuleFirstMatchWins documents that rules evaluate in order and the first
// match decides.
func TestRuleFirstMatchWins(t *testing.T) {
	e := engineFromConfig(t, `
default: ask
rules:
  - action: commit
    site: "*.example.com"
    decision: deny
  - action: commit
    site: "ok.example.com"
    decision: allow
`)
	if got := e.Check(callFor(ActionCommit, "ok.example.com")).Decision; got != DecisionDeny {
		t.Errorf("first-match-wins = %s, want deny (first rule)", got)
	}
}

// TestHotReload checks that an edit to the policy file takes effect without a
// rebuild.
func TestHotReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("default: ask\n")
	e, err := NewEngine(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Check(callFor(ActionCommit, "x.example")).Decision; got != DecisionAsk {
		t.Fatalf("before edit = %s, want ask", got)
	}
	write("default: deny\n")
	e.forceReloadForTest()
	if got := e.Check(callFor(ActionCommit, "x.example")).Decision; got != DecisionDeny {
		t.Errorf("after edit = %s, want deny", got)
	}
}

// forceReloadForTest bypasses the stat cooldown so the hot-reload test is not
// timing-dependent.
func (e *Engine) forceReloadForTest() {
	e.mu.Lock()
	e.lastStat = e.lastStat.Add(-statCooldown)
	e.mu.Unlock()
	e.maybeReload()
}

// TestBadReloadKeepsLastGood checks that a broken edit keeps the previous
// config and records the error instead of dropping protection.
func TestBadReloadKeepsLastGood(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("default: deny\n")
	e, err := NewEngine(path)
	if err != nil {
		t.Fatal(err)
	}
	write("default: not-a-decision\n")
	if err := e.Reload(); err == nil {
		t.Fatal("Reload of broken config should error")
	}
	if got := e.Check(callFor(ActionCommit, "x.example")).Decision; got != DecisionDeny {
		t.Errorf("after broken edit = %s, want deny (last good kept)", got)
	}
	if e.LoadError() == nil {
		t.Error("LoadError should report the broken edit")
	}
}

// TestConfigValidation covers the failure modes of a malformed file.
func TestConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
		want string
	}{
		{"bad default", "default: nope\n", "default"},
		{"bad rule action", "rules:\n  - action: frob\n    decision: allow\n", "action"},
		{"bad rule decision", "rules:\n  - action: commit\n    decision: grant\n", "decision"},
		{"grant missing env", "grants:\n  - agent: a\n    env: \"\"\n    site: s\n    action: commit\n", "grant"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := NewEngine(writeTemp(t, c.cfg)); err == nil {
				t.Errorf("NewEngine should fail")
			} else if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q should mention %q", err, c.want)
			}
		})
	}
}

// TestJSONConfig checks that the JSON form parses identically.
func TestJSONConfig(t *testing.T) {
	jsonCfg := `{"default":"ask","allow_upload":false,"rules":[{"action":"commit","site":"*","decision":"deny"}]}`
	e := engineFromConfig(t, jsonCfg)
	if got := e.Check(callFor(ActionCommit, "x.example")).Decision; got != DecisionDeny {
		t.Errorf("JSON config commit = %s, want deny", got)
	}
	if got := e.Check(Call{Agent: "a", Env: "d", Tool: "w", Action: ActionCommit, Axes: AxisUpload}).Decision; got != DecisionDeny {
		t.Errorf("JSON config upload axis = %s, want deny", got)
	}
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestSiteGlob documents the site matching semantics used by rules and grants.
func TestSiteGlob(t *testing.T) {
	cases := []struct {
		pattern, site string
		want          bool
	}{
		{"", "anything", true},
		{"*", "anything", true},
		{"*", "", false},
		{"*.example.com", "a.example.com", true},
		{"*.example.com", "a.b.example.com", true},
		{"*.example.com", "example.com", false},
		{"example.com", "example.com", true},
		{"example.com", "Example.COM", true},
		{"example.com", "other.com", false},
	}
	for _, c := range cases {
		if got := siteMatches(c.pattern, c.site); got != c.want {
			t.Errorf("siteMatches(%q, %q) = %v, want %v", c.pattern, c.site, got, c.want)
		}
	}
}
