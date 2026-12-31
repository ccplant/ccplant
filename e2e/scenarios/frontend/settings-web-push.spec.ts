import { expect, test } from '@playwright/test'

test('個人の通知設定で Web プッシュ通知の操作欄を切り替える @settings-web-push', async ({ page, baseURL }) => {
  const principal = 'web-push-fixture'
  await page.context().addCookies([{ name: 'agentapi_token', value: principal, url: new URL(baseURL!).origin }])
  await page.route('**/api/**', route => {
    const { pathname } = new URL(route.request().url())
    if (pathname.endsWith('/user/info')) {
      return route.fulfill({ json: { principal_id: principal, username: principal, teams: [] } })
    }
    if (pathname.endsWith('/settings/' + principal)) {
      return route.fulfill({ json: { name: principal, notification_channels: ['slack'] } })
    }
    return route.fulfill({ json: { addons: [] } })
  })

  await page.goto('/settings/personal/notifications')
  const web = page.getByRole('checkbox', { name: 'Web プッシュ通知' })
  const panel = page.getByRole('heading', { name: 'プッシュ通知', exact: true })
  await expect(web).not.toBeChecked()
  await web.check()
  await expect(panel).toBeVisible()
  await web.uncheck()
  await expect(panel).toHaveCount(0)
  await expect(page.getByRole('checkbox', { name: 'Slack DM' })).toBeChecked()
})
