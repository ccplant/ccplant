import { expect, test, type Page } from '@playwright/test'

type FixtureEvent = ({ sessionUpdate: string } | { method: string }) & Record<string, unknown>

async function openChat(page: Page, origin: string, initial: FixtureEvent[], live: FixtureEvent[], protocolVersion = 1) {
  const sessionId = 'acp-session-events-fixture'
  const notification = (update: FixtureEvent) => ({
    jsonrpc: '2.0',
    ...('method' in update ? update : {
      method: 'session/update',
      ...(update.sessionUpdate.startsWith('background_')
        ? { params: { sessionId }, backgroundWork: [update] }
        : { params: { sessionId, update } }),
    }),
  })
  await page.context().addCookies([{ name: 'agentapi_token', value: sessionId, url: origin }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${sessionId}/session`, route => route.fulfill({
    json: { sessionId, status: 'running', negotiatedCapabilities: { protocolVersion } },
  }))

  let replay = false
  await page.route(`**/api/v1/${sessionId}/messages*`, route => {
    const messages = (replay ? [...initial, ...live] : initial).map(notification)
    return route.fulfill({ json: { messages, lastEventId: messages.length } })
  })

  let releaseEvents!: () => void
  const eventsReady = new Promise<void>(resolve => { releaseEvents = resolve })
  let opened = false
  await page.route(`**/api/v1/${sessionId}/sse*`, async route => {
    if (!opened) {
      opened = true
      await route.fulfill({ contentType: 'text/event-stream', body: ': connected\n\n' })
      return
    }
    await eventsReady
    const body = replay ? '' : live.map((update, index) =>
      `id: ${initial.length + index + 1}\ndata: ${JSON.stringify(notification(update))}\n\n`,
    ).join('')
    await route.fulfill({ contentType: 'text/event-stream', body })
  })

  await page.goto(`/sessions/${sessionId}`, { waitUntil: 'domcontentloaded' })
  return {
    releaseEvents,
    async reloadHistory() {
      replay = true
      await page.reload({ waitUntil: 'domcontentloaded' })
    },
  }
}

test('ACP compactions retain individual lifecycle state across live updates and replay @acp-session-events', async ({ page }, testInfo) => {
  const compaction = (compactionId: string, status: string, fields: object = {}) => ({
    sessionUpdate: 'compaction_update', compactionId, status, ...fields,
  })
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    compaction('done', 'in_progress'),
    compaction('error', 'in_progress', { summary: [{ type: 'text', text: 'Temporary context' }] }),
  ], [
    { sessionUpdate: 'compaction_summary_chunk', compactionId: 'done', content: { type: 'text', text: 'Retained context' } },
    compaction('done', 'completed'),
    compaction('error', 'failed', { error: 'Context limit reached', summary: null, futureField: true }),
  ])

  const cards = page.getByRole('region', { name: 'コンテキストの圧縮' })
  await expect(cards.getByText('進行中', { exact: true })).toHaveCount(2)
  run.releaseEvents()

  const assertTerminalStates = async () => {
    await expect(cards).toHaveCount(2)
    await expect(cards.nth(0).getByText('完了', { exact: true })).toBeVisible()
    const completed = cards.nth(0).getByRole('button', { name: /コンテキストの圧縮.*完了/ })
    await expect(completed).toHaveAttribute('aria-expanded', 'false')
    await expect(cards.nth(0).getByText('Retained context')).toBeHidden()
    await completed.click()
    await expect(completed).toHaveAttribute('aria-expanded', 'true')
    await expect(cards.nth(0).getByText('Retained context', { exact: true })).toBeVisible()
    await expect(cards.nth(1).getByText('失敗', { exact: true })).toBeVisible()
    await completed.click()
    await expect(cards.nth(0).getByText('Retained context')).toBeHidden()
    await expect(cards.nth(1).getByText('Context limit reached')).toBeHidden()
    await cards.nth(1).getByRole('button', { name: /コンテキストの圧縮.*失敗/ }).click()
    await expect(cards.nth(1).getByText('Context limit reached')).toBeVisible()
    await expect(cards.nth(1).getByText('Temporary context')).toHaveCount(0)
  }
  await assertTerminalStates()
  await run.reloadHistory()
  await assertTerminalStates()
})

test('ACP notices render separately with severity and a safe action across replay @acp-session-events', async ({ page }, testInfo) => {
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Regular agent response' } },
  ], [
    {
      sessionUpdate: 'notice', severity: 'warning', title: 'Quota warning', description: 'Running low on tokens',
      action: { label: 'View usage', url: 'https://example.com/usage' }, futureField: { version: 2 },
    },
    {
      sessionUpdate: 'notice', severity: '_adapter', title: 'Compatibility notice', message: 'Additional detail',
      action: { label: 'Unsupported action', url: 'example:unsupported' },
    },
  ])

  await expect(page.getByText('Regular agent response')).toBeVisible()
  run.releaseEvents()

  const assertNotices = async () => {
    const warning = page.getByRole('alert').filter({ hasText: 'Quota warning' })
    await expect(warning).toHaveAttribute('data-tone', 'warning')
    await expect(warning.getByText('Running low on tokens')).toBeVisible()
    await expect(warning.getByRole('link', { name: 'View usage' })).toHaveAttribute('href', 'https://example.com/usage')
    const compatibility = page.getByRole('alert').filter({ hasText: 'Compatibility notice' })
    await expect(compatibility.getByText('Additional detail')).toBeVisible()
    await expect(compatibility.getByRole('link')).toHaveCount(0)
    await expect(page.getByRole('alert').filter({ hasText: 'Regular agent response' })).toHaveCount(0)
  }
  await assertNotices()
  await run.reloadHistory()
  await assertNotices()
})

test('AIR session failures retain identity, revisions and unknown codes @acp-air-failures', async ({ page }, testInfo) => {
  const failure = (revision: number, fields: object) => ({
    sessionUpdate: 'session_info_update',
    _meta: { jetbrains: { air: { version: 1, sessionFailure: { id: 'turn:error', revision, ...fields } } } },
  })
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    failure(1, { title: 'Retrying connection', severity: 'warning', category: 'connection', actions: [] }),
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Partial output' } },
  ], [
    failure(2, { title: 'Turn failed', severity: 'error', reason: 'future_error_code', details: 'Provider detail', actions: ['retry'] }),
    failure(1, { title: 'Stale replay', severity: 'warning' }),
  ])
  await expect(page.getByRole('alert').filter({ hasText: 'Retrying connection' })).toHaveAttribute('data-tone', 'warning')
  run.releaseEvents()

  const assertFailure = async () => {
    const card = page.getByRole('alert').filter({ hasText: 'Turn failed' })
    await expect(card).toHaveCount(1)
    await expect(card).toHaveAttribute('data-tone', 'danger')
    await expect(card.getByText('future_error_code')).toBeVisible()
    await expect(card.getByText('Provider detail')).toBeVisible()
    await expect(card.getByText('再試行できます')).toBeVisible()
    await expect(page.getByText('Stale replay')).toHaveCount(0)
    await expect(page.getByText('Retrying connection')).toHaveCount(0)
    await expect(page.getByText('Partial output')).toBeVisible()
  }
  await assertFailure()
  await run.reloadHistory()
  await assertFailure()
})

test('AIR file patches render hunks and bounded fallbacks across replay @acp-air-diff', async ({ page }, testInfo) => {
  const diff = (path: string, text: string, oldText: string | null = null, newText = '') => ({
    type: 'diff', path, oldText, newText,
    _meta: { jetbrains: { air: { version: 1, diffPatch: { version: 1, format: 'git_patch', text } } } },
  })
  const path = 'src/A "<escaped>".ts'
  const patch = [
    'diff --git "a/src/A \\"<escaped>\\".ts" "b/src/A \\"<escaped>\\".ts"',
    '--- "a/src/A \\"<escaped>\\".ts"', '+++ "b/src/A \\"<escaped>\\".ts"',
    '@@ -1 +1 @@', '-old value', '+new value', '',
  ].join('\n')
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    { sessionUpdate: 'tool_call', toolCallId: 'edit', kind: 'edit', title: 'Editing files', status: 'pending' },
  ], [
    { sessionUpdate: 'tool_call_update', toolCallId: 'edit', status: 'in_progress', content: [
      diff(path, patch),
      diff('fallback.txt', 'malformed patch', 'old snapshot', 'new snapshot'),
      diff('large.txt', 'x'.repeat(70_000) + 'oversized tail'),
      diff('image.png', 'GIT binary patch'),
      diff('new.ts', 'diff --git a/old.ts b/new.ts\nsimilarity index 100%\nrename from old.ts\nrename to new.ts\n'),
      diff('removed.ts', 'diff --git a/removed.ts b/removed.ts\ndeleted file mode 100644\n'),
    ] },
    { sessionUpdate: 'tool_call_update', toolCallId: 'edit', status: 'completed' },
  ])
  await expect(page.getByText('Editing files')).toBeVisible()
  run.releaseEvents()

  const assertDiff = async () => {
    const tool = page.getByRole('button', { name: /Editing files/ })
    const file = page.getByRole('region', { name: path })
    await expect(tool).toHaveAttribute('aria-expanded', 'false')
    await expect(file).toBeHidden()
    await tool.click()
    await expect(tool).toHaveAttribute('aria-expanded', 'true')
    await expect(file.getByText('@@ -1 +1 @@')).toBeVisible()
    await expect(file.locator('[data-change="removed"]')).toHaveText('-old value')
    await expect(file.locator('[data-change="added"]')).toHaveText('+new value')
    await expect(page.getByRole('region', { name: 'fallback.txt' })).toContainText('new snapshot')
    const large = page.getByRole('region', { name: 'large.txt' })
    await expect(large).toContainText('差分の一部を表示しています')
    await expect(large).not.toContainText('oversized tail')
    await expect(page.getByRole('region', { name: 'image.png' })).toContainText('バイナリファイル')
    await expect(page.getByRole('region', { name: 'new.ts' })).toContainText('old.ts → new.ts')
    await expect(page.getByRole('region', { name: 'new.ts' })).toContainText('名前変更')
    await expect(page.getByRole('region', { name: 'removed.ts' })).toContainText('削除')
    await tool.click()
    await expect(file).toBeHidden()
  }
  await assertDiff()
  await run.reloadHistory()
  await assertDiff()
})

test('AIR terminal tool result appears live and survives history reload @acp-air-terminal', async ({ page }, testInfo) => {
  const toolCallId = 'terminal-tool'
  const origin = new URL(String(testInfo.project.use.baseURL)).origin
  const initial = [
    {
      sessionUpdate: 'tool_call', toolCallId, title: 'Print terminal fixture', kind: 'execute',
      rawInput: { command: 'printf fixture' },
    },
  ]
  const live = [
    { sessionUpdate: 'tool_call_update', toolCallId, terminalOutput: { id: 'fixture-terminal', data: 'fixture output' } },
    {
      sessionUpdate: 'tool_call_update', toolCallId, status: 'failed',
      terminalOutput: {
        id: 'fixture-terminal', command: 'printf fixture', cwd: '/work',
        output: 'fixture output', exitCode: 7,
      },
    },
  ]
  const run = await openChat(page, origin, initial, live)
  await expect(page.getByRole('button', { name: /printf fixture/ })).toBeVisible()
  run.releaseEvents()

  const verify = async (tab: Page) => {
    await tab.getByRole('button', { name: /printf fixture/ }).click()
    const output = tab.locator('pre').filter({ hasText: 'fixture output' })
    await expect(output).toContainText('Exit code: 7')
    await expect(output).toContainText('Working directory: /work')
  }
  await verify(page)

  // Reopen the chat with only the saved history available.
  const reopened = await page.context().newPage()
  await openChat(reopened, origin, [...initial, ...live], [])
  await verify(reopened)
})

test('v2 display terminals stay attached to their tools through live updates and replay @acp-v2-display-terminal', async ({ page }, testInfo) => {
  const terminalEvent = (id: string, revision: number, fields: object) => ({
    method: '_ccplant/display_terminal', params: { displayTerminal: { id, revision, ...fields } },
  })
  const refs = (toolCallId: string, ...ids: string[]) => ({
    method: '_ccplant/display_terminal', params: { toolCallId, displayTerminalIds: ids },
  })
  const initial = [
    { sessionUpdate: 'tool_call', toolCallId: 'tool-a', title: 'Run build', kind: 'execute' },
    terminalEvent('b', 1, { reset: true, data: 'second transcript' }),
    { sessionUpdate: 'tool_call', toolCallId: 'tool-b', title: 'Run lint', kind: 'execute' },
    refs('tool-a', 'a'),
    terminalEvent('a', 1, { data: 'initial output', command: 'run build', cwd: '/workspace' }),
    refs('tool-b', 'b'),
  ]
  const lastOutput = terminalEvent('a', 4, {
    command: 'run build', size: { cols: 80, rows: 24 }, data: '\nlate output', exited: true, exitCode: 7, truncated: true,
  })
  const live = [
    { sessionUpdate: 'tool_call_update', toolCallId: 'tool-a', status: 'completed' },
    terminalEvent('a', 2, { command: 'run build', reset: true, data: 'replacement <b>plain text</b>' }),
    terminalEvent('a', 3, { command: 'run build', exited: true, exitCode: 7 }),
    lastOutput,
    lastOutput,
    { sessionUpdate: '_display_terminal', displayTerminal: { id: 'a', revision: 99, data: 'untrusted output' } },
    terminalEvent('b', 2, { disposed: true }),
  ]
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, initial, live, 2)
  const build = page.getByRole('button', { name: /Run build/ })
  const lint = page.getByRole('button', { name: /Run lint/ })
  const terminals = page.getByRole('region', { name: 'Display terminal' })
  await build.click()
  await expect(terminals).toHaveCount(1)
  await expect(terminals.first()).toContainText('Running')
  await expect(terminals.first()).toContainText('initial output')
  await expect(terminals.first()).toContainText('Working directory: /workspace')

  run.releaseEvents()
  const verify = async () => {
    const buildTerminal = terminals.filter({ hasText: 'replacement' })
    await expect(buildTerminal).toContainText('Exited')
    await expect(buildTerminal).toContainText('replacement <b>plain text</b>')
    await expect(buildTerminal).toContainText('Size: 80 × 24')
    await expect(buildTerminal).toContainText('Terminal output truncated')
    await expect(buildTerminal).toContainText('Exit code: 7')
    await expect(buildTerminal).not.toContainText('initial output')
    await expect(buildTerminal).not.toContainText('second transcript')
    await expect(buildTerminal).not.toContainText('untrusted output')
    expect((await buildTerminal.innerText()).match(/late output/g)).toHaveLength(1)
    await lint.click()
    const lintTerminal = terminals.filter({ hasText: 'second transcript' })
    await expect(lintTerminal).toContainText('Disposed')
    await expect(lintTerminal).not.toContainText('replacement')
  }
  await verify()
  await run.reloadHistory()
  await build.click()
  await verify()
})

test('AIR tools stop inline while standalone tasks retain their lifecycle @acp-air-async-tasks', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const command = 'echo ' + 'long-command-'.repeat(30)
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    { sessionUpdate: 'async_task_spawned', asyncTaskId: 'a', name: 'Background A', canStop: true },
    { sessionUpdate: 'tool_call', toolCallId: 'bash-call', kind: 'execute', title: 'Bash', rawInput: { command } },
    { sessionUpdate: 'async_task_spawned', asyncTaskId: 'exec-fixture', toolCallId: 'bash-call', name: command, canStop: true },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Before task completion' } },
  ], [
    { sessionUpdate: 'async_task_progress', asyncTaskId: 'a', summary: 'Processed the batch' },
    { sessionUpdate: 'async_task_state_update', asyncTaskId: 'a', state: 'completed' },
    { sessionUpdate: 'async_task_state_update', asyncTaskId: 'exec-fixture', state: 'failed' },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After task completion' } },
  ])

  await expect(page.getByText('Before task completion', { exact: true })).toBeVisible({ timeout: 30_000 })
  await expect(page.getByRole('textbox', { name: 'Message', exact: true })).toBeVisible()
  await expect(page.getByText('Background A', { exact: true })).toHaveCount(1)
  const stop = page.getByRole('button', { name: 'Stop tool', exact: true })
  const tool = stop.locator('..').getByRole('button', { name: /echo long-command/ })
  await expect(tool).toHaveAttribute('aria-expanded', 'false')
  await expect(page.getByText(command, { exact: true })).toHaveCount(0)

  const cancel = page.waitForRequest(request => request.url().endsWith('/rpc') && request.method() === 'POST')
  await page.route('**/rpc', route => route.fulfill({ json: { jsonrpc: '2.0', result: {} } }))
  await stop.click()
  expect((await cancel).postDataJSON()).toMatchObject({
    method: '_session/async_task/stop',
    params: { sessionId: 'acp-session-events-fixture', asyncTaskId: 'exec-fixture' },
  })
  await expect(tool).toHaveAttribute('aria-expanded', 'false')

  run.releaseEvents()
  await expect(page.getByText('After task completion', { exact: true })).toBeVisible({ timeout: 30_000 })
  await expect(page.getByText('Completed', { exact: true })).toBeVisible()
  await expect(stop).toHaveCount(0)
  await expect(page.getByText(command, { exact: true })).toHaveCount(0)
  await expect(page.getByText('Processed the batch', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Stop Background A' })).toHaveCount(0)

  await run.reloadHistory()
  await expect(page.getByText('After task completion', { exact: true })).toBeVisible({ timeout: 30_000 })
  await expect(page.getByText('Background A', { exact: true })).toHaveCount(1)
  await expect(page.getByText('Completed', { exact: true })).toBeVisible()
  await expect(stop).toHaveCount(0)
  await expect(page.getByText(command, { exact: true })).toHaveCount(0)
  await expect(page.getByText('Processed the batch', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Stop Background A' })).toHaveCount(0)
})

test('ACP v2 separates foreground and background outcomes across suspend and replay @acp-v2-background-work', async ({ page }, testInfo) => {
  const foreground = (state: string, stopReason?: string) => ({
    sessionUpdate: 'background_foreground_state', state, stopReason,
  })
  const work = (workType: string, asyncTaskId: string, name: string, state: string, fields: object = {}) => ({
    sessionUpdate: 'background_work_update', workType, asyncTaskId, name, state, ...fields,
  })
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    foreground('running'),
    { sessionUpdate: 'tool_call', toolCallId: 'same', kind: 'execute', title: 'Watcher', rawInput: { command: 'watch files' } },
    work('tool_call', 'same', 'Watcher', 'running', { canStop: true, summary: 'Scanning files' }),
    work('terminal', 'same', 'Server', 'running'),
    foreground('idle', 'end_turn'),
  ], [
    work('tool_call', 'same', 'Watcher', 'cancelled'),
    work('terminal', 'same', 'Server', 'failed', { summary: 'Exited with code 3' }),
    work('subagent', 'child', 'Detached child', 'running', { canStop: true }),
    work('tool_call', 'old', 'Unconfirmed watcher', 'running', { canStop: true }),
    foreground('suspended'),
    work('subagent', 'child', 'Detached child', 'running', { canStop: false, summary: 'Restored child' }),
    foreground('idle'),
  ], 2)

  await expect(page.getByLabel('Foreground work')).toHaveText('Foreground idle', { timeout: 30_000 })
  await expect(page.getByPlaceholder('Write a comment...')).toBeEnabled()
  await expect(page.getByText('Scanning files')).toHaveCount(0)
  await expect(page.getByTitle('Force Stop (ESC)')).toHaveCount(0)

  const cancel = page.waitForRequest(request => request.url().endsWith('/rpc') && request.method() === 'POST')
  await page.route('**/rpc', route => route.fulfill({ json: { jsonrpc: '2.0', result: {} } }))
  await page.getByRole('button', { name: 'Stop tool', exact: true }).click()
  expect((await cancel).postDataJSON()).toMatchObject({
    method: '_session/async_task/stop',
    params: { sessionId: 'acp-session-events-fixture', workType: 'tool_call', asyncTaskId: 'same' },
  })
  await expect(page.getByText('Cancelled', { exact: true })).toHaveCount(0)
  run.releaseEvents()

  const assertFinal = async () => {
    await expect(page.getByRole('button', { name: /watch files/ })).toBeVisible({ timeout: 30_000 })
    await expect(page.getByRole('button', { name: 'Stop tool', exact: true })).toHaveCount(0)
    await expect(page.getByText('Exited with code 3')).toBeVisible()
    await expect(page.getByText('Unconfirmed', { exact: true })).toBeVisible()
    await expect(page.getByText('Restored child')).toBeVisible()
    await expect(page.getByRole('button', { name: 'Stop Unconfirmed watcher' })).toHaveCount(0)
    await expect(page.getByLabel('Foreground work')).toHaveText('Foreground idle')
    await expect(page.getByPlaceholder('Write a comment...')).toBeEnabled()
  }
  await assertFinal()
  await run.reloadHistory()
  await assertFinal()
})
