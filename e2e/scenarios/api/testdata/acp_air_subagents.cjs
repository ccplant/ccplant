const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { setTimeout: delay } = require('node:timers/promises');

function mockAdapter() {
  const lines = require('node:readline').createInterface({ input: process.stdin });
  const pi = path.basename(process.argv[1]) === 'pi-acp';
  const claude = path.basename(process.argv[1]) === 'claude-agent-acp';
  const background = fs.existsSync('background-mode');
  const send = message => console.log(JSON.stringify({ jsonrpc: '2.0', ...message }));
  const update = (sessionId, sessionUpdate, fields) =>
    send({ method: 'session/update', params: { sessionId, update: { sessionUpdate, ...fields } } });
  const chunk = (id, text) => update(id, 'agent_message_chunk', { content: { type: 'text', text } });
  const announce = (parent, child) =>
    update(parent, 'subagent_spawned', { subagentSessionId: child, name: child, task: `Task for ${child}` });
  const ended = (parent, child, state) =>
    update(parent, 'subagent_state_update', { subagentSessionId: child, state });
  function transcript() {
    announce('foreign', 'intruder');
    ended('root', 'phantom', 'completed');
    chunk('nested', 'too early');
    announce('root', 'child');
    announce('child', 'nested');
    announce('root', 'nested');
    chunk('nested', 'nested answer');
    ended('root', 'nested', 'completed');
    ended('child', 'nested', 'disconnected');
    ended('root', 'child', 'cancelled');
    chunk('root', 'root answer');
  }

  lines.on('line', line => {
    const { id, method, params, result } = JSON.parse(line);
    if (id === 'permission') {
      assert.equal(result.outcome.outcome, 'cancelled');
      fs.writeFileSync('permission-cancelled', '');
    } else if (method === 'initialize') {
      const capabilities = params.clientCapabilities;
      assert.equal(params.protocolVersion, 1);
      assert.equal(Boolean(capabilities.subagents), !pi);
      assert.equal(capabilities._meta?.jetbrains?.air?.capabilities?.includes('nativeSubagentSessions') ?? false, !pi);
      assert.equal(capabilities._meta?.jetbrains?.air?.capabilities?.includes('backgroundSubagents') ?? false, claude);
      // Pi must ignore the extension even if the peer advertises it.
      const extensions = ['nativeSubagentSessions'];
      if (background) extensions.push('backgroundSubagents');
      send({ id, result: { protocolVersion: 1, agentCapabilities: { loadSession: true },
        _meta: { jetbrains: { air: { version: 1, capabilities: extensions } } } } });
    } else if (method === 'session/new') {
      fs.writeFileSync('setup', method);
      send({ id, result: { sessionId: 'root' } });
    } else if (method === 'session/load') {
      assert.equal(params.sessionId, 'root');
      fs.writeFileSync('setup', method);
      if (background) {
        announce('root', 'historical');
        chunk('historical', 'replayed partial output');
      } else if (!fs.existsSync('skip-adapter-replay')) transcript();
      send({ id, result: {} });
    } else if (method === 'session/prompt') {
      assert.equal(params.sessionId, 'root');
      if (background) {
        announce('root', 'child');
        announce('child', 'nested');
        update('root', 'async_task_spawned', { asyncTaskId: 'child', state: 'running' });
        send({ id, result: { stopReason: 'end_turn' } });
        void waitFor(() => fs.existsSync('release-progress')).then(() => {
          chunk('nested', 'progress after prompt');
          ended('root', 'child', 'completed');
          update('root', 'async_task_state_update', { asyncTaskId: 'child', state: 'completed' });
        });
        return;
      }
      if (!pi) {
        announce('root', 'approval-child');
        send({ id: 'permission', method: 'session/request_permission', params: {
          sessionId: 'approval-child', toolCall: { toolCallId: 'tool', title: 'Approve test tool' },
          options: [{ optionId: 'allow', kind: 'allow_once', name: 'Allow' }],
        } });
      }
      transcript();
      send({ id, result: { stopReason: 'end_turn' } });
    } else if (method === 'session/cancel') {
      assert.equal(params.sessionId, 'root');
      if (background) {
        void waitFor(() => fs.existsSync('release-cancel')).then(() => ended('child', 'nested', 'cancelled'));
      } else {
        ended('root', 'approval-child', 'cancelled');
      }
    }
  });
}

function request(socketPath, route, body, expected = 200) {
  return new Promise((resolve, reject) => {
    const req = http.request({
      socketPath, path: route, method: body ? 'POST' : 'GET',
      headers: { 'Content-Type': 'application/json' },
    }, response => {
      let data = '';
      response.setEncoding('utf8');
      response.on('data', chunk => { data += chunk; });
      response.on('end', () => {
        try {
          assert.equal(response.statusCode, expected, data);
          resolve(JSON.parse(data));
        } catch (error) { reject(error); }
      });
    });
    req.setTimeout(2000, () => req.destroy(new Error('HTTP timeout')));
    req.on('error', reject);
    req.end(body && JSON.stringify(body));
  });
}

async function waitFor(check) {
  const deadline = Date.now() + 5000;
  while (Date.now() < deadline) {
    const result = await check();
    if (result) return result;
    await delay(20);
  }
  throw new Error('Timeout waiting for native AIR subagent fixture');
}

function observePermissions(socketPath) {
  let permissions = [];
  const req = http.get({ socketPath, path: '/sse' }, response => {
    let buffer = '';
    response.setEncoding('utf8');
    response.on('data', chunk => {
      buffer += chunk;
      let boundary;
      while ((boundary = buffer.indexOf('\n\n')) !== -1) {
        const frame = buffer.slice(0, boundary);
        buffer = buffer.slice(boundary + 2);
        if (frame.startsWith('event: acp_permission\n')) {
          const data = frame.split('\n').find(line => line.startsWith('data: '));
          permissions = JSON.parse(data.slice(6)).params;
        }
      }
    });
  });
  return { snapshot: () => permissions, close: () => req.destroy() };
}

async function runAdapter(binary, dir, name, check) {
  fs.mkdirSync(dir, { recursive: true });
  const socket = path.join(dir, 'acp.sock');
  const adapter = path.join(dir, name);
  fs.writeFileSync(adapter, `#!${process.execPath}\n${['assert', 'fs', 'path'].map(module =>
    `const ${module} = require('node:${module}');`).join('\n')}\nconst { setTimeout: delay } = require('node:timers/promises');\n${waitFor}\n(${mockAdapter})();\n`, { mode: 0o700 });
  const server = spawn(binary, [
    'acp-server', '--socket', socket, '--cwd', dir, '--history-file', path.join(dir, 'history'), '--', adapter,
  ], { cwd: dir, stdio: ['ignore', 'ignore', 'pipe'] });
  let logs = '';
  server.stderr.on('data', chunk => { logs += chunk; });
  server.on('error', error => { logs += error.message; });
  const closed = new Promise(resolve => server.once('close', resolve));
  try {
    await waitFor(() => fs.existsSync(socket));
    const rpc = (method, params, status) =>
      request(socket, '/rpc', { jsonrpc: '2.0', id: 1, method, params: { sessionId: 'root', ...params } }, status);
    const messages = async () => (await request(socket, '/messages')).messages;
    await check(rpc, messages, fs.readFileSync(path.join(dir, 'setup'), 'utf8'), socket);
  } catch (error) {
    throw new Error(`${name}: ${error.message}\n${logs.slice(-3000)}`, { cause: error });
  } finally {
    server.kill('SIGTERM');
    await closed;
    fs.rmSync(socket, { force: true });
  }
}

function transcriptUpdates(messages) {
  return messages.filter(message => message.method === 'session/update').map(message => {
    assert.equal(message.params.sessionId, 'root');
    return message.params.update;
  });
}

function checkTree(updates, spawnState) {
  const events = updates.filter(update => update.subagent).map(update => update.subagent)
    .filter(event => event.update.sessionId !== 'approval-child');
  assert.deepEqual(events.map(({ sessionId, update }) =>
    [sessionId, update.sessionUpdate, update.sessionId ?? update.content?.text, update.state?.stopReason ?? update.state?.state]), [
    ['root', 'subagent_update', 'child', spawnState],
    ['child', 'subagent_update', 'nested', spawnState],
    ['nested', 'agent_message_chunk', 'nested answer', undefined],
    ['child', 'subagent_update', 'nested', 'unknown'],
    ['root', 'subagent_update', 'child', 'cancelled'],
  ]);
  assert.equal(events[0].update.description, 'Task for child');
  assert.deepEqual(updates.filter(update => update.sessionUpdate === 'agent_message_chunk')
    .map(update => update.content.text), ['root answer']);
  return events;
}

async function main() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'air-subagents-'));
  const binary = process.argv[2];
  const prompt = { prompt: [{ type: 'text', text: 'Run a child session' }] };
  const awaitAnswer = messages => waitFor(async () => {
    const updates = transcriptUpdates(await messages());
    return updates.some(update => update.content?.text === 'root answer') && updates;
  });
  try {
    for (const name of ['codex-acp', 'claude-agent-acp', 'pi-acp']) {
      const workspace = path.join(dir, name);
      await runAdapter(binary, workspace, name, async (rpc, messages, setup, socket) => {
        assert.equal(setup, 'session/new');
        if (name === 'pi-acp') {
          await rpc('session/prompt', prompt, 202);
          const updates = await awaitAnswer(messages);
          assert.ok(updates.every(update => !update.subagent && !update.sessionUpdate.startsWith('subagent_')));
          return;
        }
        const permissions = observePermissions(socket);
        try {
          await rpc('session/prompt', prompt, 202);
          const events = checkTree(await awaitAnswer(messages), 'running');
          assert.equal(events[0].update.capabilities, null);
          await waitFor(() => permissions.snapshot()?.some(({ params }) => params.sessionId === 'approval-child'));
          await rpc('_session/subagent/cancel', { childSessionId: 'approval-child' }, 400);
          await rpc('session/cancel', {});
          await waitFor(() => fs.existsSync(path.join(workspace, 'permission-cancelled')));
          await waitFor(() => !permissions.snapshot()?.length);
        } finally {
          permissions.close();
        }
      });
      if (name === 'pi-acp') continue;
      const checkLoad = async (_, messages, setup) => {
        assert.equal(setup, 'session/load');
        const events = checkTree(await awaitAnswer(messages), undefined);
        assert.equal(events[0].update.state, null);
        assert.equal(events[1].update.state, null);
      };
      const skipReplay = path.join(workspace, 'skip-adapter-replay');
      fs.writeFileSync(skipReplay, '');
      await runAdapter(binary, workspace, name, checkLoad);
      fs.unlinkSync(skipReplay);
      fs.unlinkSync(path.join(workspace, 'history'));
      await runAdapter(binary, workspace, name, checkLoad);
    }
    console.log('AIR native subagent ownership, routing, cancellation and replay passed');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

function reconnect(socketPath, after, predicate) {
  return new Promise((resolve, reject) => {
    const req = http.get({
      socketPath, path: '/sse', headers: { 'Last-Event-ID': after },
      signal: AbortSignal.timeout(5000),
    }, response => {
      let buffer = '';
      response.setEncoding('utf8');
      response.on('data', chunk => {
        buffer += chunk;
        let boundary;
        while ((boundary = buffer.indexOf('\n\n')) !== -1) {
          const frame = buffer.slice(0, boundary);
          buffer = buffer.slice(boundary + 2);
          const data = frame.split('\n').find(line => line.startsWith('data: '));
          if (data && predicate(JSON.parse(data.slice(6)))) {
            resolve();
            req.destroy();
            return;
          }
        }
      });
      response.on('error', reject);
    });
    req.on('error', reject);
  });
}

async function backgroundMain() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'air-background-'));
  const binary = process.argv[2];
  const mark = name => fs.writeFileSync(path.join(dir, name), '');
  const status = async socket => (await request(socket, '/status')).status;
  mark('background-mode');
  try {
    await runAdapter(binary, dir, 'claude-agent-acp', async (rpc, messages, setup, socket) => {
      assert.equal(setup, 'session/new');
      await rpc('session/prompt', { prompt: [{ type: 'text', text: 'Delegate background work' }] }, 202);
      await waitFor(async () => (await messages()).some(message => message.result?.stopReason === 'end_turn'));
      assert.equal(await status(socket), 'running');
      const cursor = (await request(socket, '/messages')).lastEventId;
      mark('release-progress');
      await reconnect(socket, cursor, message => {
        const child = message.params?.update?.subagent;
        return child?.sessionId === 'nested' && child.update.content?.text === 'progress after prompt';
      });
      await waitFor(async () => transcriptUpdates(await messages()).some(update =>
        update.asyncTaskId === 'child' && update.state === 'completed'));
      assert.equal(await status(socket), 'running', 'nested work keeps the session busy');
      await rpc('_session/subagent/cancel', { childSessionId: 'nested' }, 400);
      await rpc('session/cancel', {});
      assert.equal(await status(socket), 'running', 'root cancel waits for the native outcome');
      mark('release-cancel');
      await waitFor(async () => await status(socket) === 'stable');
    });
    await runAdapter(binary, dir, 'claude-agent-acp', async (_, messages, setup, socket) => {
      assert.equal(setup, 'session/load');
      const events = await waitFor(async () => {
        const children = transcriptUpdates(await messages()).flatMap(update => update.subagent ?? []);
        return children.some(event => event.update.content?.text === 'replayed partial output') && children;
      });
      assert.equal(await status(socket), 'stable');
      assert.equal(events.find(event => event.update.sessionId === 'historical').update.state, null);
      assert.equal(events.find(event => event.update.sessionId === 'child').update.state, null);
      assert.ok(events.some(event => event.update.sessionId === 'child' && event.update.state?.stopReason === 'end_turn'));
      assert.ok(events.some(event => event.update.sessionId === 'nested' && event.update.state?.stopReason === 'cancelled'));
    });
    console.log('Claude background subagent activity, cancellation and reconnect passed');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}
