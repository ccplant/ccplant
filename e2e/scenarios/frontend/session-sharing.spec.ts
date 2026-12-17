import { expect, test } from '@playwright/test'

test('session sharing uses the session URL, team settings and the granted chat mode @session-sharing', async ({ page, baseURL }) => {
  const id = 'session-sharing-fixture'
  const path = `/sessions/${id}`
  const team = 'example/platform'
  let access = 'direct'
  let settings: { mode: string; team_id: string } | null = null
  let sent = ''
  await page.route('**/api/v1/**', async route => {
    const endpoint = new URL(route.request().url()).pathname.replace('/api/v1', '')
    if (endpoint === path + '/access') return route.fulfill({ json: { mode: access } })
    if (endpoint === path + '/share') {
      if (route.request().method() === 'POST') settings = route.request().postDataJSON()
      if (route.request().method() === 'DELETE') {
        settings = null
        return route.fulfill({ status: 204 })
      }
      return settings
        ? route.fulfill({ json: { ...settings, share_url: path, is_expired: false } })
        : route.fulfill({ status: 404, json: { message: 'Share not found' } })
    }
    if (endpoint === '/user/info') return route.fulfill({ json: { teams: [team], username: 'owner' } })
    if (endpoint === `/${id}/session`) return route.fulfill({ json: { sessionId: 'agent-session', status: 'running' } })
    if (endpoint === `/${id}/messages`) {
      return route.fulfill({ json: { messages: [{
        jsonrpc: '2.0', method: 'session/update', params: {
          sessionId: 'agent-session',
          update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Shared conversation' } },
        },
      }] } })
    }
    if (endpoint === `/${id}/rpc`) {
      const payload = route.request().postDataJSON()
      expect(payload.method).toBe('session/prompt')
      sent = payload.params.prompt[0].text
      return route.fulfill({ json: { jsonrpc: '2.0', id: payload.id, result: {} } })
    }
    if (endpoint === '/search') return route.fulfill({ json: { sessions: [] } })
    return route.fulfill({ json: {} })
  })

  await page.goto(path)
  await expect(page).toHaveURL(new URL('/login', baseURL).href)
  await page.context().addCookies([{ name: 'agentapi_token', value: id, url: baseURL! }])
  await page.goto('/chats')
  await expect(page).toHaveURL(new URL(path, baseURL).href)
  const share = page.getByRole('button', { name: 'セッションを共有' })
  await share.click()
  const dialog = page.getByRole('dialog', { name: 'セッションを共有' })
  await dialog.getByLabel('公開先').selectOption(team)
  await dialog.getByRole('button', { name: '共有設定を保存' }).click()
  await expect(dialog.getByLabel('共有 URL')).toHaveValue(new URL(path, baseURL).href)
  expect(settings).toEqual({ mode: 'read_only', team_id: team })
  await dialog.getByRole('button', { name: '閉じる' }).click()
  await share.click()
  await expect(dialog.getByLabel('公開先')).toHaveValue(team)
  await expect(dialog.getByLabel('共有 URL')).toHaveValue(new URL(path, baseURL).href)
  await dialog.getByLabel('権限').selectOption('read_write')
  await dialog.getByRole('button', { name: '共有設定を保存' }).click()
  await expect.poll(() => settings).toEqual({ mode: 'read_write', team_id: team })
  await dialog.getByRole('button', { name: '閉じる' }).click()

  access = 'read_only'
  await page.goto(path)
  await expect(page.getByText('Shared conversation')).toBeVisible()
  await expect(page.getByRole('textbox', { name: 'メッセージ' })).toHaveCount(0)
  await expect(page).toHaveURL(new URL(path, baseURL).href)

  access = 'read_write'
  await page.reload()
  await page.getByRole('textbox', { name: 'メッセージ' }).fill('Hello from the recipient')
  await page.getByRole('button', { name: '送信', exact: true }).click()
  await expect.poll(() => sent).toBe('Hello from the recipient')
})
