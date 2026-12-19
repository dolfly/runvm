// Package policy implements runvm's approval and capability gate for dangerous
// tool actions.
//
// It layers two gates in front of a tool call:
//
//  1. a capability gate over three axes — shell, upload, credentials — that a
//     tool declares it needs, re-read from the current configuration on every
//     call rather than cached at startup;
//  2. an approval gate that classifies a call by action semantics (the four
//     dangerous-action categories) plus target and context, and returns one of
//     the five decision tiers: allow, ask, deny, stale, or grant.
//
// The decision tier is the only vocabulary the caller sees; the execution side
// (the tool handlers) has no interface that can approve a call. An ask is a
// structured result (approval_pending + approval_id) that the caller relays to
// a user, who re-sends the same call with that id. A grant is a standing
// authorization key scoped to agent × environment × site × action category and
// never lifts a rule-level ask or deny.
package policy

// Action is one dangerous-action category. The four names are the runvm
// subset of the Pinky policy Kind enum: deletions are folded into commit
// ("deletions and other commits").
type Action string

const (
	// ActionNone marks a tool that has no dangerous action: it is gated only by
	// the three-axis capability switches, never by the approval rules.
	ActionNone Action = ""
	// ActionCommit covers writes and deletions ("deletions and other commits").
	ActionCommit Action = "commit"
	// ActionPayment covers transfers of value.
	ActionPayment Action = "payment"
	// ActionChangeSetting covers runtime behaviour or configuration changes.
	ActionChangeSetting Action = "change_setting"
	// ActionInstallApp covers loading or installing code or an application.
	ActionInstallApp Action = "install_app"
)

// validAction reports whether a is one of the four dangerous-action categories.
func validAction(a Action) bool {
	switch a {
	case ActionCommit, ActionPayment, ActionChangeSetting, ActionInstallApp:
		return true
	}
	return false
}

// allActions lists the four categories in a stable order for iteration and
// documentation.
func allActions() []Action {
	return []Action{ActionCommit, ActionPayment, ActionChangeSetting, ActionInstallApp}
}

// Axis is a capability axis bitmask. A tool declares the axes it needs, and
// the gate denies the call when any needed axis is switched off.
type Axis uint8

const (
	// AxisShell covers running code: spawning processes, evaluating scripts,
	// driving a live session.
	AxisShell Axis = 1 << iota
	// AxisUpload covers writing files (the resource store, screenshots, PDFs).
	AxisUpload
	// AxisCredentials covers operating on persistent, authenticated state
	// (browser profiles that carry cookies and local storage).
	AxisCredentials
)

// String renders the axes as a compact, stable label for status output.
func (a Axis) String() string {
	switch a {
	case 0:
		return "none"
	case AxisShell:
		return "shell"
	case AxisUpload:
		return "upload"
	case AxisCredentials:
		return "credentials"
	case AxisShell | AxisUpload:
		return "shell|upload"
	case AxisShell | AxisCredentials:
		return "shell|credentials"
	case AxisUpload | AxisCredentials:
		return "upload|credentials"
	case AxisShell | AxisUpload | AxisCredentials:
		return "shell|upload|credentials"
	}
	return "unknown"
}

// Decision is one of the five result tiers of the policy judgement table.
type Decision string

const (
	// DecisionAllow lets the call proceed.
	DecisionAllow Decision = "allow"
	// DecisionAsk withholds the call pending a one-time approval. It is the
	// conservative default for dangerous actions with no matching rule.
	DecisionAsk Decision = "ask"
	// DecisionDeny refuses the call outright.
	DecisionDeny Decision = "deny"
	// DecisionStale reports that the pre-execution re-check failed: the target
	// or parameters changed between approval and re-send, so the action did not
	// happen.
	DecisionStale Decision = "stale"
	// DecisionGrant lets the call proceed because a standing grant key matched
	// (agent × environment × site × action). It never lifts a rule-level ask or
	// deny.
	DecisionGrant Decision = "grant"
)

// validRuleDecision reports whether d is a decision a config rule may name.
// stale and grant are runtime results, never rule outputs.
func validRuleDecision(d Decision) bool {
	switch d {
	case DecisionAllow, DecisionAsk, DecisionDeny:
		return true
	}
	return false
}

// Meta is a tool's static policy declaration. The zero value is a safe,
// read-only tool: no dangerous action and no capability axis.
type Meta struct {
	Action Action
	Axes   Axis
}

// CallContext is the argument-derived part of a call: the target site and the
// risk-context fields. It is filled by a tool's context function and merged
// with the static Meta into a full Call by the server.
type CallContext struct {
	// Axes are argument-derived capability axes, ORed with the tool's static
	// Meta.Axes (for axes that only apply when an argument is present, e.g.
	// credentials on a persistent profile).
	Axes Axis
	// Site is the target site or domain ("" = none). It is what rules and
	// grants match on, and what the approval re-check snapshots.
	Site string
	// Amount is the value at stake, for payment rules.
	Amount float64
	// NewTab reports whether the action opens a new tab / window.
	NewTab bool
	// Download reports whether the action triggers a download.
	Download bool
}

// Call is the full context of one tool call, assembled by the server from the
// tool's Meta, its context function, the connection identity and the raw
// arguments.
type Call struct {
	Agent string // connection-level minimal identity (stdio=process, HTTP=token-derived)
	Env   string // environment identity
	Tool  string

	Action Action
	Axes   Axis

	Site     string
	Amount   float64
	NewTab   bool
	Download bool

	// Params is the raw tool arguments. It feeds the approval fingerprint so a
	// re-send whose arguments changed is stale, not approved.
	Params []byte

	// ApprovalID, when set, marks this call as the re-send of a previously
	// asked call; the engine re-checks the binding before allowing it.
	ApprovalID string
}

// Outcome is the engine's answer for one call.
type Outcome struct {
	Decision   Decision `json:"decision"`
	ApprovalID string   `json:"approval_id,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}
