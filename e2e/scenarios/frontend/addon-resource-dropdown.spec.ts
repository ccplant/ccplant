import { expect, test } from '@playwright/test'

test('resource dropdown groups catalog addons @addon-resource-dropdown', async ({ page }, testInfo) => {
  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'addon-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/addon-catalog', route => route.fulfill({
    json: {
      addons: [
        { name: 'xxx', display_name: 'xxx', ui_origin: 'https://xxx.example.test', entry_url: '/addons/xxx', access: 'authenticated', capabilities: [] },
        { name: 'yyy', display_name: 'yyy', ui_origin: 'https://yyy.example.test', entry_url: '/addons/yyy', access: 'authenticated', capabilities: [] },
        { name: 'zzz', display_name: 'zzz', ui_origin: 'https://zzz.example.test', entry_url: '/addons/zzz', access: 'authenticated', capabilities: [] },
      ],
    },
  }))

  await page.route('**/api/v1/team-addons*', route => route.fulfill({ json: { addons: [] } }))
  await page.route('**/api/v1/user/info', route => route.fulfill({ json: { username: 'fixture', teams: [] } }))
  await page.route('**/api/user/info', route => route.fulfill({ json: { proxy: { teams: [], team_principals: [], repositories: [] } } }))
  await page.goto('/addons')
  await page.getByRole('button', { name: /Addons/ }).first().click()

  const separator = page.getByRole('separator', { name: 'addons' }).first()
  await expect(separator).toHaveText('addons')
  const menu = separator.locator('..')
  await expect(menu.getByRole('link', { name: 'xxx', exact: true })).toHaveAttribute('href', '/addons/xxx')
  await expect(menu.getByRole('link', { name: 'yyy', exact: true })).toHaveAttribute('href', '/addons/yyy')
  await expect(menu.getByRole('link', { name: 'zzz', exact: true })).toHaveAttribute('href', '/addons/zzz')
})
