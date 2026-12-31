import { expect, test, type Page } from '@playwright/test'

const id = 'legacy-session-fixture'
const path = `/sessions/${id}`

async function mockSession(page: Page, mode: 'direct' | 'read_only' | 'read_write') {
  await page.route('**/api/user/info', route =>
    route.fulfill({ json: { proxy: { teams: [], team_principals: [], repositories: [] } } })
  )
  await page.route('**/api/v1/**', route => {
    const url = new URL(route.request().url())
    const endpoint = url.pathname.replace('/api/v1', '')
    if (endpoint === '/addon-catalog') return route.fulfill({ json: { addons: [] } })
    if (endpoint === '/webhooks/example') return route.fulfill({ json: { id: 'example', type: 'custom' } })
    if (endpoint === '/webhooks/example/trigger') {
      return route.fulfill({ json: { matched: true, matched_trigger: { id: 'trigger', name: 'Example' }, session_id: id } })
    }
    if (endpoint === path + '/access') return route.fulfill({ json: { mode } })
    if (endpoint === `/${id}/session`) return route.fulfill({ json: { sessionId: 'agent', status: 'running' } })
    if (endpoint === `/${id}/messages`) {
      const text = url.searchParams.get('acpFork') === 'child' ? 'Fork history' : 'Original history'
      return route.fulfill({ json: { messages: [{
        jsonrpc: '2.0', method: 'session/update', params: {
          sessionId: 'agent',
          update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } },
        },
      }] } })
    }
    if (endpoint === '/search') return route.fulfill({ json: { sessions: [] } })
    return route.fulfill({ json: {} })
  })
}

test('legacy fork survives login and returns to the original conversation @legacy-session', async ({ page, baseURL }) => {
  await mockSession(page, 'direct')
  await page.goto(`/agentapi?session=${id}&acpFork=child`)
  await expect(page).toHaveURL('/login')
  await page.context().addCookies([{ name: 'agentapi_token', value: id, url: baseURL! }])
  await page.goto('/chats')
  await expect(page).toHaveURL(path + '?acpFork=child')
  await expect(page.getByText('Fork history')).toBeVisible()
  await page.getByRole('button', { name: '元の会話に戻る' }).click()
  await expect(page).toHaveURL(path)
  await expect(page.getByText('Original history')).toBeVisible()
})

test('legacy bookmarks respect read-only access and retain the no-ID page @legacy-session', async ({ page, baseURL }) => {
  await mockSession(page, 'read_only')
  await page.context().addCookies([{ name: 'agentapi_token', value: id, url: baseURL! }])
  await page.goto(`/agentapi?session=${id}&source=bookmark`)
  await expect(page).toHaveURL(path + '?source=bookmark')
  await expect(page.getByText('Original history')).toBeVisible()
  await expect(page.getByRole('textbox', { name: 'メッセージ' })).toHaveCount(0)
  await expect(page.getByText('Read only（閲覧のみ）')).toBeVisible()

  await page.goto('/agentapi')
  await expect(page).toHaveURL('/agentapi')
  await expect(page.getByRole('button', { name: 'Send', exact: true })).toBeDisabled()
})

test('webhook results link directly to the writable shared session @legacy-session', async ({ page, baseURL }) => {
  await mockSession(page, 'read_write')
  await page.context().addCookies([{ name: 'agentapi_token', value: id, url: baseURL! }])
  await page.goto('/webhooks/example')
  await page.getByRole('button', { name: 'Load Example' }).click()
  await page.getByLabel(/Dry Run/).uncheck()
  await page.getByRole('button', { name: 'Test Trigger' }).click()
  const link = page.getByRole('link', { name: id })
  await expect(link).toHaveAttribute('href', path)
  await link.click()
  await expect(page).toHaveURL(path)
  await expect(page.getByRole('textbox', { name: 'メッセージ' })).toBeVisible()
})
