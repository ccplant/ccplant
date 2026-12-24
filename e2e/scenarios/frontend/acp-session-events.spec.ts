import { expect, test, type Page } from '@playwright/test'

async function openChat(page: Page, origin: string, initial: object[], live: object[]) {
  const sessionId = 'acp-session-events-fixture'
  const notification = (update: object) => ({
    jsonrpc: '2.0',
    method: 'session/update',
    params: { sessionId, update },
  })
  await page.context().addCookies([{ name: 'agentapi_token', value: sessionId, url: origin }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${sessionId}/session`, route => route.fulfill({
    json: { sessionId, status: 'running', negotiatedCapabilities: { protocolVersion: 1 } },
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

  await page.goto(`/sessions/${sessionId}`)
  return {
    releaseEvents,
    async reloadHistory() {
      replay = true
      await page.reload()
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

test('AIR tasks can be stopped independently and replay their final state @acp-air-async-tasks', async ({ page }, testInfo) => {
  const sessionId = 'acp-session-events-fixture'
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Earlier chat message\n\n'.repeat(60) } },
    { sessionUpdate: 'async_task_spawned', asyncTaskId: 'a', name: 'Background A', canStop: true },
    { sessionUpdate: 'async_task_spawned', asyncTaskId: 'b', name: 'Background B', canStop: true },
    { sessionUpdate: 'async_task_state_update', asyncTaskId: 'b', state: 'queued' },
    { sessionUpdate: 'async_task_spawned', asyncTaskId: 'exec-fixture' },
  ], [
    { sessionUpdate: 'async_task_state_update', asyncTaskId: 'a', state: 'cancelled' },
    { sessionUpdate: 'async_task_progress', asyncTaskId: 'b', summary: 'Processed the batch' },
    { sessionUpdate: 'async_task_state_update', asyncTaskId: 'exec-fixture', state: 'completed' },
    { sessionUpdate: 'async_task_state_update', asyncTaskId: 'b', state: 'completed' },
  ])

  let stoppedTask: string | undefined
  await page.route(`**/api/v1/${sessionId}/rpc`, async route => {
    const request = route.request().postDataJSON()
    expect(request.method).toBe('_session/async_task/stop')
    expect(request.params.sessionId).toBe(sessionId)
    stoppedTask = request.params.asyncTaskId
    await route.fulfill({ json: { jsonrpc: '2.0', id: request.id, result: {} } })
    run.releaseEvents()
  })
  const panel = page.getByRole('region', { name: '非同期タスク' })
  const input = page.getByRole('textbox', { name: 'Message', exact: true })
  const history = page.locator('.mobile-scroll').filter({ hasText: 'Earlier chat message' })
  await expect(panel.getByText('待機中', { exact: true })).toBeVisible()
  await expect(panel.getByText('exec-fixture', { exact: true })).toBeVisible()
  await expect(history.getByText('Background A', { exact: true })).toHaveCount(0)
  const before = (await panel.boundingBox())!
  const gap = (await input.boundingBox())!.y - (before.y + before.height)
  expect(gap).toBeGreaterThanOrEqual(0)
  expect(gap).toBeLessThanOrEqual(16)
  const distance = await history.evaluate(element => {
    const bottom = element.scrollHeight - element.clientHeight
    element.scrollTop = bottom
    const start = element.scrollTop
    element.scrollTop = bottom / 2
    return start - element.scrollTop
  })
  expect(distance).toBeGreaterThan(100)
  expect((await panel.boundingBox())!.y).toBe(before.y)
  await expect(panel).toBeInViewport()
  await panel.getByRole('button', { name: 'タスクを停止' }).first().click()
  await expect.poll(() => stoppedTask).toBe('a')

  const checkTerminalStates = async () => {
    await expect(page.getByText('Background A', { exact: true })).toHaveCount(1)
    await expect(page.getByText('Background B', { exact: true })).toHaveCount(1)
    await expect(page.getByText('キャンセル', { exact: true })).toBeVisible()
    await expect(page.getByText('Processed the batch')).toBeVisible()
    await expect(panel.getByText('完了', { exact: true })).toHaveCount(1)
    await expect(panel.getByText('exec-fixture', { exact: true })).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'タスクを停止' })).toHaveCount(0)
  }
  await checkTerminalStates()
  await run.reloadHistory()
  await checkTerminalStates()
})
