import { expect, test } from '@playwright/test'

test('admin saves a pending organization on a GitHub App user connection @github-app-user-organizations', async ({ page, baseURL }) => {
  await page.context().addCookies([{ name: 'agentapi_token', value: 'github-connection-e2e-fixture', url: baseURL! }])
  await page.route('**/api/v1/user/info', route => route.fulfill({ json: { username: 'admin', teams: [], is_admin: true } }))

  let connection: Record<string, unknown> | undefined
  const conflict = 'organization "assigned-org" is already assigned to connection "Existing connection"'
  await page.route('**/api/v1/admin/github-connections**', route => {
    const request = route.request()
    if (request.method() === 'GET') {
      return route.fulfill({ json: { connections: connection ? [connection] : [] } })
    }
    const { oauth_client_secret, ...settings } = request.postDataJSON()
    if (settings.organizations?.includes('assigned-org')) {
      return route.fulfill({ status: 409, json: { message: conflict } })
    }
    connection = { ...connection, ...settings, id: 'fixture', secret_configured: !!oauth_client_secret || connection?.secret_configured }
    return route.fulfill({ status: request.method() === 'POST' ? 201 : 200, json: connection })
  })

  await page.goto('/admin/github-connections')
  await page.getByRole('button', { name: '追加', exact: true }).click()
  await page.getByLabel('名前', { exact: true }).fill('GitHub App fixture')
  await page.getByLabel('ユーザー認証方式').selectOption('github_app_user')
  await page.getByLabel('OAuth Client ID').fill('fixture-client')
  await page.getByLabel('OAuth Client Secret', { exact: true }).fill('fixture-secret')

  const organization = page.getByLabel('対象organizationを追加')
  const save = page.getByRole('button', { name: '保存', exact: true })
  await organization.fill('first-org')
  await save.evaluate((button: HTMLButtonElement) => button.click())
  await expect(page.getByRole('heading', { name: 'GitHub App fixture' })).toBeVisible()
  expect(connection).toMatchObject({ auth_type: 'github_app_user', organizations: ['first-org'] })
  await expect(page.getByText('first-org', { exact: true })).toBeVisible()

  await page.getByRole('button', { name: '編集', exact: true }).click()
  await organization.fill('assigned-org')
  await save.evaluate((button: HTMLButtonElement) => button.click())
  await expect(page.getByText(conflict, { exact: true })).toBeVisible()

  await organization.fill('second-org')
  await page.getByLabel('接続のテストモード').check()
  await save.evaluate((button: HTMLButtonElement) => button.click())
  await expect(page.getByRole('heading', { name: 'Connectionを編集' })).toBeHidden()
  expect(connection).toMatchObject({ organizations: ['first-org', 'second-org'], test_mode: true })
  await expect(page.getByText('second-org', { exact: true })).toBeVisible()
})

test('test login stays on the login page @github-app-user-organizations', async ({ page }) => {
  await page.route('**/api/auth/status', route => route.fulfill({ json: { authenticated: false } }))
  await page.route('**/api/auth/github/connections', route => route.fulfill({
    json: { connections: [{ id: 'fixture', name: 'GHES fixture', test_mode: true }] },
  }))
  await page.route('**/api/auth/github/authorize', route => {
    expect(route.request().postDataJSON()).toMatchObject({ connection_id: 'fixture' })
    return route.fulfill({ json: { test_mode: true } })
  })
  await page.goto('/login')
  await page.getByRole('button', { name: 'GHES fixture でテストログイン' }).click()
  await expect(page.getByRole('status').filter({ hasText: 'GitHubのテストログインを完了しました' })).toBeVisible()
  await expect(page).toHaveURL(/\/login$/)
  expect(await page.context().cookies()).not.toEqual(expect.arrayContaining([expect.objectContaining({ name: 'agentapi_token' })]))
})
