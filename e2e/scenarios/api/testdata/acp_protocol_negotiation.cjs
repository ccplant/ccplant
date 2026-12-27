const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');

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
let requests = 0;
lines.on('line', (line) => {
  const request = JSON.parse(line);
  if (++requests !== 1 || request.method !== 'initialize') process.exit(2);
  const params = request.params;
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
  const base = { jsonrpc: '2.0', id: request.id };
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
  const messages = fs.readFileSync(path.join(cwd, 'wire.jsonl'), 'utf8').trim().split('\n').map(JSON.parse);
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
  assert.deepEqual(v1.clientCapabilities.fs, { readTextFile: true, writeTextFile: true });
  assert.ok(v1.clientCapabilities._meta.jetbrains.air.capabilities.includes('customInstructions'));
  const response = resultOf(run);
  assert.equal(response.protocolVersion, 1);
  assert.deepEqual(response.agentCapabilities.fixtureExtension, { kept: true });
  assert.equal(response.ignored, undefined);
}

function verifyPiWire() {
  const cwd = path.join(workspace, 'pi-v1');
  const result = resultOf(initialize(adapterFixture(cwd, 'unknownV2', 'pi-acp'), cwd));
  const messages = fs.readFileSync(path.join(cwd, 'wire.jsonl'), 'utf8').trim().split('\n').map(JSON.parse);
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

function verifyAdapters() {
  for (const [adapter, version, name] of [
    ['codex-acp', 2, '@agentclientprotocol/codex-acp'],
    ['claude-agent-acp', 2, '@agentclientprotocol/claude-agent-acp'],
    ['pi-acp', 1, 'pi-acp'],
  ]) {
    const result = resultOf(initialize(adapter, workspace));
    assert.equal(result.protocolVersion, version, adapter);
    const info = version === 2 ? result.info : result.agentInfo;
    assert.equal(info.name, name);
    assert.ok(info.version);
    if (version === 2) {
      assert.ok(result.capabilities.session.prompt);
      assert.ok(result.capabilities.providers);
      assert.equal(result.agentCapabilities, undefined);
    } else {
      assert.equal(result.agentCapabilities.loadSession, true);
      assert.equal(result.agentCapabilities.promptCapabilities.image, true);
      assert.equal(result.capabilities, undefined);
    }
    console.log(`${adapter} ${info.version}: ACP v${version}`);
  }
}

try {
  for (const behavior of ['selectV1', 'refuseV2', 'legacyParams', 'noCommonVersion', 'internalError', 'higherVersion', 'unknownV2', 'minimalV2', 'missingInfoV2', 'ambiguousResponse']) {
    verifyFallback(behavior);
  }
  verifyFallback('selectV1', 'claude-agent-acp');
  verifyFallback('refuseV2', 'claude-agent-acp');
  verifyFallback('unknownV2', 'claude-agent-acp');
  verifyPiWire();
  verifyAdapters();
} finally {
  fs.rmSync(workspace, { recursive: true, force: true });
}
