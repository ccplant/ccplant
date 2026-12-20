import { expect, test } from '@playwright/test'

test('creates a tagged gateway secret and retries saving the profile by reference @profile-compatible-api-secret-create', async ({ page }, testInfo) => {
  const owner = 'gateway-ui-e2e'
  const profileID = 'gateway-profile'
  const secretID = 'sec_gateway'
  const apiKey = 'e2e-fixture-api-key'
  const profile = { id: profileID, name: 'Gateway profile', scope: 'user', created_at: '', updated_at: '', config: {} }
  const secret = { id: secretID, name: 'Gateway profile 互換 API', tags: ['compatible-api-settings'], keys: ['base_url', 'api_key', 'pi_endpoint_path'], version: 1 }
  const secretRequests: unknown[] = []
  const profileRequests: string[] = []

  await page.context().addCookies([{ name: 'agentapi_token', value: 'gateway-ui-fixture', url: new URL(String(testInfo.project.use.baseURL)).origin }])
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: owner, username: owner, teams: [], team_principals: [] } })
    } else if (path.endsWith('/settings/' + owner + '/secrets')) {
      if (request.method() === 'POST') {
        secretRequests.push(request.postDataJSON())
        await route.fulfill({ status: 201, json: secret })
      } else {
        await route.fulfill({ json: { secrets: secretRequests.length ? [secret] : [] } })
      }
    } else if (path.endsWith('/session-profiles/' + profileID)) {
      if (request.method() === 'PUT') {
        profileRequests.push(request.postData() ?? '')
        if (profileRequests.length === 1) {
          await route.fulfill({ status: 500, json: { message: 'E2E profile save failure' } })
        } else {
          await route.fulfill({ json: { ...profile, config: { compatible_api_secret_id: secretID } } })
        }
      } else {
        await route.fulfill({ json: profile })
      }
    } else {
      await route.fulfill({ json: {} })
    }
  })

  await page.goto('/session-profiles/' + profileID + '?section=authentication')
  const selection = page.getByLabel('互換 API 設定のシークレット')
  await selection.selectOption({ label: 'シークレットを新規登録' })
  await page.getByLabel('共通ベース URL').fill('https://gateway.example')
  await page.getByLabel('共通 API キー').fill(apiKey)
  await page.getByLabel('Pi API パス').fill('/v1/chat/completions')
  const save = page.getByRole('button', { name: '保存', exact: true })
  await save.click()
  await expect(selection).toHaveValue(secretID)
  await expect(page.getByLabel('共通 API キー')).toHaveCount(0)
  await expect(save).toBeEnabled()
  await save.click()
  await expect.poll(() => profileRequests.length).toBe(2)
  expect(secretRequests).toEqual([{
    name: secret.name,
    tags: secret.tags,
    values: { base_url: 'https://gateway.example', api_key: apiKey, pi_endpoint_path: '/v1/chat/completions' },
  }])
  for (const request of profileRequests) {
    expect(JSON.parse(request).config.compatible_api_secret_id).toBe(secretID)
    expect(request).not.toContain(apiKey)
  }
})
