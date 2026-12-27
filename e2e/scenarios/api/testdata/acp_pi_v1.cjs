const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { spawn } = require('node:child_process');

const binary = process.argv[2];
const marker = 'pi-v1-tool-result';
const answer = 'Pi v1 turn complete';

function request(socketPath, route, body, status = 200) {
  return new Promise((resolve, reject) => {
    const req = http.request({
      socketPath, path: route, method: body ? 'POST' : 'GET',
      headers: body ? { 'content-type': 'application/json' } : {},
    }, res => {
      let data = '';
      res.setEncoding('utf8');
      res.on('data', chunk => { data += chunk; });
      res.on('error', reject);
      res.on('end', () => {
        try {
          assert.equal(res.statusCode, status, data);
          const parsed = JSON.parse(data);
          assert.equal(parsed.error, undefined, data);
          resolve(parsed);
        } catch (error) {
          reject(error);
        }
      });
    });
    req.on('error', reject);
    req.setTimeout(25000, () => req.destroy(new Error(route + ' timed out')));
    req.end(body && JSON.stringify(body));
  });
}

async function waitFor(check, timeout = 30000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    const value = await check();
    if (value) return value;
    await new Promise(resolve => setTimeout(resolve, 50));
  }
  throw new Error('Pi readiness or transcript timed out');
}

async function runPi(cwd, env, flags, check) {
  const socket = path.join(cwd, 'acp.sock');
  const server = spawn(binary, [
    'acp-server', '--socket', socket, '--cwd', cwd, '--auto-approve',
    '--raw-json-log', ...flags, '--', 'pi-acp',
  ], { cwd, env, stdio: ['ignore', 'ignore', 'pipe'] });
  let logs = '';
  let exit;
  let adapterPid;
  const closed = new Promise(resolve => server.once('close', (code, signal) => {
    exit = { code, signal };
    resolve();
  }));
  server.stderr.on('data', chunk => { logs += chunk; });
  server.on('error', error => { logs += error.message; });
  try {
    await waitFor(() => {
      assert.equal(exit, undefined, 'Pi server exited before readiness');
      return fs.existsSync(socket);
    }, 45000);
    const session = await request(socket, '/session');
    assert.equal(session.negotiatedCapabilities.protocolVersion, 1);
    assert.equal(session.negotiatedCapabilities.agentInfo.name, 'pi-acp');
    assert.equal(session.negotiatedCapabilities.agentInfo.version, '0.0.36');
    const pid = logs.match(/agent started \(pid=(\d+)\)/);
    assert.ok(pid, 'missing Pi adapter PID');
    adapterPid = Number(pid[1]);
    const sent = logs.split('\n').flatMap(line => {
      const prefix = '[acp-raw-json] --> ';
      const index = line.indexOf(prefix);
      return index < 0 ? [] : [JSON.parse(line.slice(index + prefix.length))];
    });
    assert.deepEqual(sent.filter(message => message.method === 'initialize').map(message => message.params), [{
      protocolVersion: 1,
      clientCapabilities: { fs: { readTextFile: true, writeTextFile: true }, terminal: false },
    }]);
    const setup = sent.filter(message => ['session/new', 'session/load'].includes(message.method));
    await check(socket, session, adapterPid, setup);
  } catch (error) {
    throw new Error(error.message + '\n' + logs, { cause: error });
  } finally {
    server.kill('SIGTERM');
    const kill = setTimeout(() => server.kill('SIGKILL'), 10000);
    await closed;
    clearTimeout(kill);
  }
  assert.deepEqual(exit, { code: 0, signal: null });
  const exits = fs.existsSync(env.PI_TEST_EXIT_LOG) ? fs.readFileSync(env.PI_TEST_EXIT_LOG, 'utf8') : '';
  assert.ok(exits.split('\n').includes(String(adapterPid)), 'Pi adapter did not run its shutdown handlers');
}

function modelServer() {
  return http.createServer(async (req, res) => {
    try {
      assert.equal(req.url, '/v1/chat/completions');
      let raw = '';
      for await (const chunk of req) raw += chunk;
      const { messages, model, tools } = JSON.parse(raw);
      assert.equal(model, 'fixture-model');
      const tool = messages.find(message => message.role === 'tool');
      let delta;
      if (tool) {
        assert.ok(JSON.stringify(tool.content).includes(marker), JSON.stringify(tool));
        delta = { content: answer };
      } else {
        assert.ok(tools.some(item => item.function.name === 'read'), 'Pi read tool unavailable');
        delta = { tool_calls: [{
          index: 0, id: 'fixture-read', type: 'function',
          function: { name: 'read', arguments: JSON.stringify({ path: 'marker.txt' }) },
        }] };
      }
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      res.end('data: ' + JSON.stringify({
        id: 'fixture', object: 'chat.completion.chunk', model,
        choices: [{ index: 0, delta: { role: 'assistant', ...delta }, finish_reason: tool ? 'stop' : 'tool_calls' }],
      }) + '\n\ndata: [DONE]\n\n');
    } catch (error) {
      res.writeHead(500);
      res.end(error.message);
    }
  });
}

async function main() {
  const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'acp-pi-'));
  const model = modelServer();
  try {
    await new Promise((resolve, reject) => {
      model.once('error', reject);
      model.listen(0, '127.0.0.1', resolve);
    });
    const home = path.join(cwd, 'home');
    const piConfig = path.join(home, '.pi', 'agent');
    fs.mkdirSync(piConfig, { recursive: true });
    fs.writeFileSync(path.join(cwd, 'marker.txt'), marker);
    fs.writeFileSync(path.join(piConfig, 'models.json'), JSON.stringify({
      providers: { fixture: {
        baseUrl: `http://127.0.0.1:${model.address().port}/v1`,
        api: 'openai-completions', apiKey: 'local-fixture',
        models: [{ id: 'fixture-model', reasoning: true }],
      } },
    }));
    fs.writeFileSync(path.join(piConfig, 'settings.json'), JSON.stringify({
      defaultProvider: 'fixture', defaultModel: 'fixture-model', defaultThinkingLevel: 'off',
    }));
    // Observe process exit without replacing either production executable.
    const exitObserver = path.join(cwd, 'observe-exit.cjs');
    fs.writeFileSync(exitObserver, `
process.on('exit', () => {
  require('node:fs').appendFileSync(process.env.PI_TEST_EXIT_LOG, process.pid + '\\n');
});
`);
    const env = {
      NODE_OPTIONS: '--require=' + JSON.stringify(exitObserver),
      PI_TEST_EXIT_LOG: path.join(cwd, 'exits'),
      PATH: process.env.PATH, HOME: home, PI_CODING_AGENT_DIR: piConfig,
      PI_ACP_PI_COMMAND: 'pi', PI_OFFLINE: '1',
    };
    let sessionId;
    let firstPid;
    // Use the production Pi launch flags for the new session.
    await runPi(cwd, env, [], async (socket, session, pid, setup) => {
      assert.deepEqual(setup.map(request => request.method), ['session/new']);
      sessionId = session.sessionId;
      firstPid = pid;
      assert.ok(sessionId);
      assert.equal(session.model, 'fixture/fixture-model');
      assert.equal(session.configOptions.find(option => option.id === 'thought_level').currentValue, 'off');
      const rpc = (id, method, params, status) => request(socket, '/rpc', {
        jsonrpc: '2.0', id, method, params: { ...params, sessionId },
      }, status);
      const config = await rpc(1, 'session/set_config_option', { configId: 'thought_level', value: 'low' });
      assert.equal(config.result.configOptions.find(option => option.id === 'thought_level').currentValue, 'low');
      await rpc(2, 'session/prompt', { prompt: [{ type: 'text', text: 'Read marker.txt' }] }, 202);
      await waitFor(async () => {
        const { messages } = await request(socket, '/messages');
        const updates = messages.map(message => message.params?.update);
        const call = updates.find(update => update?.sessionUpdate === 'tool_call');
        return call && updates.some(update => update?.toolCallId === call.toolCallId && update.status === 'completed') &&
          updates.some(update => update?.content?.text === answer);
      });
    });
    // Reopen with negotiation enabled and require adapter-backed restoration.
    await runPi(cwd, env, ['--negotiate-protocol', '--require-resume'], async (socket, session, pid, setup) => {
      assert.deepEqual(setup.map(request => request.method), ['session/load']);
      assert.equal(setup[0].params.sessionId, sessionId);
      assert.notEqual(pid, firstPid);
      assert.equal(session.sessionId, sessionId);
      assert.equal(session.configOptions.find(option => option.id === 'thought_level').currentValue, 'low');
      await waitFor(async () => {
        const { messages } = await request(socket, '/messages');
        return messages.some(message => message.params?.update?.content?.text === answer);
      });
    });
    const missingSession = '00000000-0000-4000-8000-000000000001';
    const sessionFile = path.join(cwd, '.acp-session-id');
    fs.writeFileSync(sessionFile, missingSession);
    await runPi(cwd, env, ['--negotiate-protocol'], (_socket, session, _pid, setup) => {
      assert.deepEqual(setup.map(request => request.method), ['session/load', 'session/new']);
      assert.equal(setup[0].params.sessionId, missingSession);
      assert.notEqual(session.sessionId, missingSession);
      assert.notEqual(session.sessionId, sessionId);
      assert.equal(fs.readFileSync(sessionFile, 'utf8'), session.sessionId);
    });
    console.log('Real pi-acp 0.0.36: direct ACP v1, config, prompt/tool call and session/load with stale-ID fallback passed');
  } finally {
    model.closeAllConnections();
    model.close();
    await fs.promises.rm(cwd, { recursive: true, force: true, maxRetries: 10 });
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
