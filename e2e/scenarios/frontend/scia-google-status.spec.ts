import { expect, test } from '@playwright/test'

test('Google connection controls use the SCIA list @scia-google-status', async ({ page, baseURL }) => {
  await page.context().addCookies([
    { name: 'agentapi_token', value: 'scia-fixture', url: new URL(baseURL!).origin },
  ])
  let enabled = false
  let connected = false
  let legacyRequests = 0
  await page.route('**/api/**', route => {
    const { pathname } = new URL(route.request().url())
    if (pathname.endsWith('/user/info')) {
      return route.fulfill({ json: { principal_id: 'scia-test', username: 'SCIA', teams: [] } })
    }
    if (pathname.endsWith('/integrations/google-oauth/status')) legacyRequests++
    if (pathname.endsWith('/integrations')) {
      const google = { id: 'google', name: 'Google', provider: 'google', credential_id: 'test.google', released: true, connected, scopes: [], start_url: '/oauth/google/start' }
      return route.fulfill({ json: { enabled, health_ok: enabled, integrations: enabled ? [google] : null } })
    }
    return route.fulfill({ json: { addons: [], storages: [], sessions: [] } })
  })

  await page.goto('/settings/personal/integrations')
  await expect(page.getByText('No SaaS integrations are available.')).toBeVisible()
  const revoke = page.getByRole('button', { name: 'Revoke Google' })
  enabled = true
  await page.reload()
  await expect(page.getByRole('button', { name: 'Connect Google' })).toBeEnabled()
  await expect(revoke).toHaveCount(0)
  connected = true
  await page.reload()
  await expect(page.getByRole('button', { name: 'Reconnect' })).toBeEnabled()
  await expect(revoke).toBeEnabled()
  expect(legacyRequests).toBe(0)
})
