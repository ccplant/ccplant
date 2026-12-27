import { expect, test } from '@playwright/test'

test('ACP child sessions preserve their tree and transcripts across live updates and history @acp-subagents', async ({ page }, testInfo) => {
  const root = 'acp-subagents-fixture'
  const chunk = (text: string) => ({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } })
  const childEvent = (sessionId: string, update: object) => ({
    sessionUpdate: '_ccplant_subagent_event', subagent: { sessionId, update },
  })
  const announce = (parent: string, sessionId: string, fields: object) => childEvent(parent, {
    sessionUpdate: 'subagent_update', sessionId, ...fields,
  })
  const notify = (update: object) => ({
    jsonrpc: '2.0', method: 'session/update', params: { sessionId: root, update },
  })
  const history = [
    chunk('Parent response'),
    announce(root, 'coordinator', { title: 'Coordinator', state: { state: 'running' } }),
    announce('coordinator', 'worker', { title: 'Worker', capabilities: { cancel: {} }, state: { state: 'running' } }),
    childEvent('worker', chunk('Private child transcript')),
    childEvent('worker', { sessionUpdate: 'tool_call', toolCallId: 'scan', title: 'Scan fixtures', status: 'in_progress' }),
  ].map(notify)
  const stopped = notify(announce('coordinator', 'worker', { state: { state: 'idle', stopReason: 'cancelled' } }))
  let replay = false
  let cancelParams: unknown
  let release!: () => void
  const cancellation = new Promise<void>(resolve => { release = resolve })

  const origin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: root, url: origin }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${root}/session`, route => route.fulfill({
    json: { sessionId: root, status: 'running', negotiatedCapabilities: { protocolVersion: 1 } },
  }))
  await page.route(`**/api/v1/${root}/messages*`, route => {
    const messages = replay ? [...history, stopped] : history
    return route.fulfill({ json: { messages, lastEventId: messages.length } })
  })
  let connected = false
  await page.route(`**/api/v1/${root}/sse*`, async route => {
    if (connected) await cancellation
    connected = true
    return route.fulfill({
      contentType: 'text/event-stream',
      body: cancelParams && !replay ? `id: ${history.length + 1}\ndata: ${JSON.stringify(stopped)}\n\n` : ': connected\n\n',
    })
  })
  await page.route(`**/api/v1/${root}/rpc`, route => {
    cancelParams = route.request().postDataJSON()
    release()
    return route.fulfill({ json: { ok: true } })
  })

  await page.goto(`/sessions/${root}`)
  const tree = page.getByRole('region', { name: 'サブエージェント' })
  const coordinator = tree.getByRole('listitem').filter({ hasText: 'Coordinator' })
  const worker = coordinator.getByRole('listitem').filter({ hasText: 'Worker' })
  await expect(page.getByText('Parent response')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByText('Private child transcript')).toBeHidden()
  await worker.getByText('Worker').click()
  await expect(worker.getByText('Private child transcript')).toBeVisible()
  await worker.getByRole('button', { name: '停止' }).click()
  expect(cancelParams).toMatchObject({ method: '_session/subagent/cancel', params: { childSessionId: 'worker' } })
  await expect(worker.getByText('idle · cancelled')).toBeVisible({ timeout: 20_000 })
  await expect(worker.getByText('Scan fixtures · cancelled')).toBeVisible()
  await expect(worker.getByRole('button', { name: '停止' })).toHaveCount(0)
  await expect(coordinator.getByText('running', { exact: true })).toBeVisible()

  replay = true
  await page.reload()
  await expect(worker.getByText('idle · cancelled')).toBeVisible({ timeout: 20_000 })
  await worker.getByText('Worker').click()
  await expect(worker.getByText('Private child transcript')).toBeVisible()
})
