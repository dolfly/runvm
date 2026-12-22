package tools

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/dolfly/runvm/internal/policy"
)

// Flag mutability categories. They are the whole safety model of
// runvm://system/flags: a flag is either changeable at runtime and takes
// effect immediately (runtime), read at startup only so a change needs a
// restart (restart), or a security gate / credential that must never be
// rewritten through this surface (locked). The console and the write API
// refuse anything that is not runtime.
const (
	MutabilityRuntime = "runtime"
	MutabilityRestart = "restart"
	MutabilityLocked  = "locked"
)

// Flag is one runtime configuration value exposed under runvm://system/flags.
// Value and Startup are the JSON values the client edits/reads; Type drives
// the console's input rendering, Mutability drives whether an edit entry
// exists at all, and Persistent says whether the value survives a restart
// (env/config) or is in-memory only (a runtime change, reset by restart).
type Flag struct {
	Name        string `json:"name"`
	Value       any    `json:"value"`
	Type        string `json:"type"`        // int | duration | bytes | string | bool
	Mutability  string `json:"mutability"`  // runtime | restart | locked
	Persistent  bool   `json:"persistent"`  // survives a restart, or in-memory only
	Description string `json:"description"` // what the flag does
	Startup     any    `json:"startup,omitempty"`
}

// limits returns the current Limits under the flags lock. It is the only way
// the runtime-editable flag reads reach the live value, so a change and a read
// can never tear.
func (s *Set) limits() Limits {
	s.flagsMu.Lock()
	defer s.flagsMu.Unlock()
	return s.Limits
}

// setLimits replaces Limits under the flags lock.
func (s *Set) setLimits(l Limits) {
	s.flagsMu.Lock()
	s.Limits = l
	s.flagsMu.Unlock()
}

// flags builds the full runtime flag list, values read live. Order is the
// presentation order: runtime-editable first, then restart-required, then the
// locked security gates and credentials.
func (s *Set) flags() []Flag {
	lim := s.limits()
	out := []Flag{
		{
			Name:        "limits.max_sessions",
			Value:       lim.MaxSessions,
			Type:        "int",
			Mutability:  MutabilityRuntime,
			Description: "Cap on live android+ios+h5 sessions together; 0 means unlimited.",
			Startup:     s.startupLimits.MaxSessions,
		},
		{
			Name:        "limits.idle_timeout",
			Value:       lim.IdleTimeout.String(),
			Type:        "duration",
			Mutability:  MutabilityRuntime,
			Description: "Sessions unused this long are reaped; 0 disables reaping.",
			Startup:     s.startupLimits.IdleTimeout.String(),
		},
	}

	// Restart-required: read once at startup, so a change here cannot take
	// effect until the process restarts. They are listed so the console shows
	// the boundary, but they have no write entry.
	if s.Resources != nil {
		out = append(out,
			Flag{
				Name:        "resources.max_size",
				Value:       s.Resources.MaxSize(),
				Type:        "bytes",
				Mutability:  MutabilityRestart,
				Persistent:  true,
				Description: "Per-file upload/write cap (RUNVM_RESOURCES_MAX_SIZE).",
			},
			Flag{
				Name:        "resources.dir",
				Value:       s.Resources.Root(),
				Type:        "string",
				Mutability:  MutabilityRestart,
				Persistent:  true,
				Description: "Writable resource root (RUNVM_RESOURCES_DIR).",
			},
		)
	} else {
		out = append(out, Flag{
			Name:        "resources.dir",
			Value:       "",
			Type:        "string",
			Mutability:  MutabilityRestart,
			Persistent:  true,
			Description: "Writable resource root (RUNVM_RESOURCES_DIR); store not configured.",
		})
	}

	dataDir := ""
	if s.Persist != nil {
		dataDir = s.Persist.Dir()
	}
	out = append(out, Flag{
		Name:        "data.dir",
		Value:       dataDir,
		Type:        "string",
		Mutability:  MutabilityRestart,
		Persistent:  true,
		Description: "Session ledger + browser profiles root (RUNVM_DATA_DIR).",
	})

	out = append(out, Flag{
		Name:        "policy.env",
		Value:       s.PolicyEnv,
		Type:        "string",
		Mutability:  MutabilityRestart,
		Persistent:  true,
		Description: "Environment identity the approval gate evaluates grants against (RUNVM_POLICY_ENV).",
	})

	// Locked: the approval/capability gate and the credentials. These are the
	// security boundary — the only sanctioned way to change policy is the
	// policy file / env, and credentials are set by the operator at launch.
	// Neither has a write entry here.
	cfg := s.policyConfig()
	out = append(out,
		Flag{
			Name:        "policy.default",
			Value:       string(cfg.Default),
			Type:        "string",
			Mutability:  MutabilityLocked,
			Persistent:  true,
			Description: "Default decision for a dangerous action (allow|ask|deny).",
		},
		Flag{
			Name:        "policy.allow_shell",
			Value:       cfg.AllowShell,
			Type:        "bool",
			Mutability:  MutabilityLocked,
			Persistent:  true,
			Description: "Whether the shell axis is enabled.",
		},
		Flag{
			Name:        "policy.allow_upload",
			Value:       cfg.AllowUpload,
			Type:        "bool",
			Mutability:  MutabilityLocked,
			Persistent:  true,
			Description: "Whether the upload axis is enabled.",
		},
		Flag{
			Name:        "policy.allow_credentials",
			Value:       cfg.AllowCredentials,
			Type:        "bool",
			Mutability:  MutabilityLocked,
			Persistent:  true,
			Description: "Whether the credentials axis is enabled.",
		},
	)

	consolePassword := "(unset)"
	if s.ConsolePasswordSet {
		consolePassword = "(set)"
	}
	token := "(unset)"
	if s.TokenSet {
		token = "(set)"
	}
	out = append(out,
		Flag{
			Name:        "console.username",
			Value:       s.ConsoleUser,
			Type:        "string",
			Mutability:  MutabilityLocked,
			Persistent:  true,
			Description: "Console login username; the value is never exposed in plaintext.",
		},
		Flag{
			Name:        "console.password",
			Value:       consolePassword,
			Type:        "string",
			Mutability:  MutabilityLocked,
			Persistent:  true,
			Description: "Whether a console password is configured; the value itself is never exposed.",
		},
		Flag{
			Name:        "mcp.token",
			Value:       token,
			Type:        "string",
			Mutability:  MutabilityLocked,
			Persistent:  true,
			Description: "Whether an MCP bearer token is required; the value itself is never exposed.",
		},
	)
	return out
}

// policyConfig returns the live approval-gate config, or the conservative
// defaults when no engine is installed (tests, or a policy-free build).
func (s *Set) policyConfig() policy.Config {
	if s.Policy != nil {
		return s.Policy.Config()
	}
	return policy.Config{Default: policy.DecisionAsk, AllowShell: true, AllowUpload: true, AllowCredentials: false}
}

// flagsData is the runvm://system/flags document.
func (s *Set) flagsData() map[string]any {
	return map[string]any{"flags": s.flags()}
}

// Flags returns the flags document for the console API.
func (s *Set) Flags() (map[string]any, error) {
	return s.flagsData(), nil
}

// flagByName returns the flag with the given name, values read live.
func (s *Set) flagByName(name string) (Flag, bool) {
	for _, f := range s.flags() {
		if f.Name == name {
			return f, true
		}
	}
	return Flag{}, false
}

// UpdateFlag applies a runtime change to one flag and returns the updated
// flag (as its JSON map). Only runtime-mutable flags can be changed; a
// restart-required or locked flag (policy gate, credentials) is refused, as
// is an unknown name or an invalid value, so this surface can never widen a
// security boundary.
func (s *Set) UpdateFlag(name string, raw json.RawMessage) (map[string]any, error) {
	f, ok := s.flagByName(name)
	if !ok {
		return nil, fmt.Errorf("unknown flag %q", name)
	}
	if f.Mutability != MutabilityRuntime {
		return nil, fmt.Errorf("flag %q is %s and cannot be changed at runtime", name, f.Mutability)
	}

	switch name {
	case "limits.max_sessions":
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, fmt.Errorf("limits.max_sessions: %v", err)
		}
		if n < 0 {
			return nil, fmt.Errorf("limits.max_sessions: must be >= 0 (0 means unlimited)")
		}
		lim := s.limits()
		lim.MaxSessions = n
		s.setLimits(lim)
	case "limits.idle_timeout":
		var ds string
		if err := json.Unmarshal(raw, &ds); err != nil {
			return nil, fmt.Errorf("limits.idle_timeout: %v", err)
		}
		d, err := time.ParseDuration(ds)
		if err != nil {
			return nil, fmt.Errorf("limits.idle_timeout: %v (use a Go duration like \"30m\", or \"0\" to disable)", err)
		}
		if d < 0 {
			return nil, fmt.Errorf("limits.idle_timeout: must not be negative")
		}
		lim := s.limits()
		lim.IdleTimeout = d
		s.setLimits(lim)
	}

	updated, ok := s.flagByName(name)
	if !ok {
		return nil, fmt.Errorf("flag %q not found after update", name)
	}
	b, err := json.Marshal(updated)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}
