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
    await cards.nth(0).getByText('圧縮の概要', { exact: true }).click()
    await expect(cards.nth(0).getByText('Retained context', { exact: true })).toBeVisible()
    await expect(cards.nth(1).getByText('失敗', { exact: true })).toBeVisible()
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
