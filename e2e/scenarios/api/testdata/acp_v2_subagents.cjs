const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { setTimeout: pause } = require('node:timers/promises');

const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'acp-v2-subagents-'));
const socketPath = path.join(cwd, 'acp.sock');
const adapter = path.join(cwd, 'codex-acp');
fs.writeFileSync(adapter, `#!${process.execPath}
const assert = require('node:assert/strict');
const lines = require('node:readline').createInterface({ input: process.stdin });
const send = message => console.log(JSON.stringify({ jsonrpc: '2.0', ...message }));
const update = (sessionId, sessionUpdate, fields = {}) =>
  send({ method: 'session/update', params: { sessionId, update: { sessionUpdate, ...fields }, vendor: 7 } });
const announce = (parent, sessionId, fields = {}) => update(parent, 'subagent_update', { sessionId, ...fields });
let rejectLoad = false;
lines.on('line', line => {
  const { method, params, id, result, error } = JSON.parse(line);
  if (!method) {
    if (id === 'owned-permission') assert.equal(result.outcome.outcome, 'cancelled');
    else if (id === 'foreign-permission') assert.equal(error.code, -32602);
    else throw Error('unexpected response: ' + id);
    update('root', 'notice', { title: id });
    return;
  }
  const reply = (result = {}) => send({ id, result });
  switch (method) {
    case 'initialize':
      assert.equal(params.protocolVersion, 2);
      assert.deepEqual(params.capabilities, {});
      return reply({ protocolVersion: 2, info: { name: 'fixture', version: '1' }, capabilities: { session: { systemPrompt: {} } } });
    case 'session/new':
      rejectLoad = true;
      update('root', 'state_update', { state: 'running' });
      update('child', 'agent_message', { messageId: 'before-ownership' });
      announce('root', 'child', { capabilities: { cancel: {} }, state: { state: 'running' } });
      announce('child', 'nested');
      announce('root', 'nested');
      announce('nested', 'child');
      announce('stranger', 'foreign');
      update('nested', 'session_message', { messageId: 'm', senderSessionId: 'root', recipientSessionId: 'nested' });
      update('nested', 'session_message_chunk', { messageId: 'm', content: { type: 'text', text: 'delegated', extension: [1, 2] } });
      update('nested', 'state_update', { state: 'idle', stopReason: 'end_turn' });
      return reply({ sessionId: 'root' });
    case 'session/prompt':
      assert.equal(params.sessionId, 'root');
      for (const [id, sessionId] of [['owned-permission', 'nested'], ['foreign-permission', 'foreign']]) {
        send({ id, method: 'session/request_permission', params: { sessionId, title: 'Fixture permission',
          subject: { type: 'tool_call', toolCall: { toolCallId: 'fixture' } }, options: [] } });
      }
      return reply({ messageId: 'prompt' });
    case 'session/cancel':
      assert.equal(params.sessionId, 'child');
      update('child', 'state_update', { state: 'idle', stopReason: 'cancelled' });
      announce('root', 'child', { capabilities: null, state: { state: 'idle', stopReason: 'cancelled' } });
      return;
    case 'session/resume':
      assert.equal(params.sessionId, 'root');
      if (params.replayFrom) {
        if (rejectLoad) return send({ id, error: { code: -32000, message: 'replay unavailable' } });
        announce('root', 'child', { capabilities: { cancel: {} }, state: { state: 'running' } });
        announce('child', 'nested');
        update('nested', 'session_message', { messageId: 'historical', senderSessionId: 'unavailable' });
        update('nested', 'replay_complete');
        update('child', 'replay_complete');
        update('child', 'state_update', { state: 'idle', stopReason: 'end_turn' });
        update('root', 'replay_complete');
        announce('root', 'new-child', { capabilities: null });
        update('new-child', 'state_update', { state: 'running' });
      } else {
        announce('root', 'child');
      }
      return reply();
    default:
      throw Error('unexpected adapter request: ' + method);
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
        try {
          assert.equal(res.statusCode, 200, body);
          resolve(JSON.parse(body));
        } catch (error) { reject(error); }
      });
    });
    req.on('error', reject);
    req.setTimeout(3000, () => req.destroy(new Error(url + ' timed out')));
    req.end(payload ? JSON.stringify(payload) : undefined);
  });
}

const rpc = (method, sessionId) => request('/rpc', { jsonrpc: '2.0', id: 1, method, params: { sessionId } });

async function withServer(run) {
  const server = spawn(process.argv[2], ['acp-server', '--negotiate-protocol', '--socket', socketPath, '--cwd', cwd, '--', adapter], {
    cwd, stdio: ['ignore', 'ignore', 'pipe'],
  });
  let logs = '';
  let exited = false;
  server.stderr.on('data', chunk => { logs += chunk; });
  const done = new Promise(resolve => server.once('close', () => { exited = true; resolve(); }));
  try {
    for (let i = 0; i < 200 && !exited && !fs.existsSync(socketPath); i++) await pause(25);
    assert.ok(fs.existsSync(socketPath) && !exited, 'v2 server did not start');
    await run();
  } catch (error) {
    throw new Error(error.stack + '\n' + logs, { cause: error });
  } finally {
    server.kill('SIGTERM');
    const kill = setTimeout(() => server.kill('SIGKILL'), 3000);
    await done;
    clearTimeout(kill);
  }
}

async function main() {
  try {
    await withServer(async () => {
      const session = await request('/session');
      assert.equal(session.state.state, 'running');
      assert.deepEqual(Object.keys(session.subagents).sort(), ['child', 'nested']);
      assert.equal(session.subagents.child.parentSessionId, 'root');
      assert.equal(session.subagents.child.canCancel, true);
      assert.equal(session.subagents.nested.parentSessionId, 'child');
      assert.equal(session.subagents.nested.state.stopReason, 'end_turn');

      const messages = (await request('/messages')).slice(1).map(message => message.params);
      assert.deepEqual(messages.map(event => [event.sessionId, event.update.sessionUpdate]), [
        ['root', 'state_update'], ['root', 'subagent_update'], ['child', 'subagent_update'],
        ['nested', 'session_message'], ['nested', 'session_message_chunk'], ['nested', 'state_update'],
      ]);
      assert.equal(messages[4].vendor, 7);
      assert.deepEqual(messages[4].update.content.extension, [1, 2]);
      assert.equal((await rpc('session/prompt', 'child')).error.code, -32602);
      assert.equal((await rpc('session/close', 'nested')).error.code, -32602);
      assert.equal((await rpc('session/cancel', 'nested')).error.code, -32602);
      assert.equal((await rpc('session/cancel', 'foreign')).error.code, -32602);
      assert.equal((await rpc('session/prompt', 'root')).result.messageId, 'prompt');
      let notices = [];
      for (let i = 0; i < 100; i++) {
        notices = (await request('/messages')).filter(event => event.params.update?.sessionUpdate === 'notice');
        if (notices.length === 2) break;
        await pause(25);
      }
      assert.deepEqual(notices.map(event => event.params.update.title).sort(), ['foreign-permission', 'owned-permission']);
      const beforeLoad = await request('/session');
      assert.equal((await rpc('session/load', 'root')).error.message, 'replay unavailable');
      assert.deepEqual(await request('/session'), beforeLoad);
      assert.deepEqual((await rpc('session/cancel', 'child')).result, {});
      let child;
      for (let i = 0; i < 100; i++) {
        child = (await request('/session')).subagents.child;
        if (!child.canCancel) break;
        await pause(25);
      }
      assert.equal(child.state.stopReason, 'cancelled');
      assert.equal((await request('/session')).state.state, 'running');
      assert.equal((await rpc('session/cancel', 'child')).error.code, -32602);
    });
    await withServer(async () => {
      const session = await request('/session');
      assert.equal(session.subagents.child.state, null);
      assert.equal((await rpc('session/cancel', 'child')).error.code, -32602);
      assert.ok((await request('/messages')).some(message => message.params?.update?.stopReason === 'cancelled'));
      assert.deepEqual((await rpc('session/load', 'root')).result, {});
      const replay = await request('/session');
      assert.equal(replay.state, null);
      assert.equal(replay.busy, false);
      assert.equal(replay.subagents.child.state.stopReason, 'end_turn');
      assert.equal(replay.subagents.child.canCancel, false);
      assert.equal(replay.subagents.nested.state, null);
      assert.equal(replay.subagents['new-child'].state.state, 'running');
      const history = (await request('/messages')).slice(1);
      const completions = history.filter(event => event.params.update.sessionUpdate === 'replay_complete');
      assert.deepEqual(completions.map(event => event.params.sessionId), ['nested', 'child', 'root']);
      assert.deepEqual(completions.map(event => event.backgroundWork?.map(work => work.state)), [undefined, undefined, ['suspended']]);
      assert.ok(history.some(event => event.params.update.senderSessionId === 'unavailable'));
    });
    console.log('ACP v2 subagent ownership, native updates, completion, cancellation and replay passed');
  } finally {
    fs.rmSync(cwd, { recursive: true, force: true });
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
