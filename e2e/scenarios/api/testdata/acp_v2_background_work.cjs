const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { setTimeout: sleep } = require('node:timers/promises');

const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'acp-v2-work-'));
const socketPath = path.join(cwd, 'acp.sock');
const adapter = path.join(cwd, 'codex-acp');
const instructions = path.join(cwd, 'instructions.txt');
fs.writeFileSync(instructions, '');
const sessionId = 'background-fixture';

fs.writeFileSync(adapter, `#!${process.execPath}
const readline = require('node:readline');
const sessionId = ${JSON.stringify(sessionId)};
const tool = { type: 'tool_call', toolCallId: 'job' };
const terminal = { type: 'terminal', terminalId: 'job' };
const child = { type: 'subagent', sessionId: 'child' };
const send = value => console.log(JSON.stringify({ jsonrpc: '2.0', ...value }));
const update = (sessionUpdate, fields) => send({ method: 'session/update', params: { sessionId, update: { sessionUpdate, ...fields } } });
const state = (state, background, stopReason) => update('state_update', { state, background, stopReason });
let stopRequests = 0;
readline.createInterface({ input: process.stdin }).on('line', line => {
  const { id, method, params } = JSON.parse(line);
  const reply = (result = {}) => send({ id, result });
  switch (method) {
    case 'initialize':
      return reply({ protocolVersion: 2, info: { name: 'background fixture', version: '1' }, capabilities: { session: {} } });
    case 'session/new':
      state('idle', []);
      return reply({ sessionId });
    case 'session/prompt':
      update('tool_call_update', { toolCallId: 'job', status: 'in_progress', title: 'Watcher', capabilities: { cancel: {} } });
      update('terminal_update', { terminalId: 'job', command: 'server', output: { data: 'c3RhcnRpbmc=' } });
      state('running', [tool, terminal]);
      return reply({ messageId: 'inserted' });
    case 'session/cancel':
      state('idle', [tool, terminal], 'cancelled');
      return;
    case 'tool_call/cancel':
      if (params.sessionId !== sessionId || params.toolCallId !== 'job') process.exit(2);
      if (++stopRequests === 1) return send({ id, error: { code: -32000, message: 'temporary failure' } });
      return reply();
    case 'session/status':
      update('tool_call_update', { toolCallId: 'job', status: 'cancelled' });
      update('terminal_update', { terminalId: 'job', exitStatus: { exitCode: 4 } });
      update('subagent_update', { sessionId: 'child', title: 'Detached child', state: { state: 'running' } });
      state('idle', [child]);
      return reply();
    case 'session/resume':
      update('subagent_update', { sessionId: 'child', title: 'Detached child', state: { state: 'idle', background: [] } });
      state('idle', [], 'cancelled');
      return reply({ sessionId });
    default:
      return send({ id, error: { code: -32601, message: method } });
  }
});
`, { mode: 0o700 });

function request(url, body) {
  return new Promise((resolve, reject) => {
    const req = http.request({ socketPath, path: url, method: body ? 'POST' : 'GET' }, res => {
      let data = '';
      res.setEncoding('utf8');
      res.on('data', chunk => { data += chunk; });
      res.on('error', reject);
      res.on('end', () => {
        try {
          assert.equal(res.statusCode, 200, data);
          resolve(JSON.parse(data));
        } catch (error) { reject(error); }
      });
    });
    req.on('error', reject);
    req.setTimeout(5000, () => req.destroy(new Error(`${url} timed out`)));
    req.end(body && JSON.stringify(body));
  });
}

const rpc = (method, params = {}) =>
  request('/rpc', { jsonrpc: '2.0', id: 1, method, params: { sessionId, ...params } });

async function withServer(run) {
  const server = spawn(process.argv[2], ['acp-server', '--negotiate-protocol', '--socket', socketPath, '--cwd', cwd, '--instructions-file', instructions, '--', adapter], {
    cwd, stdio: ['ignore', 'ignore', 'pipe'],
  });
  let logs = '';
  server.stderr.on('data', chunk => { logs += chunk; });
  const done = new Promise(resolve => server.once('close', resolve));
  try {
    for (let attempts = 0; attempts < 200 && server.exitCode === null; attempts++) {
      if (fs.existsSync(socketPath)) break;
      await sleep(25);
    }
    assert.ok(fs.existsSync(socketPath) && server.exitCode === null, 'v2 server did not start');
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

const history = () => request('/messages?format=history');
const projections = messages => messages.flatMap(message => message.backgroundWork ?? []);

function nextEvent(cursor) {
  return new Promise((resolve, reject) => {
    const req = http.get({ socketPath, path: `/sse?lastEventId=${cursor}` }, async res => {
      try {
        assert.equal(res.statusCode, 200);
        res.setEncoding('utf8');
        let buffer = '';
        for await (const chunk of res) {
          buffer += chunk;
          const end = buffer.indexOf('\n\n');
          if (end < 0) continue;
          const [id, data] = buffer.slice(0, end).split('\n');
          resolve({ id: Number(id.slice(4)), message: JSON.parse(data.slice(6)) });
          return;
        }
        reject(new Error('SSE ended before the next event'));
      } catch (error) {
        reject(error);
      } finally {
        req.destroy();
      }
    });
    req.on('error', reject);
    req.setTimeout(5000, () => req.destroy(new Error('SSE timed out')));
  });
}

async function main() {
  try {
    let beforeRestart;
    await withServer(async () => {
      assert.equal((await request('/session')).protocolVersion, 2);
      assert.equal((await rpc('session/prompt', { prompt: [{ type: 'text', text: 'Start work' }] })).result.messageId, 'inserted');
      await rpc('session/cancel');
      let active;
      for (let attempts = 0; attempts < 100; attempts++) {
        active = projections((await history()).messages);
        if (active.some(event => event.stopReason === 'cancelled')) break;
        await sleep(25);
      }
      assert.equal(active.filter(event => event.stopReason === 'cancelled').length, 1);
      assert.equal(active.find(event => event.workType === 'tool_call').canStop, true);
      assert.equal(active.find(event => event.workType === 'terminal').summary, 'starting');
      assert.equal((await request('/session')).busy, true);

      const stop = () => rpc('_session/async_task/stop', { workType: 'tool_call', asyncTaskId: 'job' });
      assert.equal((await stop()).error.message, 'temporary failure');
      const beforeStop = await history();
      assert.deepEqual((await stop()).result, {});
      assert.equal((await stop()).error.code, -32602);
      const afterStop = await history();
      assert.deepEqual(await nextEvent(beforeStop.lastEventId), {
        id: afterStop.lastEventId,
        message: afterStop.messages.at(-1),
      });
      const stopping = projections(afterStop.messages).filter(event => event.workType === 'tool_call').at(-1);
      assert.equal(stopping.stopping, true);
      assert.equal(stopping.state, 'running');
      await rpc('session/status');
      beforeRestart = await history();
      const finished = projections(beforeRestart.messages);
      assert.ok(finished.some(event => event.workType === 'tool_call' && event.state === 'cancelled'));
      assert.ok(finished.some(event => event.workType === 'terminal' && event.state === 'failed'));
      assert.ok(finished.some(event => event.workType === 'subagent' && event.state === 'running'));
    });

    await withServer(async () => {
      const restored = await history();
      assert.ok(restored.lastEventId > beforeRestart.lastEventId);
      assert.deepEqual(restored.messages.slice(0, beforeRestart.messages.length), beforeRestart.messages);
      const resumed = projections(restored.messages.slice(beforeRestart.messages.length));
      assert.deepEqual(resumed.map(event => event.state), ['suspended', 'idle']);
      assert.equal(resumed.some(event => event.stopReason), false);
      assert.equal((await request('/session')).busy, false);
    });
    console.log('ACP v2 background cancellation, failure and durable resume verified');
  } finally {
    fs.rmSync(cwd, { recursive: true, force: true });
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
