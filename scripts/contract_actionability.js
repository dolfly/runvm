#!/usr/bin/env node
/**
 * runvm — webbrain actionability contract gate.
 *
 * Runs the declarative fixtures in contract/webbrain/fixtures.json against
 * assets/h5/webbrain/actionability.js. The fixtures are the shared source of
 * truth between the documented rule table (docs/webbrain-contract.md) and the
 * in-page implementation: a fixture that fails, or an expectation that does
 * not match the engine, fails the gate.
 *
 * On top of the DO-494 gate this script adds the three DO-745 pieces:
 *
 *   1. a golden snapshot (contract/webbrain/golden/golden.json) — the frozen
 *      correct result this run must reproduce; drift fails the gate and can
 *      only be accepted by an explicit `--update-golden "<reason>"`, never
 *      silently re-recorded;
 *   2. gate-side structural rejection for ref-addressed fixtures (a ref that
 *      does not resolve, or an action incompatible with the element type) —
 *      the same checks the Go twin (contract/webbrain) implements, so the
 *      corrupted samples fail the gate identically in both runtimes;
 *   3. `--emit-profile` writes profiles/node.json (the three artifact digests
 *      the profile equivalence gate compares).
 *
 * The corrupted samples live in contract/webbrain/corrupted/ and are asserted
 * by scripts/contract_corrupted.js: each must make this gate FAIL.
 *
 * Deliberately dependency-free (Node built-ins only). A fixture may opt out
 * with an explicit `skip_reason`; an empty skip is a hard error, so skipping
 * can never be silent — and a skip is recorded in the golden snapshot as
 * skipped, never counted as a pass.
 */
'use strict';

const fs = require('fs');
const path = require('path');
const crypto = require('crypto');

const ROOT = path.join(__dirname, '..');
const ACTIONABILITY = path.join(ROOT, 'assets', 'h5', 'webbrain', 'actionability.js');
const FIXTURES = path.join(ROOT, 'contract', 'webbrain', 'fixtures.json');
const CORRUPTED_DIR = path.join(ROOT, 'contract', 'webbrain', 'corrupted');
const GOLDEN = path.join(ROOT, 'contract', 'webbrain', 'golden', 'golden.json');
const GOLDEN_CHANGELOG = path.join(ROOT, 'contract', 'webbrain', 'golden', 'CHANGELOG.md');
const PROFILES_DIR = path.join(ROOT, 'contract', 'webbrain', 'profiles');
const GOLDEN_VERSION = 1;

function fail(message) {
  process.stderr.write('contract gate FAILED: ' + message + '\n');
  process.exit(1);
}

// ── hashing (mirrors the Go twin's recipes) ─────────────────────────────
function sha256Hex(buf) {
  return crypto.createHash('sha256').update(buf).digest('hex');
}

function fileSHA256(file) {
  return sha256Hex(fs.readFileSync(file));
}

// corruptedSHA256 hashes the corrupted set deterministically: for each *.json
// file sorted by base name, feed "name\ncontents\n" into the digest. The Go
// twin uses the same recipe, so both implementations agree on "the same
// corrupted set" without a manifest.
function corruptedSHA256(dir) {
  const files = fs.readdirSync(dir).filter((f) => f.endsWith('.json')).sort();
  const h = crypto.createHash('sha256');
  for (const name of files) {
    h.update(name);
    h.update('\n');
    h.update(fs.readFileSync(path.join(dir, name)));
    h.update('\n');
  }
  return h.digest('hex');
}

// stableStringify serializes an object with sorted keys so golden comparison
// is insensitive to key ordering.
function stableStringify(value) {
  if (value === null || typeof value !== 'object') return JSON.stringify(value);
  if (Array.isArray(value)) return '[' + value.map(stableStringify).join(',') + ']';
  const keys = Object.keys(value).sort();
  return '{' + keys.map((k) => JSON.stringify(k) + ':' + stableStringify(value[k])).join(',') + '}';
}

// ── gate-side structural checks (mirrored in contract/webbrain Go twin) ──
function checkActionType(action, tag) {
  if (action === 'check' && tag !== 'checkbox' && tag !== 'radio') {
    return 'action "check" is incompatible with element type "' + tag + '" (check requires checkbox or radio)';
  }
  if (action === 'type' && tag !== 'input' && tag !== 'textarea') {
    return 'action "type" is incompatible with element type "' + tag + '" (type requires input or textarea)';
  }
  return null;
}

// resolveTarget resolves a fixture's action target to the engine state. A
// fixture with a `ref` addresses an element declared in `elements` (the
// corrupted samples use this shape); a plain fixture carries the state in
// `dom`. Returns {state} or {error}.
function resolveTarget(fixture) {
  const action = fixture.action || 'click';
  if (!fixture.ref) {
    return { state: Object.assign({ action }, fixture.dom || {}) };
  }
  const elements = fixture.elements || {};
  if (!Object.prototype.hasOwnProperty.call(elements, fixture.ref)) {
    return {
      error: 'ref "' + fixture.ref + '" not found among the fixture\'s elements (have: ' +
        Object.keys(elements).sort().join(', ') + ')',
    };
  }
  const el = elements[fixture.ref] || {};
  if (typeof el.tag === 'string' && el.tag !== '') {
    const typeErr = checkActionType(action, el.tag);
    if (typeErr) return { error: typeErr };
  }
  const state = Object.assign({}, el);
  delete state.tag;
  state.action = action;
  return { state };
}

// evaluateFixture runs one fixture (or corrupted sample) against the engine.
// Returns { reject, ok, detail, entry, skip } where exactly the applicable
// fields are set: reject for a structural rejection, entry for the golden
// result, ok/detail for the pass/fail accounting.
function evaluateFixture(fixture, engine) {
  if (fixture.kind === 'text_match') {
    const got = engine.matchesText(fixture.haystack, fixture.needle, fixture.match_mode);
    const want = fixture.expect && fixture.expect.match === true;
    return {
      ok: got === want,
      entry: { kind: 'text_match', match: got },
      detail: 'matchesText(needle=' + JSON.stringify(fixture.needle) + ', mode=' + fixture.match_mode +
        ') = ' + got + ', want ' + want,
    };
  }
  if (fixture.kind !== 'actionability') {
    return { reject: 'fixture "' + fixture.id + '" has unknown kind "' + fixture.kind + '"' };
  }

  const resolved = resolveTarget(fixture);
  if (resolved.error) return { reject: resolved.error };

  const got = engine.actionability(resolved.state);
  const wantActionable = fixture.expect && fixture.expect.actionable === true;
  const wantCode = fixture.expect && fixture.expect.code !== undefined ? fixture.expect.code : null;
  const ok = got.actionable === wantActionable && got.code === wantCode;
  return {
    ok,
    entry: { kind: 'actionability', actionable: got.actionable, code: got.code },
    detail: 'actionability() = ' + JSON.stringify(got) +
      ', want { actionable: ' + wantActionable + ', code: ' + JSON.stringify(wantCode) + ' }',
  };
}

// ── golden snapshot ─────────────────────────────────────────────────────
function renderDiff(golden, computed) {
  const lines = [];
  const g = (golden && golden.results) || {};
  const c = (computed && computed.results) || {};
  for (const id of Object.keys(c)) {
    if (!(id in g)) {
      lines.push('  + ' + id + ' (added)');
    } else if (stableStringify(g[id]) !== stableStringify(c[id])) {
      lines.push('  ~ ' + id + ':');
      lines.push('      golden: ' + stableStringify(g[id]));
      lines.push('      now:    ' + stableStringify(c[id]));
    }
  }
  for (const id of Object.keys(g)) {
    if (!(id in c)) lines.push('  - ' + id + ' (removed)');
  }
  const gs = (golden && golden.skipped) || {};
  const cs = (computed && computed.skipped) || {};
  for (const id of Object.keys(cs)) {
    if (!(id in gs)) lines.push('  + skip ' + id + ': ' + JSON.stringify(cs[id]));
    else if (gs[id] !== cs[id]) lines.push('  ~ skip ' + id + ': ' + JSON.stringify(gs[id]) + ' -> ' + JSON.stringify(cs[id]));
  }
  for (const id of Object.keys(gs)) {
    if (!(id in cs)) lines.push('  - skip ' + id + ' (no longer skipped)');
  }
  return lines.join('\n') || '  (no per-fixture diff; summary differs)';
}

function appendChangelog(reason, computed) {
  const entry = [
    '## ' + new Date().toISOString(),
    '',
    '- reason: ' + reason,
    '- summary: ' + JSON.stringify(computed.summary),
    '',
  ].join('\n');
  fs.appendFileSync(GOLDEN_CHANGELOG, entry);
}

function checkGolden(computed, updateReason) {
  let golden = null;
  try {
    golden = JSON.parse(fs.readFileSync(GOLDEN, 'utf8'));
  } catch (err) {
    if (updateReason === null || updateReason === undefined) {
      fail('cannot read golden snapshot ' + GOLDEN + ': ' + (err && err.message) +
        ' (run: node scripts/contract_actionability.js --update-golden "<reason>")');
    }
    // No golden yet and an explicit update was requested: record it below.
  }
  const match = golden !== null && stableStringify(computed) === stableStringify(golden);
  if (match) {
    process.stdout.write('golden snapshot matches ' + GOLDEN + '\n');
    if (updateReason !== null && updateReason !== undefined) {
      process.stdout.write('golden snapshot already matches; nothing to update\n');
    }
    return;
  }

  if (updateReason === null || updateReason === undefined) {
    process.stdout.write('golden snapshot DIFFERS from this run:\n' + renderDiff(golden, computed) + '\n');
    fail('golden snapshot drifted. To accept the change explicitly, re-run with ' +
      '`node scripts/contract_actionability.js --update-golden "<reason>"` — see contract/webbrain/README.md. ' +
      'Never re-record silently.');
  }
  if (String(updateReason).trim() === '') {
    fail('--update-golden requires a non-empty reason');
  }

  fs.mkdirSync(path.dirname(GOLDEN), { recursive: true });
  fs.writeFileSync(GOLDEN, JSON.stringify(computed, null, 2) + '\n');
  appendChangelog(String(updateReason).trim(), computed);
  process.stdout.write('golden snapshot updated (' + GOLDEN + ') with reason: ' + updateReason + '\n');
}

// ── profile emission ────────────────────────────────────────────────────
function emitNodeProfile(started) {
  const profile = {
    profile: 'node',
    implementation: 'assets/h5/webbrain/actionability.js via scripts/contract_actionability.js (Node)',
    fixtures_sha256: fileSHA256(FIXTURES),
    corrupted_sha256: corruptedSHA256(CORRUPTED_DIR),
    golden_sha256: fileSHA256(GOLDEN),
    run_at: new Date().toISOString(),
    duration_ms: Date.now() - started,
  };
  fs.mkdirSync(PROFILES_DIR, { recursive: true });
  const out = path.join(PROFILES_DIR, 'node.json');
  fs.writeFileSync(out, JSON.stringify(profile, null, 2) + '\n');
  process.stdout.write('wrote ' + out + '\n');
}

// ── loaders ─────────────────────────────────────────────────────────────
function loadEngine() {
  let engine;
  try {
    engine = require(ACTIONABILITY);
  } catch (err) {
    fail('cannot load ' + ACTIONABILITY + ': ' + (err && err.message));
  }
  return engine;
}

function loadFixtures() {
  let doc;
  try {
    doc = JSON.parse(fs.readFileSync(FIXTURES, 'utf8'));
  } catch (err) {
    fail('cannot read ' + FIXTURES + ': ' + (err && err.message));
  }
  const fixtures = Array.isArray(doc.fixtures) ? doc.fixtures : null;
  if (!fixtures || fixtures.length === 0) {
    fail('fixtures.json has no fixtures array');
  }
  return fixtures;
}

// ── main ────────────────────────────────────────────────────────────────
function main() {
  const args = process.argv.slice(2);
  const updateGolden = args.includes('--update-golden') ? args[args.indexOf('--update-golden') + 1] : undefined;
  const emitProfile = args.includes('--emit-profile');
  const started = Date.now();

  const engine = loadEngine();
  const fixtures = loadFixtures();

  const ids = new Set();
  const results = {};
  const skipped = {};
  let passed = 0;
  let skippedCount = 0;
  const failures = [];

  for (const fixture of fixtures) {
    const id = fixture && fixture.id;
    if (!id) fail('a fixture is missing its id');
    if (ids.has(id)) fail('duplicate fixture id "' + id + '"');
    ids.add(id);

    const skip = fixture.skip_reason;
    if (skip !== null && skip !== undefined) {
      if (typeof skip !== 'string' || skip.trim() === '') {
        fail('fixture "' + id + '" has an empty skip_reason; a skip must say why');
      }
      process.stdout.write('skip ' + id + ': ' + skip + '\n');
      skipped[id] = skip;
      skippedCount++;
      continue;
    }

    const r = evaluateFixture(fixture, engine);
    if (r.reject) {
      process.stdout.write('FAIL ' + id + ': ' + r.reject + '\n');
      failures.push(id);
      continue;
    }
    results[id] = r.entry;
    if (r.ok) {
      process.stdout.write('pass ' + id + '\n');
      passed++;
    } else {
      process.stdout.write('FAIL ' + id + ': ' + r.detail + '\n');
      failures.push(id);
    }
  }

  // Prove the gate is not a no-op: flip one expectation and require a mismatch.
  const probe = fixtures.find((f) => f.kind === 'actionability' && f.skip_reason == null &&
    f.expect && f.expect.actionable === true);
  if (!probe) fail('no positive actionability fixture available for the gate self-check');
  const tampered = Object.assign({}, probe.dom, { occluded: true });
  const tamperedResult = engine.actionability(tampered);
  if (tamperedResult.actionable !== false || tamperedResult.code !== engine.codes.OCCLUDED) {
    fail('gate self-check: occluding a positive fixture was not caught (got ' +
      JSON.stringify(tamperedResult) + ')');
  }
  process.stdout.write('pass (gate self-check): occluding "' + probe.id + '" yields occluded\n');

  const summary = { total: fixtures.length, passed, skipped: skippedCount, failed: failures.length };
  const computed = { version: GOLDEN_VERSION, results, skipped, summary };

  if (failures.length === 0) {
    checkGolden(computed, updateGolden);
  }
  if (emitProfile && failures.length === 0) {
    emitNodeProfile(started);
  }

  process.stdout.write('\ncontract gate: ' + passed + ' passed, ' + skippedCount + ' skipped, ' +
    failures.length + ' failed\n');
  if (failures.length > 0) {
    fail('fixtures failed: ' + failures.join(', '));
  }
}

module.exports = {
  ROOT,
  ACTIONABILITY,
  FIXTURES,
  CORRUPTED_DIR,
  GOLDEN,
  PROFILES_DIR,
  fail,
  sha256Hex,
  fileSHA256,
  corruptedSHA256,
  stableStringify,
  checkActionType,
  resolveTarget,
  evaluateFixture,
  loadEngine,
  loadFixtures,
};

if (require.main === module) {
  main();
}
