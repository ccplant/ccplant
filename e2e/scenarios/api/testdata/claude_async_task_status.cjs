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
const lines = require('node:readline').createInterface({ input: process.stdin });
lines.once('close', () => process.exit());
const frame = (message) => JSON.stringify({ jsonrpc: '2.0', ...message }) + '\\n';
const update = (sessionUpdate, fields) => frame({
  method: 'session/update',
  params: { sessionId: 'fixture', update: { sessionUpdate, ...fields } },
});

lines.on('line', async (line) => {
  const { method, id } = JSON.parse(line);
  switch (method) {
    case 'initialize':
      process.stdout.write(frame({ id, result: { protocolVersion: 1, agentCapabilities: {} } }));
      break;
    case 'session/new':
      process.stdout.write(frame({ id, result: { sessionId: 'fixture' } }));
      break;
    case 'session/prompt': {
      process.stdout.write(update('async_task_spawned', { asyncTaskId: 'child' }));
      while (!fs.existsSync('release-burst')) await delay(10);
      let burst = '';
      for (let i = 0; i < 256; i++) {
        burst += update('tool_call', { toolCallId: 'call-' + i, title: 'fixture', status: 'pending' });
      }
      burst += update('async_task_state_update', { asyncTaskId: 'child', state: 'completed' });
      burst += frame({ id, result: { stopReason: 'end_turn' } });
      // A separate RPC handled by the client reader acknowledges that the
      // preceding notifications crossed the stdio connection.
      burst += frame({ id: 500, method: 'fs/read_text_file', params: {
        sessionId: 'fixture', path: process.cwd() + '/release-burst',
      } });
      process.stdout.write(burst);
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

async function run() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ccplant-acp-status-'));
  const socketPath = path.join(dir, 'acp.sock');
  const history = path.join(dir, 'history');
  const agent = path.join(dir, 'agent.cjs');
  fs.writeFileSync(agent, agentSource);
  const server = spawn(process.argv[2], [
    'acp-server', '--socket', socketPath, '--cwd', dir, '--history-file', history,
    '--', process.execPath, agent,
  ], { cwd: dir, env: { ...process.env, AGENTAPI_AGENT_TYPE: 'claude-acp' } });
  let logs = '';
  server.on('error', (error) => { logs += error.message; });
  server.stderr.on('data', (chunk) => { logs += chunk; });
  server.stdout.resume();
  const stopped = new Promise((resolve) => server.once('close', resolve));

  const api = (route, body) => new Promise((resolve, reject) => {
    const req = http.request({
      socketPath, path: route, method: body ? 'POST' : 'GET',
      headers: { 'Content-Type': 'application/json' },
    }, (response) => {
      let data = '';
      response.setEncoding('utf8');
      response.on('data', (chunk) => { data += chunk; });
      response.on('end', () => {
        try {
          assert.equal(response.statusCode, body ? 202 : 200, data);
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
    await waitFor(() => fs.existsSync(history) &&
      fs.readFileSync(history, 'utf8').includes('async_task_spawned'), 'child registration');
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
    await waitFor(async () => (await api('/status')).status === 'stable', 'idle status');
    console.log('ACP returned stable after the terminal task update and end_turn');
  } catch (error) {
    throw new Error(error.message + '\n' + logs.slice(-4000));
  } finally {
    if (reader !== undefined) fs.closeSync(reader);
    server.kill('SIGKILL');
    await stopped;
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

run().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
