package h5

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// WebBrain page-control capability.
//
// runvm's H5 backend is a plain WebKit view with no extension runtime, so the
// WebBrain content scripts (assets/h5/webbrain/accessibility-tree.js and
// content.js, copied verbatim from webbrain-one/webbrain under GPL-3.0-or-later)
// are loaded as ordinary page scripts through shim.js, which stubs
// chrome.runtime, captures the onMessage handlers the scripts register, and
// exposes window.__webbrainRun(action, params). The webbrain MCP tool then
// dispatches the same actions the extension's agent loop uses.

// webbrainDir resolves the directory holding the WebBrain scripts. It follows
// the same asset convention as the Android backend: RUNVM_ASSETS overrides the
// default relative "assets".
func webbrainDir() string {
	base := "assets"
	if v := os.Getenv("RUNVM_ASSETS"); v != "" {
		base = v
	}
	return filepath.Join(base, "h5", "webbrain")
}

// webbrainFiles is the load order: the shim must install the chrome.runtime
// stub and listener capture before the scripts register their handlers,
// accessibility-tree.js must load before content.js references it, and
// actionability.js (runvm's own MIT module) sits between them so it can wrap
// the ref minting/lookup exports accessibility-tree.js defines.
var webbrainFiles = []string{"shim.js", "accessibility-tree.js", "actionability.js", "content.js"}

// webbrainPresent reports whether the script directory is usable.
func webbrainPresent(dir string) bool {
	for _, f := range webbrainFiles {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return false
		}
	}
	return true
}

// webbrainReadyJS is the cheap guard the webbrain tool evaluates before every
// call: if a full navigation dropped the injected globals, re-inject first.
const webbrainReadyJS = `(window.__webbrainReady === true && typeof window.__generateAccessibilityTree === 'function') ? 'ready' : 'missing'`

const webbrainActionTimeout = 60 * time.Second

// InjectWebbrain evaluates the WebBrain content scripts in the page (in load
// order) and reports which file failed, if any.
func InjectWebbrain(ctx context.Context, s *Session) error {
	dir := webbrainDir()
	if !webbrainPresent(dir) {
		return fmt.Errorf("webbrain assets not found in %s (set RUNVM_ASSETS to the repo root, or run from the repo root)", dir)
	}
	for _, name := range webbrainFiles {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("webbrain: read %s: %w", name, err)
		}
		if _, err := s.Eval(ctx, string(raw), webbrainActionTimeout); err != nil {
			return fmt.Errorf("webbrain: inject %s: %w", name, err)
		}
	}
	return nil
}

// EnsureWebbrain re-injects the scripts if a navigation dropped them. It is
// cheap on the hot path: one eval that returns 'ready' when the globals are
// already present.
func EnsureWebbrain(ctx context.Context, s *Session) error {
	state, err := s.Eval(ctx, webbrainReadyJS, 10*time.Second)
	if err != nil {
		return fmt.Errorf("webbrain: probe: %w", err)
	}
	if state == `"ready"` {
		return nil
	}
	if err := InjectWebbrain(ctx, s); err != nil {
		return err
	}
	// Verify the injection actually took before handing control to the caller.
	state, err = s.Eval(ctx, webbrainReadyJS, 10*time.Second)
	if err != nil || state != `"ready"` {
		return fmt.Errorf("webbrain: injection did not stick (state=%s, err=%v)", state, err)
	}
	return nil
}

// WebbrainAct dispatches one WebBrain content-script action through the shim
// and returns the handler's response. Most handlers answer with an object, but
// get_interactive_elements returns a bare array, so the result is any.
// params is passed to the page as the action's msg.params; values are
// JSON-serialized.
func WebbrainAct(ctx context.Context, s *Session, action string, params map[string]any, timeout time.Duration) (any, error) {
	if err := EnsureWebbrain(ctx, s); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = webbrainActionTimeout
	}
	args, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("webbrain: marshal params: %w", err)
	}
	// Eval prints strings quoted and objects as JSON; ask for JSON.stringify so
	// the result is one level of quoting no matter what the handler returned.
	// Plain eval() forbids top-level await, so wrap in an async IIFE — the
	// host's settle() awaits the returned promise.
	js := fmt.Sprintf(`(async()=>JSON.stringify(await window.__webbrainRun(%q, %s, %d)))()`, action, args, int(timeout.Milliseconds()))
	raw, err := s.Eval(ctx, js, timeout+10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("webbrain: %s: %w", action, err)
	}
	var payload string
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil, fmt.Errorf("webbrain: %s: decode response envelope: %w (raw=%s)", action, err, raw)
	}
	out, err := decodeWebbrainPayload(payload)
	if err != nil {
		return nil, fmt.Errorf("webbrain: %s: decode handler payload: %w (raw=%s)", action, err, payload)
	}
	return out, nil
}

// decodeWebbrainPayload parses a JSON.stringify'd handler response. Most
// handlers answer with an object, but get_interactive_elements returns a bare
// array, so the payload must decode as any rather than map[string]any.
func decodeWebbrainPayload(payload string) (any, error) {
	var out any
	if err := json.Unmarshal([]byte(payload), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// WebbrainMaxBatchSteps caps one batch at 20 steps: the point of batch is one
// in-page eval, not an unbounded script that runs away for minutes.
const WebbrainMaxBatchSteps = 20

// WebbrainMaxDelayMS caps an in-page delay step. Delay is a page-side
// setTimeout, not an action; a longer wait should use h5_wait_for instead.
const WebbrainMaxDelayMS = 10000

// WebbrainBatchStep is one compiled batch step: the model-facing action name
// plus everything the page-side driver needs to run it in a single eval.
type WebbrainBatchStep struct {
	Action    string         `json:"action"`     // model-facing action (click/type/.../delay/snapshot)
	Kind      string         `json:"kind"`       // "act" | "snapshot" | "delay"
	Content   string         `json:"content"`    // content-script action for kind "act"
	Params    map[string]any `json:"params"`     // act params; snapshot tree params; delay {milliseconds}
	TimeoutMS int            `json:"timeout_ms"` // per-step cap passed to __webbrainRun
}

// WebbrainBatch runs compiled steps in one page-side eval: the batch awaits
// each step in order (delays via setTimeout), so N actions cost one
// cross-process Eval instead of N. stopOnError halts at the first failing step
// and records its index in stopped_at; snapshotAtEnd appends a page + compact
// interactive tree read in the same eval. The result is the decoded batch
// envelope: {steps:[...], stopped_at:N, snapshot:{...}|null}. Step-level
// failures are reported inside steps[i], never as a JSON-RPC error.
func WebbrainBatch(ctx context.Context, s *Session, steps []WebbrainBatchStep, stopOnError, snapshotAtEnd bool, timeout time.Duration) (map[string]any, error) {
	if err := EnsureWebbrain(ctx, s); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = webbrainActionTimeout
	}
	stepsJSON, err := json.Marshal(steps)
	if err != nil {
		return nil, fmt.Errorf("webbrain: batch: marshal steps: %w", err)
	}
	js := webbrainBatchJS(string(stepsJSON), stopOnError, snapshotAtEnd)
	raw, err := s.Eval(ctx, js, timeout+10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("webbrain: batch: %w", err)
	}
	var payload string
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil, fmt.Errorf("webbrain: batch: decode response envelope: %w (raw=%s)", err, raw)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(payload), &out); err != nil {
		return nil, fmt.Errorf("webbrain: batch: decode result: %w (raw=%s)", err, payload)
	}
	return out, nil
}

// webbrainBatchJS builds the single-eval batch driver. It follows the same
// envelope as WebbrainAct: an async IIFE whose promise the host settles, with
// JSON.stringify as the one level of quoting so the raw reply decodes the same
// way. stepsJSON is already a marshalled JSON array, safe to embed as a JS
// literal. "failed" mirrors the content scripts' failure shapes (success:false
// or a bare error string) and deliberately treats bare arrays (from
// get_interactive_elements) as success.
func webbrainBatchJS(stepsJSON string, stopOnError, snapshotAtEnd bool) string {
	return fmt.Sprintf(`(async()=>JSON.stringify(await (async()=>{
  const steps = %s;
  const stopOnError = %t;
  const snapshotAtEnd = %t;
  const failed = function (r) {
    return !!(r && typeof r === 'object' && !Array.isArray(r) && (r.success === false || (typeof r.error === 'string' && r.error)));
  };
  const run = function (action, params, timeoutMs) {
    return window.__webbrainRun(action, params, timeoutMs).catch(function (e) {
      return { success: false, error: String((e && e.message) || e) };
    });
  };
  const out = { steps: [], stopped_at: 0, snapshot: null };
  let last = 0;
  for (let i = 0; i < steps.length; i++) {
    const st = steps[i];
    const idx = i + 1;
    last = idx;
    if (st.kind === 'delay') {
      const ms = (st.params && st.params.milliseconds) || 0;
      await new Promise(function (r) { setTimeout(r, ms); });
      out.steps.push({ index: idx, action: st.action, ok: true, result: { milliseconds: ms } });
      continue;
    }
    let resp;
    if (st.kind === 'snapshot') {
      const page = await run('get_page_info', {}, st.timeout_ms);
      const tree = await run('get_accessibility_tree', st.params || {}, st.timeout_ms);
      if (failed(page)) { resp = page; }
      else if (failed(tree)) { resp = tree; }
      else { resp = { page: page, tree: tree }; }
    } else {
      resp = await run(st.content, st.params || {}, st.timeout_ms);
    }
    if (failed(resp)) {
      out.steps.push({ index: idx, action: st.action, ok: false, error: (resp && resp.error) || ('step ' + idx + ' failed') });
      if (stopOnError) { out.stopped_at = idx; break; }
    } else {
      out.steps.push({ index: idx, action: st.action, ok: true, result: resp });
    }
  }
  if (out.stopped_at === 0) { out.stopped_at = last; }
  if (snapshotAtEnd) {
    const page = await run('get_page_info', {}, 30000);
    const tree = await run('get_accessibility_tree', { filter: 'interactive', maxDepth: 12 }, 30000);
    out.snapshot = { page: page, tree: tree };
  }
  return out;
})()))()`, stepsJSON, stopOnError, snapshotAtEnd)
}
