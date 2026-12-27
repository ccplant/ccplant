const assert = require('node:assert/strict');
const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

const agentSource = `
const fs = require('node:fs');
const { setTimeout: delay } = require('node:timers/promises');
const pi = process.argv[1].endsWith('/pi-acp');
const lines = require('node:readline').createInterface({ input: process.stdin });
lines.once('close', () => process.exit());
const frame = (message) => JSON.stringify({ jsonrpc: '2.0', ...message }) + '\\n';
const update = (sessionUpdate, fields) => frame({
  method: 'session/update',
  params: { sessionId: 'fixture', update: { sessionUpdate, ...fields } },
});

lines.on('line', async (line) => {
  const { method, id, params } = JSON.parse(line);
  switch (method) {
    case 'initialize':
      const air = params.clientCapabilities?._meta?.jetbrains?.air?.capabilities ?? [];
      if (air.includes('asyncTasks') === pi) throw new Error('Incorrect AIR asyncTasks capability');
      if (!pi && !params.clientCapabilities?.session?.cursors) throw new Error('Missing cursor capability');
      process.stdout.write(frame({ id, result: { protocolVersion: 1, agentCapabilities: { loadSession: true } } }));
      break;
    case 'session/load':
      process.stdout.write(update('cursor_update', { cursorId: 'cursor-owned', capabilities: { fork: {} } }));
      process.stdout.write(update('async_task_spawned', { asyncTaskId: 'child', name: 'Background test', state: 'queued' }));
      process.stdout.write(update('async_task_spawned', { asyncTaskId: 'replay-only', state: 'running', canStop: true }));
      process.stdout.write(frame({ id, result: {} }));
      break;
    case '_session/async_task/stop':
      if (params.asyncTaskId === 'native-stop') {
        process.stdout.write(update('async_task_state_update', {
          asyncTaskId: 'native-stop', state: 'cancelled', summary: 'Cancelled by adapter',
        }) + frame({ id, result: { stopped: true } }));
        break;
      }
      if (params.asyncTaskId !== 'stoppable') throw new Error('Stopped the wrong task');
      if (!fs.existsSync('stop-approved')) {
        fs.writeFileSync('stop-approved', '');
        process.stdout.write(frame({ id, result: { stopped: false } }));
        break;
      }
      process.stdout.write(frame({ id, result: { stopped: true } }));
      break;
    case 'session/new':
      process.stdout.write(frame({ id, result: { sessionId: 'fixture' } }));
      break;
    case 'session/prompt': {
      if (pi) {
        process.stdout.write(update('async_task_spawned', { asyncTaskId: 'pi-task', state: 'running', canStop: true }));
        process.stdout.write(frame({ id, result: { stopReason: 'end_turn' } }));
        break;
      }
      process.stdout.write(update('async_task_spawned', { asyncTaskId: 'child', name: 'Background test', state: 'queued' }));
      process.stdout.write(update('async_task_spawned', { asyncTaskId: 'last', state: 'queued' }));
      process.stdout.write(update('async_task_spawned', { asyncTaskId: 'stoppable', canStop: true }));
      process.stdout.write(update('async_task_spawned', { asyncTaskId: 'native-stop', canStop: true }));
      while (!fs.existsSync('release-burst')) await delay(10);
      let burst = '';
      for (let i = 0; i < 256; i++) {
        burst += update('tool_call', { toolCallId: 'call-' + i, title: 'fixture', status: 'pending' });
      }
      burst += update('async_task_state_update', { asyncTaskId: 'child', state: 'running' });
      burst += update('async_task_progress', { asyncTaskId: 'child', summary: 'Checked 256 records', usage: { toolUses: 256 } });
      burst += update('async_task_state_update', { asyncTaskId: 'child', state: 'completed' });
      burst += update('cursor_update', { cursorId: 'cursor-owned', capabilities: { fork: {} } });
      burst += update('cursor_update', { cursorId: 'cursor-foreign' }).replace('"sessionId":"fixture"', '"sessionId":"foreign"');
      burst += frame({ id, result: { stopReason: 'end_turn' } });
      // A separate RPC handled by the client reader acknowledges that the
      // preceding notifications crossed the stdio connection.
      burst += frame({ id: 500, method: 'fs/read_text_file', params: {
        sessionId: 'fixture', path: process.cwd() + '/release-burst',
      } });
      process.stdout.write(burst);
      while (!fs.existsSync('release-last')) await delay(10);
      process.stdout.write(update('async_task_state_update', { asyncTaskId: 'last', state: 'failed', error: { message: 'Fixture failure' } }));
      break;
    }
    default:
      if (id === 500) fs.writeFileSync('burst-read', '');
  }
});
`;

async function waitFor(check, description) {
  const deadline = Date.now() + 8000;
  while (Date.now() < deadline) {
    if (await check()) return;
    await delay(20);
  }
  throw new Error('Timed out waiting for ' + description);
}

async function run(adapter) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ccplant-acp-status-'));
  const socketPath = path.join(dir, 'acp.sock');
  const history = path.join(dir, 'history');
  const agent = path.join(dir, adapter);
  fs.writeFileSync(agent, '#!/usr/bin/env node\n' + agentSource, { mode: 0o700 });
  const start = () => spawn(process.argv[2], [
    'acp-server', '--socket', socketPath, '--cwd', dir, '--history-file', history,
    '--', agent,
  ], { cwd: dir, env: { ...process.env, AGENTAPI_AGENT_TYPE: adapter === 'claude-agent-acp' ? 'claude-acp' : adapter } });
  let server = start();
  let logs = '';
  const captureLogs = () => {
    server.on('error', (error) => { logs += error.message; });
    server.stderr.on('data', (chunk) => { logs += chunk; });
    server.stdout.resume();
    return new Promise((resolve) => server.once('close', resolve));
  };
  let stopped = captureLogs();

  const api = (route, body, status = body ? 202 : 200) => new Promise((resolve, reject) => {
    const req = http.request({
      socketPath, path: route, method: body ? 'POST' : 'GET',
      headers: { 'Content-Type': 'application/json' },
    }, (response) => {
      let data = '';
      response.setEncoding('utf8');
      response.on('data', (chunk) => { data += chunk; });
      response.on('end', () => {
        try {
          assert.equal(response.statusCode, status, data);
          resolve(JSON.parse(data));
        } catch (error) {
          reject(error);
        }
      });
    });
    req.on('error', reject);
    req.end(body && JSON.stringify(body));
  });

  let reader;
  try {
    await waitFor(() => fs.existsSync(socketPath), 'ACP socket');
    await api('/rpc', {
      jsonrpc: '2.0', id: 1, method: 'session/prompt',
      params: { sessionId: 'fixture', prompt: [{ type: 'text', text: 'start fixture' }] },
    });
    if (adapter === 'pi-acp') {
      await waitFor(() => logs.includes('stopReason=end_turn'), 'Pi prompt completion');
      await waitFor(async () => (await api('/status')).status === 'stable', 'Pi idle status');
      assert.ok(!(await api('/messages')).messages.some(message => message.params?.update?.asyncTaskId));
      return;
    }
    await waitFor(() => fs.existsSync(history) &&
      fs.readFileSync(history, 'utf8').includes('native-stop'), 'task registration');
    const stopParams = { sessionId: 'fixture', asyncTaskId: 'stoppable' };
    await api('/rpc', { jsonrpc: '2.0', id: 2, method: '_session/async_task/stop', params: { ...stopParams, sessionId: 'foreign' } }, 400);
    await api('/rpc', { jsonrpc: '2.0', id: 3, method: '_session/async_task/stop', params: stopParams }, 502);
    await api('/rpc', { jsonrpc: '2.0', id: 4, method: '_session/async_task/stop', params: stopParams }, 200);
    await waitFor(() => fs.readFileSync(history, 'utf8').includes('cancelled'), 'targeted task cancellation');
    await api('/rpc', { jsonrpc: '2.0', id: 5, method: '_session/async_task/stop', params: stopParams }, 400);
    await api('/rpc', { jsonrpc: '2.0', id: 6, method: '_session/async_task/stop', params: { ...stopParams, asyncTaskId: 'child' } }, 400);
    await api('/rpc', { jsonrpc: '2.0', id: 8, method: '_session/async_task/stop', params: { ...stopParams, asyncTaskId: 'native-stop' } }, 200);
    assert.equal((await api('/status')).status, 'running');

    // Stall transcript persistence while the independent stdio reader accepts
    // the burst. Restore the history file before opening the FIFO for reading.
    fs.renameSync(history, history + '.saved');
    execFileSync('mkfifo', [history]);
    fs.writeFileSync(path.join(dir, 'release-burst'), '');
    await waitFor(() => fs.existsSync(path.join(dir, 'burst-read')), 'ACP reader acknowledgment');
    fs.renameSync(history, history + '.fifo');
    fs.renameSync(history + '.saved', history);
    reader = fs.openSync(history + '.fifo', fs.constants.O_RDONLY | fs.constants.O_NONBLOCK);

    await waitFor(() => logs.includes('stopReason=end_turn'), 'prompt completion');
    assert.equal((await api('/status')).status, 'running', 'queued task keeps session running after turn ends');
    fs.writeFileSync(path.join(dir, 'release-last'), '');
    await waitFor(async () => (await api('/status')).status === 'stable', 'idle status after the last task fails');
    const checkHistory = async (restarted = false) => {
      const { messages } = await api('/messages');
      const updates = messages.flatMap((message) => message.params?.update ?? []);
      const states = (id) => updates.filter(update => update.asyncTaskId === id).flatMap(update => update.state ?? []);
      assert.deepEqual(states('child'), ['queued', 'running', 'completed']);
      assert.deepEqual(states('stoppable'), ['cancelled']);
      assert.deepEqual(states('native-stop'), ['cancelled']);
      assert.equal(updates.find(update => update.asyncTaskId === 'native-stop' && update.state === 'cancelled')?.summary, 'Cancelled by adapter');
      assert.deepEqual(states('last'), ['queued', 'failed']);
      assert.equal(updates.find(update => update.asyncTaskId === 'last' && update.state === 'failed')?.error.message, 'Fixture failure');
      const replayOnly = messages.filter(message => message.params?.update?.asyncTaskId === 'replay-only');
      assert.deepEqual(replayOnly.map(message => message.params.replayed), restarted ? [true] : []);
      if (restarted) {
        assert.ok(messages.filter(message => message.params?.update?.asyncTaskId).every(message => message.params.replayed));
      }
      assert.equal(updates.find((update) => update.sessionUpdate === 'async_task_progress')?.usage.toolUses, 256);
      assert.deepEqual(updates.filter((update) => update.sessionUpdate === 'cursor_update').map((update) => update.cursorId), ['cursor-owned']);
    };
    await checkHistory();
    server.kill('SIGTERM');
    await stopped;
    fs.rmSync(socketPath, { force: true });
    server = start();
    stopped = captureLogs();
    await waitFor(() => fs.existsSync(socketPath), 'restarted ACP socket');
    assert.equal((await api('/status')).status, 'stable');
    await waitFor(() => fs.readFileSync(history, 'utf8').includes('replay-only'), 'load replay');
    await checkHistory(true);
    await api('/rpc', { jsonrpc: '2.0', id: 7, method: '_session/async_task/stop', params: { ...stopParams, asyncTaskId: 'replay-only' } }, 400);
    console.log(adapter + ' preserved async task lifecycle and the owned cursor across restart');
  } catch (error) {
    throw new Error(error.message + '\n' + logs.slice(-4000));
  } finally {
    if (reader !== undefined) fs.closeSync(reader);
    server.kill('SIGKILL');
    await stopped;
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

(async () => {
  for (const adapter of ['claude-agent-acp', 'codex-acp', 'pi-acp']) {
    await run(adapter);
  }
})().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
