const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { spawn } = require('node:child_process');

const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'acp-v2-'));
const socketPath = path.join(cwd, 'acp.sock');
const adapter = path.join(cwd, 'codex-acp');
const instructionsPath = path.join(cwd, 'instructions.txt');
fs.writeFileSync(instructionsPath, 'Fixture instructions');
const binary = process.argv[2];
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));

fs.writeFileSync(adapter, `#!${process.execPath}
const fs = require('node:fs');
const lines = require('node:readline').createInterface({ input: process.stdin });
let initialized = false;
let active;
let loads = 0;
const send = message => console.log(JSON.stringify({ jsonrpc: '2.0', ...message }));
const update = (sessionId, sessionUpdate, fields = {}) =>
  send({ method: 'session/update', params: { sessionId, update: { sessionUpdate, ...fields }, vendorEnvelope: true } });
lines.on('line', line => {
  const { method, params, id } = JSON.parse(line);
  fs.appendFileSync('wire.jsonl', JSON.stringify({ pid: process.pid, method, params }) + '\\n');
  const reply = (result = {}) => send({ id, result });
  if (method === 'initialize' && !initialized && params.protocolVersion === 2) {
    initialized = true;
    return reply({ protocolVersion: 2, info: { name: 'fixture', version: '1' }, capabilities: { session: { fork: {}, systemPrompt: {} } }, vendor: 42 });
  }
  if (!initialized) process.exit(2);
  switch (method) {
    case 'session/new':
      active = 'original';
      update(active, 'future_update', { vendor: { payload: [1, 'two'] }, state: { vendorSpecific: true } });
      return reply({ sessionId: active, configOptions: [], vendorBaseline: 'new' });
    case 'session/prompt': {
      const state = { state: 'running', background: [{ id: 'work', future: true }] };
      update(active, 'state_update', state);
      update(active, 'state_update', { background: state.background, state: state.state });
      update('old-session', 'state_update', { state: 'idle' });
      update(active, 'user_message', { messageId: 'm1', content: params.prompt });
      return reply({ messageId: 'm1', vendorPrompt: true });
    }
    case 'session/cancel':
      update(active, 'state_update', { state: 'idle', stopReason: 'cancelled' });
      return;
    case 'session/resume':
      active = params.sessionId;
      if (params.replayFrom?.type === 'start') {
        if (++loads === 2) {
          update(active, 'user_message', { messageId: 'partial' });
          return send({ id, error: { code: -32000, message: 'truncated replay' } });
        }
        update(active, 'state_update', { state: 'running', stale: true });
        update(active, 'user_message', { messageId: 'm1', content: [{ type: 'text', text: 'hello' }] });
        update(active, 'cursor_update', { cursorId: 'cursor-1', capabilities: { fork: {} },
          anchor: { type: 'after', messageId: 'm1' } });
        update(active, 'replay_complete');
        update(active, 'replay_complete');
        update(active, 'state_update', { state: 'idle', vendor: 'current' });
      }
      return reply({ vendorBaseline: 'resume' });
    case 'session/fork':
      if (params.sessionId !== 'original' || params.cursorId !== 'cursor-1') process.exit(3);
      update('original', 'state_update', { state: 'running', stale: true });
      active = 'forked';
      update(active, 'state_update', { state: 'idle', vendor: 'fork' });
      return reply({ sessionId: active, vendorBaseline: 'fork' });
    case 'session/close':
      return reply();
    default:
      return send({ id, error: { code: -32601, message: 'unknown method' } });
  }
});
`, { mode: 0o700 });

function request(url, payload) {
  return new Promise((resolve, reject) => {
    const req = http.request({ socketPath, path: url, method: payload ? 'POST' : 'GET' }, res => {
      let body = '';
      res.setEncoding('utf8');
      res.on('data', chunk => { body += chunk; });
      res.on('error', reject);
      res.on('end', () => {
        if (res.statusCode === 204) return resolve();
        if (res.statusCode !== 200) return reject(new Error(`${url}: ${res.statusCode} ${body}`));
        try { resolve(JSON.parse(body)); } catch (error) { reject(error); }
      });
    });
    req.on('error', reject);
    req.setTimeout(3000, () => req.destroy(new Error(`${url} timed out`)));
    req.end(payload ? JSON.stringify(payload) : undefined);
  });
}

function rpc(method, params) {
  return request('/rpc', { jsonrpc: '2.0', id: 1, method, params });
}

function sse(count, lastID) {
  return new Promise((resolve, reject) => {
    const headers = lastID ? { 'Last-Event-ID': String(lastID) } : {};
    const req = http.get({ socketPath, path: '/sse', headers }, res => {
      let buffer = '';
      const events = [];
      res.setEncoding('utf8');
      res.on('data', chunk => {
        buffer += chunk;
        let end;
        while ((end = buffer.indexOf('\n\n')) >= 0) {
          const event = buffer.slice(0, end);
          buffer = buffer.slice(end + 2);
          if (!event.startsWith('id: ')) continue;
          const [id, data] = event.split('\n');
          events.push({ id: Number(id.slice(4)), message: JSON.parse(data.slice(6)) });
          if (events.length === count) {
            resolve(events);
            req.destroy();
            return;
          }
        }
      });
      res.on('error', reject);
    });
    req.on('error', reject);
    req.setTimeout(3000, () => req.destroy(new Error('SSE timed out')));
  });
}

async function withServer(run) {
  const server = spawn(binary, ['acp-server', '--negotiate-protocol', '--socket', socketPath, '--cwd', cwd, '--instructions-file', instructionsPath, '--', adapter], {
    cwd, stdio: ['ignore', 'ignore', 'pipe'],
  });
  let logs = '';
  let exited = false;
  server.stderr.on('data', chunk => { logs += chunk; });
  const done = new Promise(resolve => server.once('close', () => { exited = true; resolve(); }));
  try {
    for (let attempts = 0; attempts < 200 && !exited && !fs.existsSync(socketPath); attempts++) await pause(25);
    assert.ok(fs.existsSync(socketPath) && !exited, 'v2 server did not start');
    await run();
  } catch (error) {
    throw new Error(`${error.stack}\n${logs}`, { cause: error });
  } finally {
    server.kill('SIGTERM');
    const kill = setTimeout(() => server.kill('SIGKILL'), 3000);
    await done;
    clearTimeout(kill);
  }
}

async function main() {
  let cursor;
  try {
    await withServer(async () => {
      assert.equal((await request('/session')).initialize.vendor, 42);
      assert.equal((await request('/status')).status, 'unknown');
      const baseline = await sse(2);
      assert.deepEqual(baseline.map(event => event.id), [1, 2]);
      assert.equal(baseline[0].message.params.result.vendorBaseline, 'new');
      assert.deepEqual(baseline[1].message.params.update.vendor, { payload: [1, 'two'] });
      assert.deepEqual(baseline[1].message.params.update.state, { vendorSpecific: true });
      const sessionId = 'original';
      const events = sse(2, 2);
      const prompt = [{ type: 'text', text: 'hello', vendor: 'content' }];
      assert.deepEqual((await rpc('session/prompt', { sessionId, prompt, idempotencyKey: 'retry-1' })).result, { messageId: 'm1', vendorPrompt: true });
      assert.deepEqual((await events).map(event => event.id), [3, 4]);
      assert.equal((await request('/session')).state.state, 'running');
      const replay = await sse(2, 2);
      assert.equal(replay[1].message.params.update.content[0].vendor, 'content');
      assert.equal(replay[0].message.params.vendorEnvelope, true);
      const cancelling = sse(1, 4);
      await rpc('session/cancel', { sessionId });
      cursor = (await cancelling)[0].id;
      assert.equal(cursor, 5);
    });
    await withServer(async () => {
      const resumed = await sse(1, cursor);
      assert.equal(resumed[0].id, cursor + 1);
      assert.equal(resumed[0].message.params.reset, false);
      assert.equal((await request('/session')).state, null);
      assert.equal((await request('/messages'))[1].params.update.sessionUpdate, 'future_update');

      const sessionId = 'original';
      assert.equal((await rpc('session/load', { sessionId })).result.vendorBaseline, 'resume');
      const replay = await request('/messages');
      assert.equal(replay[0].params.reset, true);
      assert.deepEqual(replay.slice(1).map(message => message.params.update.sessionUpdate),
        ['state_update', 'user_message', 'cursor_update', 'replay_complete', 'state_update']);
      const afterLoad = await sse(replay.length, resumed[0].id);
      assert.deepEqual(afterLoad.map(event => event.message), replay);
      assert.equal(afterLoad[0].id, resumed[0].id + 1);
      assert.equal((await request('/session')).state.vendor, 'current');
      assert.equal((await rpc('session/load', { sessionId })).error.message, 'truncated replay');
      assert.deepEqual(await request('/messages'), replay);

      const fork = await rpc('session/fork', { sessionId, cursorId: 'cursor-1' });
      assert.equal(fork.result.sessionId, 'forked');
      assert.equal((await request('/session')).state.vendor, 'fork');
      assert.equal((await request('/messages')).length, 2);
      assert.equal((await rpc('session/prompt', { sessionId, prompt: [] })).error.code, -32602);
      assert.equal((await rpc('session/list', {})).result.sessions[0].sessionId, 'forked');
      await rpc('session/close', { sessionId: 'forked' });
      assert.equal((await request('/session')).closed, true);
      assert.equal((await request('/session')).state, null);
    });
    await withServer(async () => {
      assert.equal((await request('/session')).sessionId, 'forked');
      const wire = fs.readFileSync(path.join(cwd, 'wire.jsonl'), 'utf8').trim().split('\n').map(JSON.parse);
      const handshakes = wire.filter(message => message.method === 'initialize');
      assert.equal(handshakes.length, 3);
      const created = wire.find(message => message.method === 'session/new');
      assert.equal(created.pid, handshakes[0].pid);
      assert.deepEqual(created.params.systemPrompt, { mode: 'append', content: [{ type: 'text', text: 'Fixture instructions' }] });
      assert.deepEqual(wire.filter(message => message.method === 'session/resume').map(message => message.params.replayFrom),
        [undefined, { type: 'start' }, { type: 'start' }, undefined]);
    });
    console.log('ACP v2 baseline, live state, replay, resume, close and fork verified');
  } finally {
    fs.rmSync(cwd, { recursive: true, force: true });
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
