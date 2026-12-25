#!/usr/bin/env node
/**
 * runvm — webbrain corrupted-sample gate.
 *
 * Feeds each deliberately-broken sample in contract/webbrain/corrupted/
 * through the same evaluation the main contract gate uses, and asserts that
 * every sample FAILS the gate: either a structural rejection (a ref that does
 * not resolve, or an action incompatible with the element type) or an engine
 * mismatch (the sample's expectation contradicts the engine's answer).
 *
 * This is DO-745's acceptance criterion #1: a corrupted sample that the gate
 * ACCEPTS proves the gate is leaky ("门是漏的"), and this script fails on it.
 * Exit 0 = every corrupted sample was rejected; anything else = a sample
 * slipped through.
 */
'use strict';

const fs = require('fs');
const path = require('path');
const gate = require('./contract_actionability.js');

function fail(message) {
  process.stderr.write('corrupted gate FAILED: ' + message + '\n');
  process.exit(1);
}

function main() {
  const dir = gate.CORRUPTED_DIR;
  const engine = gate.loadEngine();

  let files;
  try {
    files = fs.readdirSync(dir).filter((f) => f.endsWith('.json')).sort();
  } catch (err) {
    fail('cannot read corrupted directory ' + dir + ': ' + (err && err.message));
  }
  if (files.length < 3) {
    fail('want >= 3 corrupted samples in ' + dir + ', got ' + files.length);
  }

  let rejected = 0;
  for (const name of files) {
    let sample;
    try {
      sample = JSON.parse(fs.readFileSync(path.join(dir, name), 'utf8'));
    } catch (err) {
      fail('cannot read corrupted sample ' + name + ': ' + (err && err.message));
    }
    if (!sample || !sample.id) {
      fail('corrupted sample ' + name + ' is missing its id');
    }
    if (typeof sample.corruption !== 'string' || sample.corruption.trim() === '') {
      fail('corrupted sample "' + sample.id + '" is missing its corruption description');
    }

    const r = gate.evaluateFixture(sample, engine);
    if (r.reject) {
      process.stdout.write('FAIL ' + sample.id + ': ' + r.reject + '\n');
      rejected++;
    } else if (r.ok === false) {
      process.stdout.write('FAIL ' + sample.id + ': ' + r.detail + '\n');
      rejected++;
    } else {
      process.stdout.write('ACCEPTED ' + sample.id + ' — the gate is leaky\n');
    }
  }

  process.stdout.write('\ncorrupted gate: ' + rejected + ' rejected, ' +
    (files.length - rejected) + ' leaked\n');
  if (rejected !== files.length) {
    fail('the contract gate accepted ' + (files.length - rejected) +
      ' corrupted sample(s); the gate is leaky');
  }
}

main();
