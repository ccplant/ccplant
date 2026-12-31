import { expect, test } from '@playwright/test'

test('agent bookmarks open personal settings without affecting team or admin routes @settings-agents-navigation', async ({ page, baseURL }) => {
  const team = 'acme/platform'
  const legacyRequests: string[] = []
  await page.context().addCookies([
    { name: 'agentapi_token', value: 'agents-navigation-fixture', url: new URL(baseURL!).origin },
  ])
  await page.route('**/api/**', async route => {
    const { pathname } = new URL(route.request().url())
    if (pathname.endsWith('/agents')) legacyRequests.push(pathname)
    if (pathname.endsWith('/user/info')) {
      return route.fulfill({ json: { principal_id: 'agents-e2e', username: 'Admin', is_admin: true, teams: [team] } })
    }
    return route.fulfill({ json: { addons: [], sessions: [], storages: [] } })
  })

  await page.goto('/agents?source=bookmark')
  await expect(page).toHaveURL('/settings/personal/agents?source=bookmark')
  await expect(page.getByText(/パーソナルセッションでエージェント/)).toBeVisible()

  const teamPath = '/settings/team/' + encodeURIComponent(team) + '/agents'
  await page.goto(teamPath)
  await expect(page).toHaveURL(teamPath)
  await expect(page.getByText(/チームのセッションでエージェント/)).toBeVisible()

  await page.goto('/admin/agents')
  await expect(page).toHaveURL('/admin/agents')
  await expect(page.getByRole('heading', { name: 'AI・Agent', exact: true })).toBeVisible()
  expect(legacyRequests).toEqual([])
})
