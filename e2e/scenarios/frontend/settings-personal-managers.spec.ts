import { expect, test } from '@playwright/test'

test('personal pool managers retain heartbeat and token actions @settings-personal-managers', async ({ page, baseURL }) => {
  const principal = 'personal-manager-user'
  const manager = { id: 'manager-1', name: 'Personal worker' }
  await page.context().addCookies([{ name: 'agentapi_token', value: 'fixture', url: new URL(baseURL!).origin }])
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path.endsWith('/user/info')) {
      return route.fulfill({ json: { principal_id: principal, username: principal, teams: [] } })
    }
    if (path.endsWith(`/settings/${principal}`)) {
      return route.fulfill({ json: { external_session_managers: [{ ...manager, last_heartbeat_at: new Date().toISOString() }] } })
    }
    if (path.endsWith('/session-pools')) return route.fulfill({ json: { session_pools: [] } })
    if (request.method() === 'POST' && path.endsWith(`/session-managers/${manager.id}/registration-token`)) {
      return route.fulfill({ json: { registration_token: 'rotated-fixture' } })
    }
    if (request.method() === 'POST' && path.endsWith('/session-managers/registration-tokens')) {
      const body = request.postDataJSON()
      expect(body.scope).toBe('user')
      expect(body).not.toHaveProperty('team_id')
      return route.fulfill({ status: 201, json: {
        manager: { id: 'manager-2' }, registration_token: 'new-fixture', expires_at: '2035-01-01T00:00:00Z',
      } })
    }
    return route.fulfill({ json: {} })
  })

  await page.goto('/settings/personal/pools')
  await page.getByRole('tab', { name: 'Manager' }).click()
  await expect(page.getByText(manager.name)).toBeVisible()
  await expect(page.getByText('Heartbeat 正常')).toBeVisible()
  await expect(page.getByRole('button', { name: '運用管理' })).toHaveCount(0)
  await page.getByRole('button', { name: '再発行', exact: true }).click()
  await expect(page.getByText('rotated-fixture', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '追加', exact: true }).click()
  await page.getByRole('button', { name: '登録トークンを発行' }).click()
  await expect(page.getByText('new-fixture', { exact: true })).toBeVisible()
})
