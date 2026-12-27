const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const readline = require('node:readline');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');

const binary = process.argv[2];
const workspace = fs.mkdtempSync(path.join(os.tmpdir(), 'acp-protocol-'));

function initialize(adapter, cwd) {
  return spawnSync(binary, ['acp-server', '--initialize-only', '--cwd', cwd, '--', adapter], {
    cwd, encoding: 'utf8', timeout: 35000,
  });
}

function resultOf(run) {
  assert.ifError(run.error);
  assert.equal(run.status, 0, run.stderr);
  return JSON.parse(run.stdout);
}

function adapterFixture(dir, behavior, name = 'codex-acp') {
  fs.mkdirSync(dir);
  const adapter = path.join(dir, name);
  fs.writeFileSync(adapter, `#!${process.execPath}
const fs = require('node:fs');
const lines = require('node:readline').createInterface({ input: process.stdin });
let version;
lines.on('line', (line) => {
  const request = JSON.parse(line);
  const base = { jsonrpc: '2.0', id: request.id };
  if (version === 1 && request.method === 'session/new') {
    console.log(JSON.stringify({ ...base, result: { sessionId: 'fixture' } }));
    return;
  }
  if (version !== undefined || request.method !== 'initialize') process.exit(2);
  const params = request.params;
  version = params.protocolVersion;
  const wireFile = 'wire.jsonl';
  if (params.protocolVersion === 1 && fs.existsSync(wireFile)) {
    const { pid } = JSON.parse(fs.readFileSync(wireFile, 'utf8').trim());
    try {
      process.kill(pid, 0);
      process.exit(3);
    } catch (error) {
      if (error.code !== 'ESRCH') throw error;
    }
  }
  fs.appendFileSync(wireFile, JSON.stringify({ pid: process.pid, params }) + '\\n');
  console.log(JSON.stringify({ jsonrpc: '2.0', method: 'fixture/ready' }));
  const responses = {
    ambiguousResponse: { result: { protocolVersion: 1 }, error: { code: -32602, message: 'Invalid params' } },
    selectV1: { result: { protocolVersion: 1, ignored: true } },
    refuseV2: { error: { code: -32022, message: 'Unsupported protocol version', data: { requested: 2, supported: [1] } } },
    legacyParams: { error: { code: -32602, message: 'Invalid params' } },
    noCommonVersion: { error: { code: -32022, message: 'Unsupported protocol version', data: { requested: 2, supported: [3] } } },
    internalError: { error: { code: -32603, message: 'Internal error' } },
    higherVersion: { result: { protocolVersion: 3 } },
    minimalV2: { result: { protocolVersion: 2, info: { name: 'fixture', version: '1.0.0' } } },
    missingInfoV2: { result: { protocolVersion: 2, capabilities: {} } },
    unknownV2: { result: { protocolVersion: 2, info: { name: 'fixture', version: '1.0.0', vendor: { verified: true } }, capabilities: { future: { value: true } }, future: [1, 2] } },
  };
  console.log(JSON.stringify({ ...base, ...(params.protocolVersion === 2
    ? responses[${JSON.stringify(behavior)}]
    : { result: { protocolVersion: 1, agentCapabilities: { fixtureExtension: { kept: true } } } }) }));
});
`, { mode: 0o700 });
  return adapter;
}

function verifyFallback(behavior, name = 'codex-acp') {
  const cwd = path.join(workspace, name + '-' + behavior);
  const run = initialize(adapterFixture(cwd, behavior, name), cwd);
  const messages = readWire(cwd);
  const [{ params: v2, pid: first }, fallback] = messages;
  assert.deepEqual(Object.keys(v2).sort(), ['capabilities', 'info', 'protocolVersion']);
  assert.equal(v2.protocolVersion, 2);
  assert.deepEqual(v2.capabilities, {});
  assert.equal(v2.info.name, 'ccplant');
  assert.ok(v2.info.version);
  if (['noCommonVersion', 'internalError', 'higherVersion', 'ambiguousResponse', 'missingInfoV2'].includes(behavior)) {
    assert.ifError(run.error);
    assert.equal(run.status, 1, run.stderr);
    assert.equal(messages.length, 1);
    if (behavior === 'ambiguousResponse') {
      assert.match(run.stderr, /invalid ACP initialize response envelope/);
    }
    return;
  }
  if (behavior === 'unknownV2') {
    const result = resultOf(run);
    assert.deepEqual(result.info.vendor, { verified: true });
    assert.deepEqual(result.capabilities.future, { value: true });
    assert.deepEqual(result.future, [1, 2]);
    assert.equal(messages.length, 1);
    return;
  }
  if (behavior === 'minimalV2') {
    assert.equal(resultOf(run).protocolVersion, 2);
    assert.equal(messages.length, 1);
    return;
  }
  assert.equal(messages.length, 2);
  assert.notEqual(fallback.pid, first);
  const v1 = fallback.params;
  assert.deepEqual(Object.keys(v1).sort(), ['clientCapabilities', 'protocolVersion']);
  assert.equal(v1.protocolVersion, 1);
  verifyV1Profile(v1.clientCapabilities, name);
  const response = resultOf(run);
  assert.equal(response.protocolVersion, 1);
  assert.deepEqual(response.agentCapabilities.fixtureExtension, { kept: true });
  assert.equal(response.ignored, undefined);
}

function verifyPiWire() {
  const cwd = path.join(workspace, 'pi-v1');
  const result = resultOf(initialize(adapterFixture(cwd, 'unknownV2', 'pi-acp'), cwd));
  const messages = readWire(cwd);
  assert.equal(messages.length, 1);
  assert.deepEqual(messages[0].params, {
    protocolVersion: 1,
    clientCapabilities: {
      fs: { readTextFile: true, writeTextFile: true },
      terminal: false,
    },
  });
  assert.equal(result.protocolVersion, 1);
}

async function verifyAdapters() {
  for (const [adapter, version, name, release] of [
    ['codex-acp', 2, '@agentclientprotocol/codex-acp', '2.14.1'],
    ['claude-agent-acp', 2, '@agentclientprotocol/claude-agent-acp', '0.117.1'],
    ['pi-acp', 1, 'pi-acp', '0.0.36'],
  ]) {
    const result = resultOf(initialize(adapter, workspace));
    assert.equal(result.protocolVersion, version, adapter);
    const info = version === 2 ? result.info : result.agentInfo;
    assert.equal(info.name, name);
    assert.equal(info.version, release, adapter);
    if (version === 2) {
      assert.ok(result.capabilities.session.prompt);
      assert.ok(result.capabilities.providers);
      assert.equal(result.agentCapabilities, undefined);
      const legacy = await initializeRealV1(adapter);
      assert.equal(legacy.protocolVersion, 1, adapter);
      assert.equal(legacy.agentInfo.name, name);
      assert.equal(legacy.agentInfo.version, release);
      assert.equal(legacy.agentCapabilities.loadSession, true);
      assert.equal(legacy.agentCapabilities.promptCapabilities.image, true);
      assert.ok(legacy.agentCapabilities.providers);
      assert.equal(legacy.capabilities, undefined);
    } else {
      assert.equal(result.agentCapabilities.loadSession, true);
      assert.equal(result.agentCapabilities.promptCapabilities.image, true);
      assert.equal(result.capabilities, undefined);
    }
    console.log(`${adapter} ${info.version}: ACP v${version}`);
  }
}

// Real current Codex/Claude accept v2, so refusal/reconnect is induced by
// fixtures below. Independently exercise the legacy handshake of each binary.
async function initializeRealV1(adapter) {
  const proc = spawn(adapter, [], { cwd: workspace, stdio: ['pipe', 'pipe', 'inherit'] });
  const lines = readline.createInterface({ input: proc.stdout });
  const closed = new Promise(resolve => proc.once('close', resolve));
  const timeout = setTimeout(() => proc.kill('SIGKILL'), 30000);
  try {
    return await new Promise((resolve, reject) => {
      proc.once('error', reject);
      proc.stdin.once('error', reject);
      lines.once('close', () => reject(new Error(adapter + ' closed without an initialize result')));
      lines.on('line', line => {
        try {
          const response = JSON.parse(line);
          if (response.id !== 1) return;
          assert.equal(response.jsonrpc, '2.0');
          assert.equal(response.error, undefined, line);
          resolve(response.result);
        } catch (error) {
          reject(error);
        }
      });
      proc.stdin.write(JSON.stringify({
        jsonrpc: '2.0', id: 1, method: 'initialize', params: {
          protocolVersion: 1,
          clientCapabilities: v1Profile(adapter),
        },
      }) + '\n');
    });
  } finally {
    clearTimeout(timeout);
    lines.close();
    proc.kill('SIGKILL');
    await closed;
  }
}

function v1Profile(name) {
  const baseline = { fs: { readTextFile: true, writeTextFile: true }, terminal: false };
  if (name === 'pi-acp') return baseline;
  return {
    ...baseline,
    elicitation: { form: {}, url: {} },
    plan: {},
    subagents: {},
    session: { cursors: {}, compaction: {}, notices: {}, configOptions: { boolean: {} } },
    _meta: {
      terminal_output_delta: true,
      jetbrains: { air: {
        version: 1,
        capabilities: ['asyncTasks', 'recommendedValue', 'sessionFailure', 'diffPatch',
          'agentFileChangeReport', 'customInstructions', 'nativeSubagentSessions'],
      } },
    },
  };
}

function verifyV1Profile(actual, name) {
  const expected = v1Profile(name);
  if (name === 'pi-acp') {
    assert.deepEqual(actual, expected);
    return;
  }

  assert.partialDeepStrictEqual(actual, {
    ...expected,
    _meta: {
      terminal_output_delta: true,
      jetbrains: { air: { version: 1 } },
    },
  });
  const airCapabilities = actual._meta.jetbrains.air.capabilities;
  assert.ok(Array.isArray(airCapabilities), name + ' AIR capabilities must be an array');
  for (const capability of expected._meta.jetbrains.air.capabilities) {
    assert.ok(airCapabilities.includes(capability), name + ' must advertise AIR ' + capability);
  }
}

function readWire(cwd) {
  return fs.readFileSync(path.join(cwd, 'wire.jsonl'), 'utf8').trim().split('\n').map(JSON.parse);
}

async function verifyLiveV1(name, behavior, negotiate = true) {
  const cwd = path.join(workspace, 'live-' + name + '-' + behavior);
  const adapter = adapterFixture(cwd, behavior, name);
  const socketPath = path.join(cwd, 'acp.sock');
  const args = ['acp-server', '--socket', socketPath, '--cwd', cwd];
  if (negotiate) args.push('--negotiate-protocol');
  const server = spawn(binary, [...args, '--', adapter], { cwd, stdio: ['ignore', 'ignore', 'pipe'] });
  let logs = '';
  let exited = false;
  server.stderr.on('data', chunk => { logs += chunk; });
  server.on('error', error => { logs += error.message; });
  const closed = new Promise(resolve => server.once('close', () => { exited = true; resolve(); }));
  try {
    const deadline = Date.now() + 20000;
    while (!fs.existsSync(socketPath) && !exited && Date.now() < deadline) {
      await new Promise(resolve => setTimeout(resolve, 25));
    }
    assert.ok(fs.existsSync(socketPath) && !exited, 'live ACP server failed to start');
    const session = await new Promise((resolve, reject) => {
      const req = http.get({ socketPath, path: '/session' }, res => {
        let body = '';
        res.setEncoding('utf8');
        res.on('data', chunk => { body += chunk; });
        res.on('error', reject);
        res.on('end', () => {
          if (res.statusCode === 200) resolve(body);
          else reject(new Error(`/session HTTP ${res.statusCode}: ${body}`));
        });
      });
      req.on('error', reject);
      req.setTimeout(5000, () => req.destroy(new Error('/session request timed out')));
    });
    const info = JSON.parse(session);
    assert.equal(info.sessionId, 'fixture');
    assert.equal(info.negotiatedCapabilities.protocolVersion, 1);

    const messages = readWire(cwd);
    const pi = name === 'pi-acp';
    const probing = negotiate && !pi;
    assert.deepEqual(messages.map(({ params }) => params.protocolVersion), probing ? [2, 1] : [1]);
    if (probing) {
      assert.notEqual(messages[0].pid, messages[1].pid);
      assert.deepEqual(messages[0].params.capabilities, {});
    }
    const { params } = messages.at(-1);
    assert.deepEqual(Object.keys(params).sort(), ['clientCapabilities', 'protocolVersion']);
    verifyV1Profile(params.clientCapabilities, name);
  } catch (error) {
    throw new Error(`${name} ${behavior}: ${error.message}\n${logs}`, { cause: error });
  } finally {
    server.kill('SIGTERM');
    const kill = setTimeout(() => server.kill('SIGKILL'), 3000);
    await closed;
    clearTimeout(kill);
  }
}

function verifyLiveV2WithoutSessionCapability(name) {
  const cwd = path.join(workspace, 'live-v2-' + name);
  const adapter = adapterFixture(cwd, 'unknownV2', name);
  const socket = path.join(cwd, 'acp.sock');
  const run = spawnSync(binary, ['acp-server', '--negotiate-protocol', '--socket', socket, '--', adapter], {
    cwd, encoding: 'utf8', timeout: 10000,
  });
  assert.ifError(run.error);
  assert.equal(run.status, 1, run.stderr);
  assert.match(run.stderr, /agent did not advertise ACP v2 session capabilities/);
  assert.equal(fs.existsSync(socket), false);
  assert.equal(fs.existsSync(path.join(cwd, '.acp-session-id')), false);
  const wire = readWire(cwd);
  assert.deepEqual(wire.map(({ params }) => params.protocolVersion), [2]);
  assert.throws(() => process.kill(wire[0].pid, 0), { code: 'ESRCH' });
}

async function main() {
  try {
    for (const behavior of ['selectV1', 'refuseV2', 'legacyParams', 'noCommonVersion', 'internalError', 'higherVersion', 'unknownV2', 'minimalV2', 'missingInfoV2', 'ambiguousResponse']) {
      verifyFallback(behavior);
    }
    verifyFallback('selectV1', 'claude-agent-acp');
    verifyFallback('refuseV2', 'claude-agent-acp');
    verifyFallback('unknownV2', 'claude-agent-acp');
    verifyPiWire();
    await verifyAdapters();
    for (const name of ['codex-acp', 'claude-agent-acp']) {
      await verifyLiveV1(name, 'selectV1');
      await verifyLiveV1(name, 'refuseV2');
      verifyLiveV2WithoutSessionCapability(name);
    }
    await verifyLiveV1('pi-acp', 'unknownV2');
    await verifyLiveV1('codex-acp', 'unknownV2', false);
  } finally {
    fs.rmSync(workspace, { recursive: true, force: true });
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
