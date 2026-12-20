import { expect, test } from '@playwright/test'

test('selects compatible API secrets independently for each provider @profile-compatible-api-secret-selection', async ({ page }, testInfo) => {
  const owner = 'gateway-ui-e2e'
  const profileID = 'gateway-profile'
  const tagged = (id: string, name: string) => ({ id, name, tags: ['compatible-api-settings'], keys: ['base_url', 'api_key'], version: 1 })
  let config: Record<string, unknown> = {}
  const secretRequests: unknown[] = []
  const profileRequests: string[] = []
  const newSecret = { ...tagged('new-pi', 'Gateway profile Pi 互換 API'), keys: ['pi_base_url', 'pi_api_key', 'pi_endpoint_path'] }
  const profile = { id: profileID, name: 'Gateway profile', scope: 'user', created_at: '', updated_at: '' }

  await page.context().addCookies([{ name: 'agentapi_token', value: 'gateway-ui-fixture', url: new URL(String(testInfo.project.use.baseURL)).origin }])
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: owner, username: owner, teams: [], team_principals: [] } })
    } else if (path.endsWith('/settings/' + owner + '/secrets')) {
      if (request.method() === 'POST') {
        secretRequests.push(request.postDataJSON())
        await route.fulfill({ status: 201, json: newSecret })
        return
      }
      await route.fulfill({ json: { secrets: [
        tagged('codex', 'Codex gateway'),
        ...(secretRequests.length ? [newSecret] : []),
        { id: 'unrelated', name: 'Unrelated token', tags: [], keys: ['token'], version: 1 },
      ] } })
    } else if (path.endsWith('/session-profiles/' + profileID)) {
      if (request.method() === 'PUT') {
        profileRequests.push(request.postData() ?? '')
        if (profileRequests.length === 1) {
          await route.fulfill({ status: 500, json: { message: 'E2E profile save failure' } })
          return
        }
        config = request.postDataJSON().config
      }
      await route.fulfill({ json: { ...profile, config } })
    } else {
      await route.fulfill({ json: {} })
    }
  })

  const url = '/session-profiles/' + profileID + '?section=authentication'
  await page.goto(url)
  const codexMode = page.getByLabel('Codex の認証方法')
  const claudeMode = page.getByLabel('Claude Code の認証方法')
  const codexSecret = page.getByLabel('Codex の互換 API シークレット')
  const claudeSecret = page.getByLabel('Claude Code の互換 API シークレット')
  const piSecret = page.getByLabel('Pi の互換 API シークレット')
  const save = page.getByRole('button', { name: '保存', exact: true })

  await expect(codexSecret).toHaveCount(0)
  await codexMode.selectOption('openai_compatible')
  await claudeMode.selectOption('bedrock')
  await expect(codexSecret.locator('option', { hasText: 'Unrelated token' })).toHaveCount(0)
  await expect(codexSecret.locator('option[value=""]')).toBeDisabled()
  await expect(codexSecret.locator('option', { hasText: 'シークレットを使わない' })).toHaveCount(0)
  await codexSecret.selectOption('codex')
  await expect(piSecret).toHaveCount(0)
  await page.getByLabel('Pi で互換 API を使う').check()
  await piSecret.selectOption({ label: 'シークレットを新規作成' })
  await page.getByLabel('Pi Base URL').fill('https://pi.example')
  await page.getByLabel('Pi API キー').fill('e2e-pi-fixture-key')
  await page.getByLabel('Pi API パス').fill('/v1/chat/completions')
  await expect(claudeSecret).toHaveCount(0)
  await save.click()
  await expect(piSecret).toHaveValue('new-pi')
  await expect(save).toBeEnabled()
  await save.click()
  await expect.poll(() => config.compatible_api_secret_ids).toEqual({ codex: 'codex', pi: 'new-pi' })
  expect(secretRequests).toEqual([{
    name: newSecret.name,
    tags: newSecret.tags,
    values: {
      pi_base_url: 'https://pi.example', pi_api_key: 'e2e-pi-fixture-key', pi_endpoint_path: '/v1/chat/completions',
    },
  }])
  for (const request of profileRequests) expect(request).not.toContain('e2e-pi-fixture-key')
  expect(config.params).toMatchObject({ codex_auth_mode: 'openai_compatible', claude_auth_mode: 'bedrock' })

  await page.goto(url)
  await expect(codexSecret).toHaveValue('codex')
  await expect(piSecret).toHaveValue('new-pi')
  await expect(claudeMode).toHaveValue('bedrock')
  await codexMode.selectOption('auth_json')
  await expect(codexSecret).toHaveCount(0)
  await save.click()
  await expect.poll(() => config.compatible_api_secret_ids).toEqual({ pi: 'new-pi' })
  expect(config.params).toMatchObject({ codex_auth_mode: 'auth_json', claude_auth_mode: 'bedrock' })
})
