const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { setTimeout: delay } = require('node:timers/promises');

function adapter() {
  const assert = require('node:assert/strict');
  const fs = require('node:fs');
  const lines = require('node:readline').createInterface({ input: process.stdin });
  const supported = process.env.FIXTURE_REWIND_SUPPORTED === '1';
  const send = fields => console.log(JSON.stringify({ jsonrpc: '2.0', ...fields }));
  const update = (sessionUpdate, fields, sessionId = 'fixture') =>
    send({ method: 'session/update', params: { sessionId, update: { sessionUpdate, ...fields } } });
  const text = content => ({ content: { type: 'text', text: content } });
  const cursor = (index, position = 'after', sessionId, rewind = true) => update('cursor_update', {
    cursorId: `before:${index}`, capabilities: { fork: {}, ...(rewind ? { rewind: {} } : {}) },
    anchor: { position, type: position === 'before' ? 'user_message' : 'agent_message', messageId: `msg-${index - 1}` },
  }, sessionId);
  const history = fs.existsSync('provider.json') ? JSON.parse(fs.readFileSync('provider.json')) : [];
  const save = () => fs.writeFileSync('provider.json', JSON.stringify(history));
  let background = false;
  let childWork = false;

  lines.on('line', line => {
    const { id, method, params } = JSON.parse(line);
    if (method === 'initialize') {
      assert.equal(params.clientCapabilities._meta?.jetbrains.air.capabilities.includes('sessionRewind') ?? false, supported);
      send({ id, result: { protocolVersion: 1, agentCapabilities: { loadSession: true },
        _meta: { jetbrains: { air: { version: 1, capabilities: ['sessionRewind', 'agentFileChangeReport', 'nativeSubagentSessions'] } } } } });
      return;
    }
    if (method === 'session/load') {
      history.forEach((prompt, index) => {
        update('user_message_chunk', text(prompt));
        if (index > 0) cursor(index, 'before');
        update('agent_message_chunk', text(`answer: ${prompt}`));
      });
    }
    if (method === 'session/new' || method === 'session/load') {
      send({ id, result: { sessionId: 'fixture' } });
      return;
    }
    assert.equal(params.sessionId, 'fixture');
    if (method === 'session/prompt') {
      const prompt = params.prompt[0].text;
      if (history.length) {
        cursor(999, 'after', 'foreign');
        cursor(history.length, 'after', undefined, supported);
      }
      history.push(prompt);
      save();
      if (prompt === 'keep this turn') {
        fs.writeFileSync('kept.txt', 'workspace contents from retained turn');
        const { requestId } = params._meta.jetbrains.air.agentFileChangeReportRequest;
        update('session_info_update', { _meta: { jetbrains: { air: {
          version: 1, agentFileChangeReport: {
            version: 1, requestId, status: 'reported', paths: [require('node:path').resolve('kept.txt')], declaredComplete: true,
          },
        } } } });
        update('subagent_update', { sessionId: 'retained-child', title: 'retained child', state: { state: 'idle' } });
      }
      if (prompt === 'discard this turn') {
        fs.writeFileSync('work.txt', 'workspace contents from discarded turn');
        update('tool_call', { toolCallId: 'edit', status: 'pending', kind: 'edit' });
        update('tool_call_update', { toolCallId: 'edit', status: 'completed' });
        update('async_task_spawned', { asyncTaskId: 'task', state: 'running', canStop: true });
        background = true;
        childWork = true;
        update('subagent_update', { sessionId: 'child', title: 'discarded child', state: { state: 'running' } });
        update('async_task_spawned', { asyncTaskId: 'task', state: 'running', canStop: true }, 'child');
        update('async_task_state_update', { asyncTaskId: 'task', state: 'completed' }, 'foreign');
      }
      if (prompt === 'finish background work') {
        update('async_task_state_update', { asyncTaskId: 'task', state: 'completed' });
        background = false;
      }
      if (prompt === 'mark subagent idle') {
        update('subagent_update', { sessionId: 'child', state: { state: 'idle' } });
      }
      if (prompt === 'finish subagent') {
        update('async_task_state_update', { asyncTaskId: 'task', state: 'completed' }, 'child');
        childWork = false;
      }
      if (prompt === 'spawn native child') {
        update('subagent_spawned', { subagentSessionId: 'native', name: 'native child' });
      }
      if (prompt === 'end native child') {
        update('subagent_state_update', { subagentSessionId: 'native', state: 'completed' });
      }
      update('agent_message_chunk', text(`answer: ${prompt}`));
      send({ id, result: { stopReason: 'end_turn' } });
      return;
    }
    assert.equal(method, '_session/rewind');
    assert.equal(supported, true);
    assert.equal(background, false, 'the bridge must refuse tracked background work before forwarding');
    assert.equal(childWork, false, 'the bridge must refuse owned child work before forwarding');
    const index = Number(params.cursorId.slice('before:'.length));
    assert.ok(index > 0 && index < history.length);
    history.splice(index);
    save();
    send({ id, result: { rewound: true } });
  });
}

function request(socketPath, route, body) {
  return new Promise((resolve, reject) => {
    const req = http.request({
      socketPath, path: route, method: body ? 'POST' : 'GET',
      headers: { 'Content-Type': 'application/json' },
    }, res => {
      res.setEncoding('utf8');
      let data = '';
      res.on('data', chunk => { data += chunk; });
      res.on('end', () => {
        try {
          assert.equal(res.statusCode, body?.method === 'session/prompt' ? 202 : 200, data);
          resolve(JSON.parse(data));
        } catch (error) { reject(error); }
      });
    });
    req.setTimeout(5000, () => req.destroy(new Error('HTTP timeout')));
    req.on('error', reject);
    req.end(body && JSON.stringify(body));
  });
}

function replayThroughRewind(socketPath, lastEventId) {
  return new Promise((resolve, reject) => {
    const request = http.get({ socketPath, path: '/sse', headers: { 'Last-Event-ID': lastEventId } }, response => {
      const events = [];
      let buffer = '';
      response.setEncoding('utf8');
      response.on('data', chunk => {
        buffer += chunk;
        let end;
        while ((end = buffer.indexOf('\n\n')) >= 0) {
          const frame = buffer.slice(0, end);
          buffer = buffer.slice(end + 2);
          const data = frame.split('\n').find(line => line.startsWith('data: '));
          if (!data) continue;
          const event = JSON.parse(data.slice(6));
          events.push(event);
          if (event.method === '_ccplant/rewind_result' && event.params.result.rewound) {
            request.destroy();
            resolve(events);
            return;
          }
        }
      });
    });
    request.setTimeout(5000, () => request.destroy(new Error('SSE rewind timeout')));
    request.on('error', reject);
  });
}

async function waitFor(check) {
  for (let attempt = 0; attempt < 200; attempt++) {
    const value = await check();
    if (value) return value;
    await delay(20);
  }
  throw new Error('timed out waiting for fixture');
}

async function run(binary, dir, name, check) {
  fs.mkdirSync(dir, { recursive: true });
  const socket = path.join(dir, 'acp.sock');
  const command = path.join(dir, name);
  fs.writeFileSync(command, `#!${process.execPath}\n(${adapter})();\n`, { mode: 0o700 });
  const processHandle = spawn(binary, ['acp-server', '--socket', socket, '--cwd', dir,
    '--history-file', path.join(dir, 'history'), '--', command], {
    cwd: dir, env: { ...process.env, FIXTURE_REWIND_SUPPORTED: name === 'pi-acp' ? '0' : '1' },
  });
  const closed = new Promise(resolve => processHandle.once('close', resolve));
  processHandle.stdout.resume();
  let logs = '';
  processHandle.stderr.on('data', chunk => { logs += chunk; });
  processHandle.on('error', error => { logs += error.message; });
  try {
    await waitFor(() => fs.existsSync(socket));
    const get = route => request(socket, route);
    const rpc = (method, params, id = 1) => request(socket, '/rpc', {
      jsonrpc: '2.0', id, method, params: { sessionId: 'fixture', ...params },
    });
    let promptID = 10;
    const prompt = async text => {
      const id = promptID++;
      await rpc('session/prompt', { prompt: [{ type: 'text', text }] }, id);
      await waitFor(async () => (await get('/messages')).messages.some(message => message.id === id && message.result?.stopReason));
      if (text !== 'discard this turn') await waitFor(async () => (await get('/status')).status === 'stable');
    };
    const rewind = (cursorId, confirmed = true, sessionId = 'fixture') => rpc('_session/rewind', { cursorId, confirmed, sessionId });
    await check({ get, prompt, rewind, replay: lastEventId => replayThroughRewind(socket, lastEventId) });
  } catch (error) {
    throw new Error(`${name}: ${error.message}\n${logs.slice(-2500)}`, { cause: error });
  } finally {
    processHandle.kill('SIGTERM');
    await closed;
    fs.rmSync(socket, { force: true });
  }
}

async function main() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'acp-rewind-'));
  const binary = process.argv[2];
  try {
    for (const name of ['codex-acp', 'claude-agent-acp']) {
      const dir = path.join(root, name);
      await run(binary, dir, name, async ({ get, prompt, rewind, replay }) => {
        assert.equal((await get('/session')).supportsRewind, true);
        await prompt('keep this turn');
        assert.match(JSON.stringify((await get('/messages')).messages), /"fileChanges".*"kept.txt"/);
        await prompt('discard this turn');
        const before = await get('/messages');
        assert.deepEqual(before.userPrompts.map(point => point.rewindCursorId), [undefined, 'before:1']);
        assert.ok((await rewind('before:1', false)).error);
        assert.ok((await rewind('before:1', true, 'foreign')).error);
        assert.ok((await rewind('before:1', true, 'child')).error);
        assert.match(JSON.stringify(before.messages), /retained child/);
        assert.ok((await rewind('before:999')).error);
        assert.deepEqual((await rewind('before:1')).result, { rewound: false, reason: 'backgroundWork' });
        await prompt('finish background work');
        assert.deepEqual((await rewind('before:1')).result, { rewound: false, reason: 'backgroundWork' });
        await prompt('mark subagent idle');
        assert.deepEqual((await rewind('before:1')).result, { rewound: false, reason: 'backgroundWork' });
        assert.equal((await get('/messages')).userPromptCount, 4);
        await prompt('finish subagent');
        await prompt('spawn native child');
        assert.deepEqual((await rewind('before:1')).result, { rewound: false, reason: 'backgroundWork' });
        await prompt('end native child');
        const cursors = (await get('/session')).cursors;
        assert.ok(cursors.some(cursor => cursor.cursorId === 'before:1' && cursor.fork));
        assert.ok(cursors.every(cursor => cursor.cursorId !== 'before:999'));
        assert.deepEqual((await rewind('before:1')).result, { rewound: true });
        const after = await get('/messages');
        assert.equal(after.userPromptCount, 1);
        assert.deepEqual((await get('/session')).cursors ?? [], []);
        assert.ok(after.lastEventId > before.lastEventId);
        assert.deepEqual(after.lastRewind, { cursorId: 'before:1', result: { rewound: true } });
        const replayed = await replay(before.lastEventId);
        assert.doesNotMatch(JSON.stringify(replayed), /finish background work|finish subagent|async_task/);
        assert.equal(replayed.at(-1).params.cursorId, 'before:1');
        assert.equal(replayed.at(-1).params.confirmed, true);
        assert.match(JSON.stringify(after.messages), /answer: keep this turn/);
        assert.doesNotMatch(JSON.stringify(after.messages), /discard this turn|discarded child|async_task|tool_call|fileChanges/);
        assert.match(JSON.stringify(after.messages), /retained child/);
        assert.ok((await rewind('before:1')).error);
        assert.equal(fs.readFileSync(path.join(dir, 'kept.txt'), 'utf8'), 'workspace contents from retained turn');
        assert.equal(fs.readFileSync(path.join(dir, 'work.txt'), 'utf8'), 'workspace contents from discarded turn');
      });
      await run(binary, dir, name, async ({ get, prompt }) => {
        const restored = await get('/messages');
        assert.equal(restored.lastSuccessfulRewindCursorId, 'before:1');
        assert.deepEqual(restored.lastRewind, { cursorId: 'before:1', result: { rewound: true } });
        assert.deepEqual(restored.userPrompts.map(point => point.preview), ['keep this turn']);
        assert.deepEqual(JSON.parse(fs.readFileSync(path.join(dir, 'provider.json'))), ['keep this turn']);
        await prompt('new branch');
        const afterPrompt = await get('/messages');
        assert.equal(afterPrompt.userPromptCount, 2);
        assert.match(JSON.stringify(afterPrompt.messages), /retained child/);
        assert.doesNotMatch(JSON.stringify(restored.messages), /fileChanges|discarded child/);
      });
    }
    await run(binary, path.join(root, 'pi'), 'pi-acp', async ({ get, prompt, rewind }) => {
      assert.equal((await get('/session')).supportsRewind, undefined);
      await prompt('first');
      await prompt('second');
      assert.ok((await rewind('before:1')).error);
    });
    console.log('AIR rewind negotiation, lifecycle refusals, workspace, transcript and restart verified');
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
