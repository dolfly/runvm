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
 * Deliberately dependency-free (Node built-ins only). A fixture may opt out
 * with an explicit `skip_reason`; an empty skip is a hard error, so skipping
 * can never be silent.
 *
 * Exit code 0 = every fixture passed and the gate proved it can catch a
 * mismatch; anything else = a fixture failed or the fixtures are unreadable.
 */
'use strict';

const fs = require('fs');
const path = require('path');

const ROOT = path.join(__dirname, '..');
const ACTIONABILITY = path.join(ROOT, 'assets', 'h5', 'webbrain', 'actionability.js');
const FIXTURES = path.join(ROOT, 'contract', 'webbrain', 'fixtures.json');

function fail(message) {
  process.stderr.write('contract gate FAILED: ' + message + '\n');
  process.exit(1);
}

function main() {
  let engine;
  try {
    engine = require(ACTIONABILITY);
  } catch (err) {
    fail('cannot load ' + ACTIONABILITY + ': ' + (err && err.message));
  }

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

  const ids = new Set();
  let passed = 0;
  let skipped = 0;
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
      skipped++;
      continue;
    }

    let ok;
    let detail = '';
    if (fixture.kind === 'text_match') {
      const got = engine.matchesText(fixture.haystack, fixture.needle, fixture.match_mode);
      const want = fixture.expect && fixture.expect.match === true;
      ok = got === want;
      detail = 'matchesText(needle=' + JSON.stringify(fixture.needle) + ', mode=' + fixture.match_mode +
        ') = ' + got + ', want ' + want;
    } else if (fixture.kind === 'actionability') {
      // The fixture keeps the action separate from the DOM state, matching
      // the card's "DOM snippet + action" shape; the engine reads it off the
      // state object, so merge it in before evaluation.
      const state = Object.assign({ action: fixture.action || 'click' }, fixture.dom);
      const got = engine.actionability(state);
      const wantActionable = fixture.expect && fixture.expect.actionable === true;
      const wantCode = fixture.expect && fixture.expect.code !== undefined ? fixture.expect.code : null;
      ok = got.actionable === wantActionable && got.code === wantCode;
      detail = 'actionability() = ' + JSON.stringify(got) +
        ', want { actionable: ' + wantActionable + ', code: ' + JSON.stringify(wantCode) + ' }';
    } else {
      fail('fixture "' + id + '" has unknown kind "' + fixture.kind + '"');
    }

    if (ok) {
      process.stdout.write('pass ' + id + '\n');
      passed++;
    } else {
      process.stdout.write('FAIL ' + id + ': ' + detail + '\n');
      failures.push(id);
    }
  }

  // Prove the gate is not a no-op: flip one expectation and require a mismatch.
  const probe = fixtures.find(f => f.kind === 'actionability' && f.skip_reason == null &&
    f.expect && f.expect.actionable === true);
  if (!probe) fail('no positive actionability fixture available for the gate self-check');
  const tampered = Object.assign({}, probe.dom, { occluded: true });
  const tamperedResult = engine.actionability(tampered);
  if (tamperedResult.actionable !== false || tamperedResult.code !== engine.codes.OCCLUDED) {
    fail('gate self-check: occluding a positive fixture was not caught (got ' +
      JSON.stringify(tamperedResult) + ')');
  }
  process.stdout.write('pass (gate self-check): occluding "' + probe.id + '" yields occluded\n');

  process.stdout.write('\ncontract gate: ' + passed + ' passed, ' + skipped + ' skipped, ' +
    failures.length + ' failed\n');
  if (failures.length > 0) {
    fail('fixtures failed: ' + failures.join(', '));
  }
}

main();
