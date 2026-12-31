import { expect, test } from '@playwright/test'

const team = 'acme/platform'
const teamURL = `/settings/team/${encodeURIComponent(team)}/pools`
const personalURL = '/settings/personal/pools'

test.beforeEach(async ({ page, baseURL }) => {
  await page.context().addCookies([{ name: 'agentapi_token', value: 'pools-fixture', url: baseURL! }])
  await page.route('**/api/v1/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/user/info')) {
      return route.fulfill({ json: {
        principal_id: 'pool-user', username: 'Pool User', teams: [team],
        is_admin: false,
      } })
    }
    if (path.endsWith('/settings/outsider')) {
      return route.fulfill({ status: 403, json: { message: 'Forbidden' } })
    }
    if (path.includes('/session-pools') || path.endsWith('/session-managers')) {
      return route.fulfill({ json: { session_pools: [], session_managers: [] } })
    }
    await route.fulfill({ json: {} })
  })
})

test('legacy pools restore scope without rewriting history or selecting outsiders @settings-pools-legacy', async ({ page }) => {
  const selected = () => page.evaluate(() => localStorage.getItem('agentapi_selected_team'))
  await page.goto('/pools')
  await expect(page).toHaveURL(personalURL)
  await expect(page.getByRole('tab', { name: 'Pool' })).toBeVisible()

  await page.goto(`/pools?team=${encodeURIComponent(team)}`)
  await expect(page).toHaveURL(teamURL)
  await expect(page.getByRole('heading', { name: 'チームの Session Pools' })).toBeVisible()
  expect(await selected()).toBe(team)
  await page.goBack()
  await expect(page).toHaveURL(personalURL)
  await expect(page.getByRole('tab', { name: 'Pool' })).toBeVisible()
  await page.goForward()
  await expect(page).toHaveURL(teamURL)

  await page.goto('/pools?team=outsider')
  await expect(page).toHaveURL('/settings/team/outsider/pools')
  await expect(page.getByText(/チーム設定を読み込めませんでした/)).toBeVisible()
  await expect(page.getByRole('heading', { name: 'チームの Session Pools' })).toHaveCount(0)
  expect(await selected()).toBe(team)
  await page.goto('/pools')
  await expect(page).toHaveURL(teamURL)
  await expect(page.getByRole('heading', { name: 'チームの Session Pools' })).toBeVisible()
})

test('pool settings preserve drafts and confirm scope changes @settings-pools-legacy', async ({ page }) => {
  await page.goto('/pools')
  await page.getByRole('link', { name: 'セッション', exact: true }).click()
  await page.locator('#auto-suspend-enabled').click()
  await page.getByRole('link', { name: 'プール' }).click()
  await expect(page.getByText(/未保存の変更が/)).toBeVisible()
  await page.getByRole('button', { name: /Pool User/ }).click()
  page.once('dialog', dialog => dialog.dismiss())
  await page.getByRole('option', { name: team }).click()
  await expect(page).toHaveURL(personalURL)
  await page.locator('a[href="/settings/personal/sessions"]').click()
  await expect(page.locator('#auto-suspend-timeout')).toBeEnabled()
})

test('admin pools stay independent @settings-pools-legacy', async ({ page }) => {
  await page.route('**/api/v1/user/info', route => route.fulfill({ json: { principal_id: 'admin', username: 'Admin', is_admin: true } }))
  await page.goto('/admin/pools')
  await expect(page.getByText(/クラスタ全体で管理します/)).toBeVisible()
  await expect(page).toHaveURL('/admin/pools')
})
