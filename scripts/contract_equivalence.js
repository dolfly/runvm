#!/usr/bin/env node
/**
 * runvm — webbrain profile equivalence gate.
 *
 * DO-745 acceptance criterion #3, made executable rather than a prose
 * convention. A "profile" is a machine-readable record of one implementation
 * having consumed the shared contract artifacts; the gate compares profiles
 * pairwise and marks a pair `equivalent` only when BOTH have recorded the
 * SAME three artifacts — fixtures, corrupted set, and golden snapshot — and
 * both records are fresh (their digests match the files on disk right now).
 * Anything less is `partial`, and the gate prints exactly which artifact is
 * missing/stale/differing.
 *
 * The two runvm profiles live in contract/webbrain/profiles/:
 *   - node.json — emitted by scripts/contract_actionability.js --emit-profile
 *   - go.json   — emitted by the Go twin (RUNVM_CONTRACT_EMIT_PROFILE=1
 *                 go test ./contract/webbrain/ -run TestEmitGoProfile)
 *
 * Exit 0 = every pair is equivalent; anything else = some pair is partial.
 * --self-check additionally proves the judge can say "partial" by tampering a
 * profile's golden digest in memory.
 */
'use strict';

const fs = require('fs');
const path = require('path');
const gate = require('./contract_actionability.js');

const FIELDS = ['fixtures_sha256', 'corrupted_sha256', 'golden_sha256'];

function fail(message) {
  process.stderr.write('equivalence gate FAILED: ' + message + '\n');
  process.exit(1);
}

function currentDigests() {
  return {
    fixtures_sha256: gate.fileSHA256(gate.FIXTURES),
    corrupted_sha256: gate.corruptedSHA256(gate.CORRUPTED_DIR),
    golden_sha256: gate.fileSHA256(gate.GOLDEN),
  };
}

function loadProfiles() {
  const dir = gate.PROFILES_DIR;
  if (!fs.existsSync(dir)) {
    fail('no profiles directory ' + dir);
  }
  const files = fs.readdirSync(dir).filter((f) => f.endsWith('.json')).sort();
  if (files.length < 2) {
    fail('want >= 2 profiles in ' + dir + ', got ' + files.length);
  }
  return files.map((name) => ({
    name,
    data: JSON.parse(fs.readFileSync(path.join(dir, name), 'utf8')),
  }));
}

// judge marks each profile stale when its recorded digest no longer matches
// the current artifact, and compares every pair.
function judge(profiles, current) {
  for (const p of profiles) {
    p.stale = FIELDS.filter((f) => p.data[f] !== current[f]);
  }
  const pairs = [];
  for (let i = 0; i < profiles.length; i++) {
    for (let j = i + 1; j < profiles.length; j++) {
      const a = profiles[i];
      const b = profiles[j];
      const differing = FIELDS.filter((f) => a.data[f] !== b.data[f]);
      const equivalent = a.stale.length === 0 && b.stale.length === 0 && differing.length === 0;
      pairs.push({ a: a.name, b: b.name, equivalent, differing, staleA: a.stale, staleB: b.stale });
    }
  }
  return pairs;
}

function main() {
  const selfCheck = process.argv.includes('--self-check');
  const current = currentDigests();
  const profiles = loadProfiles();
  const pairs = judge(profiles, current);

  let allEquivalent = true;
  for (const p of pairs) {
    const label = p.a + ' vs ' + p.b;
    if (p.equivalent) {
      process.stdout.write('equivalent ' + label + '\n');
    } else {
      allEquivalent = false;
      const reasons = [];
      if (p.staleA.length) reasons.push(p.a + ' stale{' + p.staleA.join(', ') + '}');
      if (p.staleB.length) reasons.push(p.b + ' stale{' + p.staleB.join(', ') + '}');
      if (p.differing.length) reasons.push('differing{' + p.differing.join(', ') + '}');
      process.stdout.write('partial ' + label + ': ' + reasons.join('; ') + '\n');
    }
  }

  if (selfCheck) {
    const tampered = profiles.map((p) => ({ name: p.name, data: Object.assign({}, p.data) }));
    tampered[0].data.golden_sha256 = '0'.repeat(64);
    const tpairs = judge(tampered, current);
    if (!tpairs.some((p) => !p.equivalent)) {
      fail('self-check: tampering a golden digest was not flagged partial');
    }
    process.stdout.write('pass (self-check): tampered golden_sha256 -> partial\n');
  }

  process.stdout.write('\nequivalence gate: ' + (allEquivalent ? 'equivalent' : 'partial') + '\n');
  if (!allEquivalent) {
    fail('profiles are only partial-equivalent');
  }
}

main();
