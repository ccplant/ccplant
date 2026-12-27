import { expect, test, type Page } from '@playwright/test'

const sessionId = 'acp-elicitation-fixture'
const expiresAt = new Date(Date.now() + 5 * 60_000).toISOString()

async function openChat(page: Page, origin: string, initial: Record<string, unknown>[], rejectFirstApproval = false) {
  let requests: Record<string, unknown>[] = initial.map(request => ({ sessionId, expiresAt, status: 'pending', ...request }))
  const replies: { id: string; result: { action: string; content?: object } }[] = []
  await page.context().addCookies([{ name: 'agentapi_token', value: sessionId, url: origin }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  await page.route(`**/api/v1/${sessionId}/session`, route => route.fulfill({
    json: { sessionId, status: 'running', negotiatedCapabilities: { protocolVersion: 1 } },
  }))
  await page.route(`**/api/v1/${sessionId}/messages*`, route => route.fulfill({ json: { messages: [], lastEventId: 0 } }))
  await page.route(`**/api/v1/${sessionId}/sse*`, route => route.fulfill({
    contentType: 'text/event-stream',
    body: `id: 1\ndata: {"jsonrpc":"2.0","method":"noop"}\n\nevent: acp_elicitation\ndata: ${JSON.stringify({
      jsonrpc: '2.0', method: '_ccplant/elicitation_state', params: requests,
    })}\n\n`,
  }))
  await page.route(`**/api/v1/${sessionId}/rpc`, route => {
    const reply = route.request().postDataJSON() as typeof replies[number]
    replies.push(reply)
    if (reply.id === 'url' && reply.result.action === 'accept') {
      if (rejectFirstApproval) {
        rejectFirstApproval = false
        return route.fulfill({ status: 400, json: { error: 'Approval rejected by fixture' } })
      }
      requests = requests.map(request => request['id'] === 'url' ? { ...request, status: 'waiting' } : request)
    } else {
      requests = requests.filter(request => request['id'] !== reply.id)
    }
    return route.fulfill({ json: { ok: true } })
  })
  await page.goto(`/sessions/${sessionId}`)
  return {
    replies,
    finishURL() {
      requests = requests.map(request => request['id'] === 'url' ? { ...request, status: 'completed', url: undefined } : request)
    },
  }
}

test('ACP form supports multiple choices, free input and cancellation @acp-elicitation-form', async ({ page }, testInfo) => {
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    {
      id: 'form', mode: 'form', message: 'Choose the test environments',
      requestedSchema: {
        type: 'object',
        required: ['targets', 'notes'],
        properties: {
          targets: { type: 'array', title: 'Environments', minItems: 1, items: {
            type: 'string', anyOf: [{ const: 'local', title: 'Local' }, { const: 'staging', title: 'Staging' }],
          } },
          notes: { type: 'string', title: 'Notes' },
          region: { type: 'string', title: 'Optional region', enum: ['east', 'west'] },
        },
      },
    },
    { id: 'cancel', mode: 'form', message: 'Cancel this request', requestedSchema: { type: 'object', properties: {} } },
    { id: 'expired', mode: 'form', message: 'Expired request', expiresAt: '2000-01-01T00:00:00Z' },
  ])
  const card = page.getByRole('region', { name: 'エージェントからの入力依頼' }).filter({ hasText: 'Choose the test environments' })
  await expect(card).toBeVisible({ timeout: 15_000 })
  await expect(page.getByText('Expired request')).toHaveCount(0)
  await page.reload()
  await expect(card).toBeVisible({ timeout: 15_000 })
  await card.getByLabel('Notes').fill('Use the temporary workspace')
  await card.getByRole('button', { name: '回答を送信' }).click()
  await expect(card.getByRole('alert')).toBeVisible()
  expect(run.replies).toHaveLength(0)
  await card.getByRole('checkbox', { name: 'Local' }).check()
  await card.getByRole('checkbox', { name: 'Staging' }).check()
  const region = card.getByLabel('Optional region')
  await region.selectOption({ label: 'west' })
  await region.selectOption('')
  await expect(region).toHaveValue('')
  await card.getByRole('button', { name: '回答を送信' }).click()
  await expect.poll(() => run.replies).toEqual([{
    jsonrpc: '2.0', id: 'form', result: { action: 'accept', content: { targets: ['local', 'staging'], notes: 'Use the temporary workspace' } },
  }])

  const other = page.getByRole('region', { name: 'エージェントからの入力依頼' }).filter({ hasText: 'Cancel this request' })
  await other.getByRole('button', { name: 'キャンセル' }).click()
  await expect.poll(() => run.replies.at(-1)).toMatchObject({ id: 'cancel', result: { action: 'cancel' } })
  await page.reload()
  await expect(page.getByRole('region', { name: 'エージェントからの入力依頼' })).toHaveCount(0)
})

test('ACP URL approval requires consent, shows completion, and disables unsafe URLs @acp-elicitation-url', async ({ page, context }, testInfo) => {
  await context.route('https://approval.example.test/**', route => route.fulfill({ body: 'Approval fixture' }))
  const run = await openChat(page, new URL(String(testInfo.project.use.baseURL)).origin, [
    { id: 'url', mode: 'url', message: 'Approve the integration', url: 'https://approval.example.test/connect' },
    { id: 'unsafe', mode: 'url', message: 'Unsafe destination', url: 'javascript:void(0)' },
  ], true)
  const card = page.getByRole('region', { name: '外部サイトでの承認' }).filter({ hasText: 'Approve the integration' })
  const unsafe = page.getByRole('region', { name: '外部サイトでの承認' }).filter({ hasText: 'Unsafe destination' })
  await expect(card.getByText('approval.example.test')).toBeVisible({ timeout: 15_000 })
  await expect(card.locator('time')).toHaveAttribute('datetime', expiresAt)
  await expect(unsafe.getByRole('link')).toHaveCount(0)
  expect(run.replies).toHaveLength(0)
  const consent = card.getByRole('button', { name: '同意する' })
  await expect(card.getByRole('link')).toHaveCount(0)
  await consent.click()
  await expect(card.getByRole('alert')).toBeVisible()
  await expect(card.getByRole('link')).toHaveCount(0)
  expect(context.pages()).toEqual([page])
  await consent.click()
  await expect(card.getByRole('status')).toHaveText('外部サイトでの承認を待っています。')
  const destination = card.getByRole('link', { name: '外部サイトを開く' })
  await expect(destination).toHaveAttribute('rel', /noopener/)
  const [external] = await Promise.all([page.waitForEvent('popup'), destination.click()])
  await expect(external).toHaveURL('https://approval.example.test/connect')
  await external.close()
  expect(run.replies).toHaveLength(2)
  expect(run.replies.at(-1)).toMatchObject({ id: 'url', result: { action: 'accept' } })
  run.finishURL()
  await expect(card.getByRole('status')).toHaveText('外部サイトでの承認が完了しました。')
  await expect(card.getByRole('link')).toHaveCount(0)
  await unsafe.getByRole('button', { name: '辞退' }).click()
  await expect.poll(() => run.replies.at(-1)).toMatchObject({ id: 'unsafe', result: { action: 'decline' } })
})
