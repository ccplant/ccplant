import { expect, test } from '@playwright/test'

test('Slack linking obtains the member from DM and enables personal sessions without another toggle @settings-home-channel', async ({ page }, testInfo) => {
  const principalID = 'home-channel-ui-e2e'
  let challengeBody: unknown
  let linked = false

  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'home-channel-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/**', async route => {
    const requestURL = new URL(route.request().url())
    const path = requestURL.pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: principalID, username: principalID, teams: [], team_principals: [] } })
      return
    }
    if (path.endsWith(`/settings/${principalID}/slack-identity/challenge`)) {
      challengeBody = route.request().postDataJSON()
      await route.fulfill({ status: 202, json: { code: 'ABCD-EFGH-IJKL-MNOP', workspace_id: 'T_MANAGED', expires_in_seconds: 600 } })
      return
    }
    if (path.endsWith(`/settings/${principalID}`)) {
      await route.fulfill({
        json: linked
          ? { name: principalID, slack_home_channel_enabled: true, slack_identity: { connection_id: 'managed', workspace_id: 'T_MANAGED', member_id: 'U_FROM_SLACK', assurance: 'dm_verified' } }
          : { name: principalID, slack_home_channel_enabled: false },
      })
      return
    }
    if (path.endsWith(`/credentials/${principalID}`)) {
      await route.fulfill({ status: 404, json: { message: 'not found' } })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto('/settings/personal/home-channel')
  await expect(page.locator('section').getByRole('heading', { name: 'Slack連携' })).toBeVisible()
  await expect(page.getByText('User IDを入力する必要はありません。')).toBeVisible()
  await expect(page.locator('input[type="text"]')).toHaveCount(0)

  await page.getByRole('button', { name: 'Slackとの紐付けを開始' }).click()
  await expect.poll(() => challengeBody).toEqual({})
  await expect(page.getByText('link ABCD-EFGH-IJKL-MNOP')).toBeVisible()
  await expect(page.getByText(/Workspace: T_MANAGED/)).toBeVisible()

  linked = true
  await expect(page.getByText('本人確認済み')).toBeVisible({ timeout: 5_000 })
  await expect(page.getByText(/botへのDM直下の投稿で個人セッションを作り/)).toBeVisible()
  await expect(page.getByText('個人セッションの操作を許可')).toHaveCount(0)
  await expect(page.locator('input[type="checkbox"]')).toHaveCount(0)
})
