#!/usr/bin/env node
/**
 * Drive runvm's pi_* tools over MCP stdio, sequentially, to reproduce the
 * worktree scenario from zero:
 *
 *   node examples/pi/demo.mjs /tmp/pi-demo
 *
 * Steps: initialize -> pi_open(cwd) -> pi_bash(echo + git branch) ->
 *        pi_state -> pi_close. No model or API key is needed; every step waits
 * for the previous response, so there is no session-id race.
 *
 * Requires: ./bin/runvm built (make build-plain). pigo is compiled into the
 * binary, so no Node or `pi` CLI is needed.
 */
import { spawn } from 'node:child_process';
import readline from 'node:readline';
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const cwd = process.argv[2] || fs.mkdtempSync(path.join(os.tmpdir(), 'pi-demo-'));
const bin = process.env.RUNVM_BIN || path.join(here, '..', '..', 'bin', 'runvm');

const proc = spawn(bin, [], {
  stdio: ['pipe', 'pipe', 'inherit'],
  env: { ...process.env, RUNVM_POLICY_DEFAULT: 'allow' },
});

class McpClient {
  constructor(proc) {
    this.proc = proc;
    this.pending = new Map();
    this.nextId = 1;
    const rl = readline.createInterface({ input: proc.stdout });
    rl.on('line', (line) => {
      if (!line.trim()) return;
      let msg;
      try { msg = JSON.parse(line); } catch { return; }
      if (msg.id != null && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id);
        this.pending.delete(msg.id);
        msg.error ? reject(new Error(JSON.stringify(msg.error))) : resolve(msg.result);
      }
    });
  }
  call(method, params = {}) {
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.proc.stdin.write(JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n');
    });
  }
  notify(method, params = {}) {
    this.proc.stdin.write(JSON.stringify({ jsonrpc: '2.0', method, params }) + '\n');
  }
}

// A tools/call result is content[].text (JSON-encoded tool output).
function toolText(result) {
  const text = result?.content?.map((c) => c.text).join('\n') ?? '';
  try { return JSON.parse(text); } catch { return text; }
}

async function main() {
  const mcp = new McpClient(proc);
  await mcp.call('initialize', {
    protocolVersion: '2024-11-05',
    capabilities: {},
    clientInfo: { name: 'pi-example', version: '0' },
  });
  mcp.notify('notifications/initialized');

  const opened = toolText(await mcp.call('tools/call', {
    name: 'pi_open',
    arguments: { cwd },
  }));
  const session = opened.session;
  console.log('pi_open      ->', JSON.stringify(opened));

  const bash = toolText(await mcp.call('tools/call', {
    name: 'pi_bash',
    arguments: {
      session,
      command: 'echo "worktree:" && git rev-parse --abbrev-ref HEAD 2>/dev/null || pwd',
    },
  }));
  console.log('pi_bash      ->', JSON.stringify(bash));

  const state = toolText(await mcp.call('tools/call', {
    name: 'pi_state',
    arguments: { session },
  }));
  console.log('pi_state     -> session present:', typeof state === 'object' && state !== null);

  const closed = toolText(await mcp.call('tools/call', {
    name: 'pi_close',
    arguments: { session },
  }));
  console.log('pi_close     ->', JSON.stringify(closed));

  proc.stdin.end();
  await new Promise((r) => proc.on('exit', r));
}

main().catch((err) => {
  console.error('demo failed:', err.message);
  proc.kill();
  process.exit(1);
});
