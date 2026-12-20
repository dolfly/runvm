package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Environment variables that provide the defaults the policy file may
// override. The file is the primary source; these only fill in what it does
// not set, so a deployment can flip the conservative defaults without editing
// a file.
const (
	envPolicyDefault    = "RUNVM_POLICY_DEFAULT"
	envAllowShell       = "RUNVM_POLICY_ALLOW_SHELL"
	envAllowUpload      = "RUNVM_POLICY_ALLOW_UPLOAD"
	envAllowCredentials = "RUNVM_POLICY_ALLOW_CREDENTIALS"
)

// DefaultEnv is the environment identity when RUNVM_POLICY_ENV is unset.
const DefaultEnv = "default"

// Rule is one explicit policy rule, evaluated first-match-wins in order.
type Rule struct {
	// Action is the dangerous-action category the rule targets (required).
	Action Action `json:"action" yaml:"action"`
	// Site is a site pattern: exact host, a glob ("*.example.com"), or empty
	// for "any site". "" matches a call with no site too.
	Site string `json:"site,omitempty" yaml:"site,omitempty"`
	// Context, when set, constrains the rule to calls whose context fields
	// hold.
	Context *RuleContext `json:"context,omitempty" yaml:"context,omitempty"`
	// Decision is one of allow / ask / deny.
	Decision Decision `json:"decision" yaml:"decision"`
	// Reason, when set, is the explanation returned to the caller on deny
	// (and on ask). Empty means the engine uses a default wording.
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`
}

// RuleContext constrains a rule to a context band. A nil field is unset and
// does not constrain.
type RuleContext struct {
	AmountGT  *float64 `json:"amount_gt,omitempty" yaml:"amount_gt,omitempty"`
	AmountGTE *float64 `json:"amount_gte,omitempty" yaml:"amount_gte,omitempty"`
	NewTab    *bool    `json:"new_tab,omitempty" yaml:"new_tab,omitempty"`
	Download  *bool    `json:"download,omitempty" yaml:"download,omitempty"`
}

// Grant is a standing authorization key. It lets a call proceed where the
// default would otherwise ask, scoped to all four dimensions. A grant never
// lifts an explicit rule-level ask or deny.
type Grant struct {
	Agent  string `json:"agent" yaml:"agent"`
	Env    string `json:"env" yaml:"env"`
	Site   string `json:"site" yaml:"site"`
	Action Action `json:"action" yaml:"action"`
}

// Config is the resolved policy snapshot the engine evaluates against: the
// concrete switches and the rules/grants in file order.
type Config struct {
	// Default is the decision for a dangerous action no rule matches: ask is
	// the conservative default, allow and deny are the explicit alternatives.
	Default Decision `json:"default"`

	AllowShell       bool `json:"allow_shell"`
	AllowUpload      bool `json:"allow_upload"`
	AllowCredentials bool `json:"allow_credentials"`

	Rules  []Rule  `json:"rules"`
	Grants []Grant `json:"grants"`
}

// fileConfig is the on-disk shape. The axis switches are pointers so "unset"
// (fall back to the environment default) stays distinguishable from an
// explicit false.
type fileConfig struct {
	Default          Decision `json:"default" yaml:"default"`
	AllowShell       *bool    `json:"allow_shell" yaml:"allow_shell"`
	AllowUpload      *bool    `json:"allow_upload" yaml:"allow_upload"`
	AllowCredentials *bool    `json:"allow_credentials" yaml:"allow_credentials"`
	Rules            []Rule   `json:"rules" yaml:"rules"`
	Grants           []Grant  `json:"grants" yaml:"grants"`
}

// defaultConfig returns the environment-only defaults, the conservative
// baseline used when no policy file is configured.
func defaultConfig() (Config, error) {
	return resolve(fileConfig{})
}

// parseConfig decodes one policy file, detecting JSON vs YAML by content: a
// JSON object starts with '{'. YAML is the superset, so it is the fallback.
func parseConfig(data []byte) (Config, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		// An empty file is the same as "no file": env defaults only.
		return defaultConfig()
	}
	var fc fileConfig
	var err error
	if trimmed[0] == '{' {
		err = json.Unmarshal(trimmed, &fc)
	} else {
		err = yaml.Unmarshal(trimmed, &fc)
	}
	if err != nil {
		return Config{}, fmt.Errorf("parse policy: %w", err)
	}
	return resolve(fc)
}

// resolve turns the on-disk shape into a concrete Config, applying environment
// defaults and validating every field.
func resolve(fc fileConfig) (Config, error) {
	cfg := Config{
		Default:          Decision(strings.TrimSpace(string(fc.Default))),
		AllowShell:       envBool(envAllowShell, true),
		AllowUpload:      envBool(envAllowUpload, true),
		AllowCredentials: envBool(envAllowCredentials, false),
		Rules:            fc.Rules,
		Grants:           fc.Grants,
	}
	if fc.AllowShell != nil {
		cfg.AllowShell = *fc.AllowShell
	}
	if fc.AllowUpload != nil {
		cfg.AllowUpload = *fc.AllowUpload
	}
	if fc.AllowCredentials != nil {
		cfg.AllowCredentials = *fc.AllowCredentials
	}

	if cfg.Default == "" {
		cfg.Default = Decision(strings.TrimSpace(os.Getenv(envPolicyDefault)))
	}
	if cfg.Default == "" {
		cfg.Default = DecisionAsk
	}
	if !validRuleDecision(cfg.Default) {
		return Config{}, fmt.Errorf("policy: default %q must be allow, ask or deny", cfg.Default)
	}

	for i, r := range cfg.Rules {
		if !validAction(r.Action) {
			return Config{}, fmt.Errorf("policy: rule %d: action %q is not one of commit|payment|change_setting|install_app", i, r.Action)
		}
		if !validRuleDecision(r.Decision) {
			return Config{}, fmt.Errorf("policy: rule %d: decision %q must be allow, ask or deny", i, r.Decision)
		}
	}
	for i, g := range cfg.Grants {
		if !validAction(g.Action) {
			return Config{}, fmt.Errorf("policy: grant %d: action %q is not one of commit|payment|change_setting|install_app", i, g.Action)
		}
		if strings.TrimSpace(g.Agent) == "" || strings.TrimSpace(g.Env) == "" || strings.TrimSpace(g.Site) == "" {
			return Config{}, fmt.Errorf("policy: grant %d: agent, env and site must all be set (a grant is scoped to agent×environment×site×action)", i)
		}
	}
	return cfg, nil
}

// envBool reads a boolean environment variable with a default. Accepts
// 1/0, true/false, yes/no and on/off, case-insensitive.
func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	// An unrecognised value is a misconfiguration; fall back to the default.
	return def
}
