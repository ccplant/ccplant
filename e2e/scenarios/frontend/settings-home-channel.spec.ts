import { expect, test } from '@playwright/test'

test('Slack home linking obtains the member from DM instead of browser input @settings-home-channel', async ({ page }, testInfo) => {
  const principalID = 'home-channel-ui-e2e'
  let challengeBody: unknown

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
      await route.fulfill({ json: { name: principalID, slack_home_channel_enabled: false } })
      return
    }
    if (path.endsWith(`/credentials/${principalID}`)) {
      await route.fulfill({ status: 404, json: { message: 'not found' } })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto('/settings/personal/home-channel')
  await expect(page.getByRole('heading', { name: 'ホームチャンネル' })).toBeVisible()
  await expect(page.getByText('User IDを入力する必要はありません。')).toBeVisible()
  await expect(page.locator('input[type="text"]')).toHaveCount(0)

  await page.getByRole('button', { name: 'Slackとの紐付けを開始' }).click()
  await expect.poll(() => challengeBody).toEqual({})
  await expect(page.getByText('link ABCD-EFGH-IJKL-MNOP')).toBeVisible()
  await expect(page.getByText(/Workspace: T_MANAGED/)).toBeVisible()
})
