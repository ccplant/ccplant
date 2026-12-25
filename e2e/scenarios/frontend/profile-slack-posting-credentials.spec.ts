import { expect, test } from '@playwright/test'

test('profile selects Slackbots and creates a token secret @profile-slack-posting-credentials', async ({ page }, testInfo) => {
  const origin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'profile-slack-e2e', url: origin }])
  const token = 'xoxb-profile-slack-e2e'
  const secret = { id: 'slack-secret', name: 'Release bot', keys: ['bot_token'], tags: ['slack-bot-token'], version: 1 }
  let storedSecrets: typeof secret[] = []
  let profile = { id: 'profile-slack', name: 'Release', scope: 'user', version: 1, config: {} }
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const { pathname } = new URL(request.url())
    if (pathname.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: 'slack-e2e', username: 'slack-e2e', teams: [], team_principals: [] } })
    } else if (pathname.endsWith('/slackbots')) {
      await route.fulfill({ json: [{ id: 'registered', name: 'Registered bot', status: 'active' }] })
    } else if (pathname.endsWith('/settings/slack-e2e/secrets')) {
      if (request.method() === 'POST') {
        expect(request.postDataJSON()).toEqual({
          name: secret.name, tags: secret.tags, values: { bot_token: token },
        })
        storedSecrets = [secret]
        await route.fulfill({ status: 201, json: secret })
      } else {
        await route.fulfill({ json: { secrets: storedSecrets } })
      }
    } else if (pathname.endsWith('/session-profiles/profile-slack')) {
      if (request.method() === 'PUT') {
        const body = request.postDataJSON()
        expect(JSON.stringify(body)).not.toContain(token)
        profile = { ...profile, config: body.config, version: profile.version + 1 }
      }
      await route.fulfill({ json: profile })
    } else {
      await route.fulfill({ json: {} })
    }
  })

  await page.goto('/session-profiles/profile-slack?section=authentication')
  const bots = page.getByLabel('Slackbot', { exact: true })
  await expect(bots.getByRole('option', { name: 'Registered bot' })).toBeAttached()
  await bots.selectOption({ label: 'サーバーのデフォルト Slackbot' })
  await page.getByLabel('投稿を許可するチャンネル ID', { exact: false }).fill('C0123')
  const save = () => page.getByRole('button', { name: '保存', exact: true }).click()
  await save()
  await expect.poll(() => profile.config).toMatchObject({
    slack_posting: { slackbot_id: 'default', allowed_channel_ids: ['C0123'] },
  })

  await page.getByRole('button', { name: 'Slackbot トークンのシークレットを新規作成' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('シークレット名（任意）').fill(secret.name)
  const tokenInput = dialog.getByLabel('Slack Bot User OAuth Token')
  await expect(tokenInput).toHaveAttribute('type', 'password')
  await tokenInput.fill(token)
  await dialog.getByRole('button', { name: 'シークレットを作成' }).click()
  await expect(bots).toHaveValue('secret:slack-secret')
  await save()
  await expect.poll(() => profile.config).toMatchObject({
    slack_posting: { secret_id: 'slack-secret', allowed_channel_ids: ['C0123'] },
  })
  await page.reload()
  await expect(bots).toHaveValue('secret:slack-secret')
})
