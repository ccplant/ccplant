const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { spawn, execFileSync } = require('node:child_process');
const { setTimeout: delay } = require('node:timers/promises');

function adapter() {
  const assert = require('node:assert/strict');
  const fs = require('node:fs');
  const lines = require('node:readline').createInterface({ input: process.stdin });
  const mode = process.env.FIXTURE_REWIND_MODE;
  const supported = mode === 'verified';
  const capability = 'ccplantWorkspaceRewindV1';
  const checkpointId = index => `checkpoint:${index}`;
  const send = fields => console.log(JSON.stringify({ jsonrpc: '2.0', ...fields }));
  const update = (sessionUpdate, fields, sessionId = 'fixture') =>
    send({ method: 'session/update', params: { sessionId, update: { sessionUpdate, ...fields } } });
  const text = content => ({ content: { type: 'text', text: content } });
  const cursor = (index, position = 'after', sessionId, rewind = true) => update('cursor_update', {
    cursorId: `before:${index}`, capabilities: { fork: {}, ...(rewind ? { rewind: {}, ...(supported ? { [capability]: { checkpointId: checkpointId(index) } } : {}) } : {}) },
    anchor: { position, type: position === 'before' ? 'user_message' : 'agent_message', messageId: `msg-${index - 1}` },
  }, sessionId);
  // A single generation pointer publishes the fixture workspace and provider
  // history together. Adapter-private checkpoint data lives outside that tree.
  const workspace = 'current/workspace';
  const git = (...args) => require('node:child_process').execFileSync('git',
    ['--git-dir=workspace.git', `--work-tree=${workspace}`, ...args], { encoding: 'utf8' });
  function commit(history, files) {
    const generation = fs.mkdtempSync('generation-');
    fs.mkdirSync(`${generation}/workspace`);
    for (const [name, bytes] of Object.entries(files)) fs.writeFileSync(`${generation}/workspace/${name}`, bytes);
    fs.writeFileSync(`${generation}/provider.json`, JSON.stringify(history));
    fs.symlinkSync(generation, `${generation}.next`);
    fs.renameSync(`${generation}.next`, 'current');
  }
  function snapshot() {
    return Object.fromEntries(fs.readdirSync(workspace).sort().map(name => [name, fs.readFileSync(`${workspace}/${name}`, 'utf8')]));
  }
  if (!fs.existsSync('current')) {
    commit([], { 'tracked.txt': 'baseline', 'user.txt': 'preexisting user file' });
    git('init', '--quiet');
    git('add', 'tracked.txt');
    git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.test', '-c', 'commit.gpgsign=false',
      'commit', '--quiet', '-m', 'Workspace baseline');
  }
  let history = JSON.parse(fs.readFileSync('current/provider.json'));
  const checkpointFile = index => `checkpoint-${index}.json`;
  const head = () => JSON.parse(fs.readFileSync('expected.json'));
  const readCheckpoint = index => JSON.parse(fs.readFileSync(checkpointFile(index)));
  let background = false;
  let childWork = false;

  lines.on('line', line => {
    const { id, method, params } = JSON.parse(line);
    if (method === 'initialize') {
      assert.equal(params.clientCapabilities._meta?.jetbrains.air.capabilities.includes(capability) ?? false, mode !== 'pi');
      const capabilities = ['agentFileChangeReport', 'nativeSubagentSessions'];
      if (mode === 'legacy') capabilities.push('sessionRewind');
      if (supported) capabilities.push(capability);
      send({ id, result: { protocolVersion: 1, agentCapabilities: { loadSession: true },
        _meta: { jetbrains: { air: { version: 1, capabilities } } } } });
      return;
    }
    if (method === 'session/load') {
      history.forEach((prompt, index) => {
        update('user_message_chunk', text(prompt));
        if (index > 0) cursor(index, 'before', undefined, mode !== 'pi');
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
      const index = history.length;
      const unchanged = index === 0 || (head().verified &&
        JSON.stringify(snapshot()) === JSON.stringify(head().files));
      if (supported && index > 0) fs.writeFileSync(checkpointFile(index), JSON.stringify(snapshot()));
      if (index) {
        cursor(999, 'after', 'foreign');
        cursor(index, 'after', undefined, mode !== 'pi');
      }
      history.push(prompt);

      if (prompt === 'keep this turn') {
        fs.writeFileSync(`${workspace}/kept.txt`, 'workspace contents from retained turn');
        const { requestId } = params._meta.jetbrains.air.agentFileChangeReportRequest;
        update('session_info_update', { _meta: { jetbrains: { air: {
          version: 1, agentFileChangeReport: {
            version: 1, requestId, status: 'reported', paths: [require('node:path').resolve(workspace, 'kept.txt')], declaredComplete: true,
          },
        } } } });
        update('subagent_update', { sessionId: 'retained-child', title: 'retained child', state: { state: 'idle' } });
      }
      if (prompt === 'discard this turn') {
        fs.writeFileSync(`${workspace}/work.txt`, 'workspace contents from discarded turn');
        fs.writeFileSync(`${workspace}/tracked.txt`, 'later tracked edit');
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
      commit(history, snapshot());
      fs.writeFileSync('expected.json', JSON.stringify({ verified: unchanged, files: snapshot() }));
      update('agent_message_chunk', text(`answer: ${prompt}`));
      send({ id, result: { stopReason: 'end_turn' } });
      return;
    }
    assert.equal(method, '_ccplant/workspace_rewind');
    assert.equal(supported, true);
    assert.equal(background, false, 'the bridge must refuse tracked background work before forwarding');
    assert.equal(childWork, false, 'the bridge must refuse owned child work before forwarding');
    const index = Number(params.cursorId.slice('before:'.length));
    assert.ok(index > 0 && index < history.length);
    assert.equal(params.checkpointId, checkpointId(index));
    if (fs.existsSync('ambiguous')) {
      send({ id, result: { rewound: true } });
      return;
    }
    if (!fs.existsSync(checkpointFile(index))) {
      send({ id, result: { rewound: false, reason: 'workspaceUnverifiable' } });
      return;
    }
    if (!head().verified || git('diff', '--cached', '--name-only') || JSON.stringify(snapshot()) !== JSON.stringify(head().files)) {
      send({ id, result: { rewound: false, reason: 'workspaceConflict' } });
      return;
    }
    if (fs.existsSync('persist-failure')) {
      send({ id, result: { rewound: false, reason: 'persistFailed' } });
      return;
    }
    const nextHistory = history.slice(0, index);
    const checkpoint = readCheckpoint(index);
    commit(nextHistory, checkpoint);
    history = nextHistory;
    fs.writeFileSync('expected.json', JSON.stringify({ verified: true, files: checkpoint }));
    send({ id, result: { rewound: true, restoredCheckpointId: checkpointId(index) } });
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

async function run(binary, dir, name, check, mode = 'verified') {
  fs.mkdirSync(dir, { recursive: true });
  const socket = path.join(dir, 'acp.sock');
  const command = path.join(dir, name);
  fs.writeFileSync(command, `#!${process.execPath}\n(${adapter})();\n`, { mode: 0o700 });
  const processHandle = spawn(binary, ['acp-server', '--socket', socket, '--cwd', dir,
    '--history-file', path.join(dir, 'history'), '--', command], {
    cwd: dir, env: { ...process.env, FIXTURE_REWIND_MODE: mode },
  });
  const closed = new Promise(resolve => processHandle.once('close', resolve));
  processHandle.stdout.resume();
  let logs = '';
  processHandle.stderr.on('data', chunk => { logs += chunk; });
  processHandle.on('error', error => { logs += error.message; });
  try {
    if (!check) {
      assert.notEqual(await closed, 0);
      assert.match(logs, /rewind with an unknown outcome/);
      return;
    }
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
        assert.deepEqual((await get('/messages')).messages.find(event => event.params?.update?.fileChanges)
          ?.params.update.fileChanges.paths, ['current/workspace/kept.txt']);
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
        const workspace = path.join(dir, 'current/workspace');
        const userFile = path.join(workspace, 'outside-edit.txt');
        fs.writeFileSync(userFile, 'concurrent user edit');
        assert.deepEqual((await rewind('before:1')).result, { rewound: false, reason: 'workspaceConflict' });
        assert.equal(fs.readFileSync(userFile, 'utf8'), 'concurrent user edit');
        fs.unlinkSync(userFile);
        const git = (...args) => execFileSync('git', [
          `--git-dir=${path.join(dir, 'workspace.git')}`, `--work-tree=${workspace}`, ...args,
        ], { cwd: workspace, encoding: 'utf8' });
        assert.equal(git('ls-files', 'tracked.txt').trim(), 'tracked.txt');
        assert.equal(git('ls-files', '--others', 'work.txt').trim(), 'work.txt');
        git('add', 'tracked.txt');
        assert.deepEqual((await rewind('before:1')).result, { rewound: false, reason: 'workspaceConflict' });
        assert.equal(git('show', ':tracked.txt'), 'later tracked edit');
        git('restore', '--staged', 'tracked.txt');
        const checkpoint = path.join(dir, 'checkpoint-1.json');
        const checkpointData = fs.readFileSync(checkpoint);
        fs.unlinkSync(checkpoint);
        assert.deepEqual((await rewind('before:1')).result, { rewound: false, reason: 'workspaceUnverifiable' });
        fs.writeFileSync(checkpoint, checkpointData);
        const failure = path.join(dir, 'persist-failure');
        fs.writeFileSync(failure, '');
        assert.deepEqual((await rewind('before:1')).result, { rewound: false, reason: 'persistFailed' });
        fs.unlinkSync(failure);
        assert.equal((await get('/messages')).userPromptCount, 7);
        assert.equal(fs.readFileSync(path.join(workspace, 'tracked.txt'), 'utf8'), 'later tracked edit');
        assert.ok(fs.existsSync(path.join(workspace, 'work.txt')));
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
        assert.equal(fs.readFileSync(path.join(dir, 'current/workspace/kept.txt'), 'utf8'), 'workspace contents from retained turn');
        assert.equal(fs.existsSync(path.join(dir, 'current/workspace/work.txt')), false);
        assert.equal(fs.readFileSync(path.join(dir, 'current/workspace/tracked.txt'), 'utf8'), 'baseline');
        assert.equal(fs.readFileSync(path.join(dir, 'current/workspace/user.txt'), 'utf8'), 'preexisting user file');
      });
      await run(binary, dir, name, async ({ get, prompt }) => {
        const restored = await get('/messages');
        assert.equal(restored.lastSuccessfulRewindCursorId, 'before:1');
        assert.deepEqual(restored.lastRewind, { cursorId: 'before:1', result: { rewound: true } });
        assert.deepEqual(restored.userPrompts.map(point => point.preview), ['keep this turn']);
        assert.deepEqual(JSON.parse(fs.readFileSync(path.join(dir, 'current/provider.json'))), ['keep this turn']);
        await prompt('new branch');
        const afterPrompt = await get('/messages');
        assert.equal(afterPrompt.userPromptCount, 2);
        assert.match(JSON.stringify(afterPrompt.messages), /retained child/);
        assert.doesNotMatch(JSON.stringify(restored.messages), /fileChanges|discarded child/);
      });
    }
    for (const [name, mode] of [['codex-acp', 'legacy'], ['claude-agent-acp', 'legacy'], ['pi-acp', 'pi']]) {
      await run(binary, path.join(root, `unsupported-${name}`), name, async ({ get, prompt, rewind }) => {
        assert.equal((await get('/session')).supportsRewind, undefined);
        await prompt('first');
        await prompt('second');
        assert.ok((await get('/messages')).userPrompts.every(point => !point.rewindCursorId));
        assert.ok((await rewind('before:1')).error);
        assert.equal((await get('/messages')).userPromptCount, 2);
      }, mode);
    }
    const reopened = path.join(root, 'reopened');
    await run(binary, reopened, 'codex-acp', async ({ prompt }) => {
      await prompt('first');
      await prompt('second');
    });
    await run(binary, reopened, 'codex-acp', async ({ get, rewind }) => {
      assert.equal((await get('/messages')).userPrompts[1].rewindCursorId, 'before:1');
      assert.deepEqual((await rewind('before:1')).result, { rewound: true });
      assert.equal((await get('/messages')).userPromptCount, 1);
    });
    const uncertain = path.join(root, 'uncertain');
    await run(binary, uncertain, 'codex-acp', async ({ get, prompt, rewind }) => {
      await prompt('first');
      await prompt('second');
      fs.writeFileSync(path.join(uncertain, 'ambiguous'), '');
      assert.match((await rewind('before:1')).error.message, /did not verify workspace rewind checkpoint/);
      assert.equal((await get('/messages')).userPromptCount, 2);
      assert.match((await rewind('before:1')).error.message, /unknown/);
    });
    await run(binary, uncertain, 'codex-acp', null);
    console.log('AIR rewind negotiation, lifecycle refusals, workspace, transcript and restart verified');
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
