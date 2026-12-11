import { expect, test } from '@playwright/test'

test('pool settings keep the settings sidebar and selected team scope @settings-pools-scope', async ({ page }, testInfo) => {
  const principalID = 'pool-ui-e2e'
  const teamID = 'acme/platform'
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin

  await page.context().addCookies([{ name: 'agentapi_token', value: 'pool-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/**', async route => {
    const path = new URL(route.request().url()).pathname

    if (path.endsWith('/user/info')) {
      await route.fulfill({
        json: {
          principal_id: principalID,
          username: 'Pool E2E User',
          teams: [teamID],
          team_principals: [{ team_id: teamID, name: 'Platform Team' }],
        },
      })
      return
    }
    if (path.endsWith(`/settings/${encodeURIComponent(teamID)}`)) {
      await route.fulfill({ json: {} })
      return
    }
    if (path.endsWith(`/credentials/${encodeURIComponent(teamID)}`)) {
      await route.fulfill({ status: 404, json: { message: 'not found' } })
      return
    }
    if (path.endsWith('/session-managers')) {
      await route.fulfill({ json: { session_managers: [] } })
      return
    }
    if (path.endsWith('/session-pools/status')) {
      await route.fulfill({ json: { session_pools: [], session_managers: [] } })
      return
    }
    if (path.endsWith('/session-pools')) {
      await route.fulfill({ json: { session_pools: [] } })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto(`/settings/team/${encodeURIComponent(teamID)}/sessions`)
  await expect(page.getByRole('heading', { name: 'セッション' })).toBeVisible()
  await expect(page.getByRole('button', { name: /Platform Team/ })).toBeVisible()

  await page.getByRole('link', { name: 'プール' }).click()

  await expect(page).toHaveURL(`/settings/team/${encodeURIComponent(teamID)}/pools`)
  await expect(page.getByRole('button', { name: /Platform Team/ })).toBeVisible()
  await expect(page.getByRole('link', { name: 'プール' })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('heading', { name: 'チームの Session Pools' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'セッション' })).toBeVisible()
})
