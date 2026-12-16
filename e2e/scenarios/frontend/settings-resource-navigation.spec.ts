import { expect, test } from '@playwright/test'

const settingsPages = [
  { label: 'Usage', slug: 'usage' },
  { label: 'Sandbox', slug: 'sandbox-policies' },
  { label: 'Integrations', slug: 'integrations' },
]

test('moved pages open from desktop and mobile settings @settings-resource-navigation', async ({ page, baseURL }) => {
  const teamID = 'acme/platform'
  await page.context().addCookies([
    { name: 'agentapi_token', value: 'settings-navigation-fixture', url: new URL(baseURL!).origin },
  ])
  await page.route('**/api/**', async route => {
    const { pathname } = new URL(route.request().url())
    if (pathname.endsWith('/user/info')) {
      return route.fulfill({ json: { principal_id: 'settings-e2e', username: 'Settings User', teams: [teamID] } })
    }
    if (pathname.endsWith('/usage')) return route.fulfill({ json: { events: 0 } })
    if (pathname.endsWith('/sandbox-policies')) return route.fulfill({ json: { sandbox_policies: [] } })
    if (pathname.endsWith('/integrations')) return route.fulfill({ json: { enabled: true, integrations: [] } })
    return route.fulfill({ json: { addons: [], storages: [], sessions: [] } })
  })

  for (const viewport of [{ width: 1280, height: 900 }, { width: 390, height: 844 }]) {
    const mobile = viewport.width < 768
    await page.setViewportSize(viewport)
    await page.goto('/storages')
    const resourceNavigation = mobile
      ? page.locator('.sticky')
      : page.getByRole('complementary', { name: 'Storage' })
    await resourceNavigation.getByRole('button', { name: 'Storage', exact: true }).click()
    await expect(resourceNavigation.getByRole('link', { name: 'Sessions', exact: true })).toBeVisible()
    for (const { label } of settingsPages) {
      await expect(resourceNavigation.getByRole('link', { name: label, exact: true })).toHaveCount(0)
    }
    await page.getByRole('button', { name: 'メニュー', exact: true }).click()
    await page.getByRole('menuitem', { name: /アカウント設定/ }).click()

    for (const { label, slug } of settingsPages) {
      if (mobile) await page.getByRole('button', { name: '設定メニューを開く' }).click()
      await page.getByRole('link', { name: label, exact: true }).click()
      await expect(page).toHaveURL('/settings/personal/' + slug)
      await expect(page.getByRole('heading', { name: label, exact: true })).toBeVisible()
    }
  }

  await page.setViewportSize({ width: 1280, height: 900 })
  const teamPath = '/settings/team/' + encodeURIComponent(teamID)
  await page.goto(teamPath + '/sessions')
  const usageRequest = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname.endsWith('/api/v1/usage') && url.searchParams.get('team_id') === teamID
  })
  await page.getByRole('link', { name: 'Usage', exact: true }).click()
  await usageRequest
  await expect(page).toHaveURL(teamPath + '/usage')

  const sandboxRequest = page.waitForRequest(request => {
    const url = new URL(request.url())
    return url.pathname.endsWith('/api/v1/sandbox-policies')
      && url.searchParams.get('scope') === 'team'
      && url.searchParams.get('team_id') === teamID
  })
  await page.getByRole('link', { name: 'Sandbox', exact: true }).click()
  await sandboxRequest
  await expect(page).toHaveURL(teamPath + '/sandbox-policies')
  await expect(page.getByRole('link', { name: 'Integrations', exact: true })).toHaveCount(0)

  for (const { slug } of settingsPages) {
    const response = await page.goto('/' + slug + '?source=bookmark')
    expect(new URL(response!.url()).searchParams.get('source')).toBe('bookmark')
    await expect(page).toHaveURL('/settings/personal/' + slug + '?source=bookmark')
  }
  const callback = await page.goto('/integrations?integration_connected=google')
  expect(new URL(callback!.url()).searchParams.get('integration_connected')).toBe('google')
  await expect(page.getByText('google 連携が完了しました')).toBeVisible()
  await expect(page).toHaveURL('/settings/personal/integrations')
})
