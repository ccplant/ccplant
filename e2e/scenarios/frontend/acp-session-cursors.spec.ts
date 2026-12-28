import { expect, test } from '@playwright/test'

const sessionId = 'acp-session-cursors-fixture'
const forkId = '5f0bef2d-481d-4698-b4bf-a04a226a721f'
const cursor = { cursorId: 'opaque-checkpoint', fork: true }

test('ACP forks at the chosen cursor and reopens the separate conversation @acp-session-cursors', async ({ page }, testInfo) => {
  const origin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: sessionId, url: origin }])
  await page.route('**/api/v1/**', route => route.fulfill({ json: {} }))
  let cursorRejected = false
  let supported = true
  let restoring = true
  const requests: unknown[] = []
  const isFork = (url: string) => new URL(url).searchParams.get('acpFork') === forkId
  await page.route(`**/api/v1/${sessionId}/session*`, route => {
    if (isFork(route.request().url()) && restoring) {
      restoring = false
      return route.fulfill({ status: 503, json: { message: 'ACP fork could not be restored' } })
    }
    return route.fulfill({
      json: isFork(route.request().url())
        ? { sessionId: 'child', status: 'ready' }
        : {
          sessionId: 'source', status: 'ready', cursorForks: supported,
          cursors: [
            { cursorId: 'unavailable', fork: false },
            ...(cursorRejected ? [] : [cursor]),
            { cursorId: 'latest', fork: true },
          ],
        },
    })
  })
  await page.route(`**/api/v1/${sessionId}/messages*`, route => {
    const child = isFork(route.request().url())
    return route.fulfill({
      json: { messages: [{
        jsonrpc: '2.0', method: 'session/update', params: {
          sessionId: child ? 'child' : 'source',
          update: {
            sessionUpdate: 'agent_message_chunk',
            content: { type: 'text', text: child ? 'Forked transcript' : 'Source transcript' },
          },
        },
      }], lastEventId: 0 },
    })
  })
  await page.route(`**/api/v1/${sessionId}/events*`, route => route.fulfill({
    contentType: 'text/event-stream', body: 'event: status_change\ndata: {"status":"stable"}\n\n',
  }))
  await page.route(`**/api/v1/${sessionId}/sse*`, route => route.fulfill({
    contentType: 'text/event-stream', body: 'id: 1\ndata: {"jsonrpc":"2.0","method":"noop"}\n\n',
  }))
  await page.route(`**/api/v1/${sessionId}/rpc*`, route => {
    const request = route.request().postDataJSON()
    if (request.method === 'session/prompt') {
      expect(isFork(route.request().url())).toBe(true)
      expect(request.params.sessionId).toBe('child')
      return route.fulfill({ json: { jsonrpc: '2.0', id: request.id, result: {} } })
    }
    requests.push(request)
    if (request.params.cursorId === cursor.cursorId) {
      cursorRejected = true
      return route.fulfill({ status: 400, json: { error: { code: -32602, message: 'stale cursor' } } })
    }
    return route.fulfill({ json: { jsonrpc: '2.0', id: request.id, result: { sessionId: 'child', forkId } } })
  })

  await page.goto(`/sessions/${sessionId}`)
  await expect(page.getByText('Source transcript')).toBeVisible()
  const picker = page.getByLabel('分岐元')
  const fork = page.getByRole('button', { name: '会話を分岐' })
  const menu = page.getByRole('button', { name: 'その他の操作' })
  await expect(picker).toHaveCount(0)
  await menu.click()
  await expect(picker.locator('option')).toHaveCount(2)
  await picker.selectOption(cursor.cursorId)
  await fork.click()
  await expect(page.getByText('このチェックポイントから分岐できませんでした。')).toBeVisible()
  await expect(fork).toBeDisabled()
  await expect(page).not.toHaveURL(/acpFork=/)

  await picker.selectOption('latest')
  await page.route(`**/api/v1/sessions/${sessionId}/forks/${forkId}/workspace`, route => {
    expect(route.request().postDataJSON()).toEqual({ name: 'branch' })
    return route.fulfill({ status: 201, json: { id: 'workspace' } })
  })
  const create = page.getByRole('button', { name: 'ワークスペースを作成' })
  await create.click()
  await page.getByLabel('ワークスペース名').fill('branch')
  await create.click()
  await expect(page.getByText('ワークスペースを作成しました。')).toBeVisible()
  await expect(page).not.toHaveURL(/acpFork=/)
  await fork.click()
  await expect(page).toHaveURL(new RegExp(`acpFork=${forkId}`))
  await expect(page.getByText('Forked transcript')).toBeVisible()
  await expect(page.getByText('Source transcript')).toHaveCount(0)
  await page.getByRole('textbox', { name: 'Message', exact: true }).fill('continue')
  const prompt = page.waitForRequest(req => req.url().includes('/rpc') && req.postDataJSON()?.method === 'session/prompt')
  await page.getByRole('button', { name: 'Send', exact: true }).click()
  expect((await prompt).postDataJSON().params.sessionId).toBe('child')
  await page.reload()
  await expect(page.getByText('Forked transcript')).toBeVisible()
  supported = false
  await page.getByRole('button', { name: '元の会話に戻る' }).click()
  await expect(page.getByText('Source transcript')).toBeVisible()
  await menu.click()
  await expect(fork).toHaveCount(0)
  expect(requests).toEqual([
    expect.objectContaining({ method: 'session/fork', params: { sessionId: 'source', cursorId: cursor.cursorId } }),
    expect.objectContaining({ method: 'session/fork', params: { sessionId: 'source', cursorId: 'latest' } }),
    expect.objectContaining({ method: 'session/fork', params: { sessionId: 'source', cursorId: 'latest' } }),
  ])
})
