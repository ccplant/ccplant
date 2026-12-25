const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { setTimeout: delay } = require('node:timers/promises');

function mockAdapter() {
  const assert = require('node:assert/strict');
  const lines = require('node:readline').createInterface({ input: process.stdin });
  const send = message => console.log(JSON.stringify({ jsonrpc: '2.0', ...message }));
  const update = (sessionUpdate, fields, sessionId = 'fixture') =>
    send({ method: 'session/update', params: { sessionId, update: { sessionUpdate, ...fields } } });
  const pi = path.basename(process.argv[1]) === 'pi-acp';
  const configOptions = currentValue => [{
    id: 'thinking', name: 'Thinking', type: 'select', currentValue,
    options: [{ value: 'off', name: 'Off' }, { value: 'low', name: 'Low' }],
  }];
  lines.on('line', line => {
    const { id, method, params } = JSON.parse(line);
    if (method === 'initialize') {
      const supported = process.env.FIXTURE_SUPPORTS_INSTRUCTIONS === '1';
      const caps = params.clientCapabilities._meta;
      assert.equal(params.protocolVersion, 1);
      assert.equal(caps?.jetbrains?.air?.capabilities?.includes('customInstructions') ?? false, !pi);
      assert.equal(caps?.terminal_output_delta ?? false, !pi);
      send({ id, result: {
        protocolVersion: 1,
        agentCapabilities: { loadSession: true },
        _meta: { jetbrains: { air: { version: 1, capabilities: supported ? ['customInstructions'] : [] } } },
      } });
    } else if (method === 'session/new' || method === 'session/load') {
      const text = params._meta?.jetbrains?.air?.customInstructions;
      const expects = process.env.FIXTURE_EXPECTS_INSTRUCTIONS === '1';
      assert.equal(text, expects ? fs.readFileSync('instructions', 'utf8') : undefined);
      if (method === 'session/load') assert.equal(params.sessionId, 'fixture');
      fs.writeFileSync('setup-method', method);
      // The response deliberately echoes the instructions to exercise private
      // logging. This field is not part of the session snapshot or transcript.
      send({ id, result: { sessionId: 'fixture', echo: text,
        ...(pi ? { configOptions: configOptions('off') } : {}) } });
    } else if (method === 'session/set_config_option' && pi) {
      assert.equal(params.sessionId, 'fixture');
      assert.equal(params.configId, 'thinking');
      assert.equal(params.value, 'low');
      send({ id, result: { configOptions: configOptions('low') } });
    } else if (method === 'session/prompt') {
      const idFields = { toolCallId: 'shell' };
      if (pi) {
        assert.deepEqual(params.prompt, [{ type: 'text', text: 'Pi fixture' }]);
        update('tool_call', { ...idFields, kind: 'execute', title: 'Pi shell tool', status: 'pending' });
        update('tool_call_update', { ...idFields, status: 'completed' });
        update('agent_message_chunk', { content: { type: 'text', text: 'Pi fixture complete' } });
        send({ id, result: { stopReason: 'end_turn' } });
        return;
      }
      const delta = (data, extra = {}, sessionId) =>
        update('tool_call_update', { ...idFields, _meta: {
          terminal_output_delta: { terminal_id: 'terminal', data, stream: 'stdout', ...extra },
        } }, sessionId);
      update('tool_call', { ...idFields, kind: 'execute', title: 'Print fixture', status: 'pending',
        rawInput: { command: 'printf fixture' }, _meta: { terminal_info: { terminal_id: 'terminal', cwd: '/work' } } });
      delta('first\x1b[');
      delta('31m+');
      delta('+'); // Two adjacent identical chunks are both output.
      delta('+');
      delta('bad-terminal', { terminal_id: 'different' });
      delta('foreign-session', {}, 'different-session');
      delta('\x1b]8;;https://example.test\x1b\\last\n');
      delta('x'.repeat(70 * 1024), { stream: 'stderr' });
      update('tool_call_update', { ...idFields, status: 'failed', _meta: {
        terminal_exit: { terminal_id: 'terminal', exit_code: 7, signal: null },
      } });
      send({ id, result: { stopReason: 'end_turn' } });
    }
  });
}

function request(socketPath, route, body) {
  return new Promise((resolve, reject) => {
    const req = http.request({
      socketPath, path: route, method: body ? 'POST' : 'GET',
      headers: { 'Content-Type': 'application/json' },
    }, response => {
      let data = '';
      response.setEncoding('utf8');
      response.on('data', chunk => { data += chunk; });
      response.on('end', () => {
        if (response.statusCode !== (body?.method === 'session/prompt' ? 202 : 200)) return reject(new Error(`HTTP ${response.statusCode}`));
        try { resolve(JSON.parse(data)); } catch (error) { reject(error); }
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
  throw new Error('Timeout waiting for ACP fixture');
}

async function runAdapter(binary, dir, name, supports, expects, check) {
  fs.mkdirSync(dir, { recursive: true });
  const socket = path.join(dir, 'acp.sock');
  const instructions = path.join(dir, 'instructions');
  const instructionText = 'fixture-private-instructions café';
  const adapter = path.join(dir, name);
  fs.writeFileSync(instructions, instructionText);
  fs.writeFileSync(adapter, `#!${process.execPath}\nconst fs = require('node:fs');\nconst path = require('node:path');\n(${mockAdapter})();\n`, { mode: 0o700 });
  const server = spawn(binary, [
    'acp-server', '--socket', socket, '--cwd', dir, '--raw-json-log',
    '--instructions-file', instructions, '--history-file', path.join(dir, 'history'),
    '--', adapter,
  ], {
    cwd: dir,
    env: { ...process.env, FIXTURE_SUPPORTS_INSTRUCTIONS: supports ? '1' : '0',
      FIXTURE_EXPECTS_INSTRUCTIONS: expects ? '1' : '0' },
  });
  let logs = '';
  server.stdout.resume();
  server.stderr.on('data', chunk => { logs += chunk; });
  server.on('error', error => { logs += error.message; });
  const closed = new Promise(resolve => server.once('close', resolve));
  try {
    await waitFor(() => fs.existsSync(socket) && fs.existsSync(path.join(dir, 'setup-method')));
    const session = await request(socket, '/session');
    assert.equal(session.sessionId, 'fixture');
    assert.ok(!JSON.stringify(session).includes(instructionText));
    await check(socket, fs.readFileSync(path.join(dir, 'setup-method'), 'utf8'));
  } catch (error) {
    throw new Error(`${name}: ${error.message}\n${logs.replaceAll(instructionText, '[redacted]').slice(-2000)}`, { cause: error });
  } finally {
    server.kill('SIGTERM');
    await closed;
    fs.rmSync(socket, { force: true });
    assert.ok(!logs.includes(instructionText), 'ACP debug logs disclosed the instructions');
  }
}

function openSSE(socket) {
  const updates = [];
  const req = http.get({ socketPath: socket, path: '/sse' });
  const connected = new Promise((resolve, reject) => {
    req.once('error', reject);
    req.once('response', response => {
      resolve();
      let buffer = '';
      response.setEncoding('utf8');
      response.on('data', chunk => {
        buffer += chunk;
        let boundary;
        while ((boundary = buffer.indexOf('\n\n')) !== -1) {
          const frame = buffer.slice(0, boundary);
          buffer = buffer.slice(boundary + 2);
          const data = frame.split('\n').find(line => line.startsWith('data: '));
          const update = data && JSON.parse(data.slice(6)).params?.update;
          if (update?.terminalOutput) updates.push(update.terminalOutput);
        }
      });
    });
  });
  return { updates, connected, close: () => req.destroy() };
}

async function main() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'air-'));
  const binary = process.argv[2];
  const codex = path.join(dir, 'codex');
  let completed;
  try {
    await runAdapter(binary, codex, 'codex-acp', true, true, async (socket, method) => {
      assert.equal(method, 'session/new');
      const sse = openSSE(socket);
      try {
        await sse.connected;
        await request(socket, '/rpc', {
          jsonrpc: '2.0', id: 1, method: 'session/prompt',
          params: { sessionId: 'fixture', prompt: [{ type: 'text', text: 'Print fixture' }] },
        });
        completed = await waitFor(() => sse.updates.find(update => update.exited));
        assert.equal(completed.command, 'printf fixture');
        assert.equal(completed.cwd, '/work');
        assert.equal(completed.exitCode, 7);
        assert.equal(completed.truncated, true);
        assert.equal(completed.output.length, 64 * 1024);
        assert.ok(completed.output.startsWith('first+++last\n'));
        assert.ok(!/[\x1b]/.test(completed.output));
        assert.ok(!completed.output.includes('bad-terminal'));
        assert.ok(!completed.output.includes('foreign-session'));
        assert.deepEqual(sse.updates.filter(update => update.data).map(update => update.stream),
          ['stdout', 'stdout', 'stdout', 'stdout', 'stdout', 'stderr']);
      } finally {
        sse.close();
      }
    });
    await runAdapter(binary, codex, 'codex-acp', true, true, async (socket, method) => {
      assert.equal(method, 'session/load');
      const history = await request(socket, '/messages');
      const restored = history.messages.map(message => message.params?.update?.terminalOutput).find(update => update?.exited);
      assert.deepEqual(restored, completed);
    });
    await runAdapter(binary, path.join(dir, 'claude'), 'claude-agent-acp', true, true, (_, method) => {
      assert.equal(method, 'session/new');
    });
    await runAdapter(binary, path.join(dir, 'unsupported'), 'codex-acp', false, false, () => {});
    const pi = path.join(dir, 'pi');
    await runAdapter(binary, pi, 'pi-acp', true, false, async (socket, method) => {
      assert.equal(method, 'session/new');
      const session = await request(socket, '/session');
      assert.equal(session.negotiatedCapabilities.protocolVersion, 1);
      assert.equal(session.configOptions[0].currentValue, 'off');
      const config = await request(socket, '/rpc', {
        jsonrpc: '2.0', id: 1, method: 'session/set_config_option',
        params: { sessionId: 'fixture', configId: 'thinking', value: 'low' },
      });
      assert.equal(config.result.configOptions[0].currentValue, 'low');
      await request(socket, '/rpc', {
        jsonrpc: '2.0', id: 2, method: 'session/prompt',
        params: { sessionId: 'fixture', prompt: [{ type: 'text', text: 'Pi fixture' }] },
      });
      await waitFor(async () => {
        const history = await request(socket, '/messages');
        const updates = history.messages.map(message => message.params?.update);
        return updates.some(update => update?.content?.text === 'Pi fixture complete') &&
          updates.some(update => update?.toolCallId === 'shell' && update.status === 'completed');
      });
    });
    await runAdapter(binary, pi, 'pi-acp', true, false, (_, method) => {
      assert.equal(method, 'session/load');
    });
    console.log('Custom instructions negotiation, private logs, terminal stream and persisted replay passed');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

if (process.argv[1] === '-') {
  main().catch(error => { console.error(error); process.exitCode = 1; });
}
