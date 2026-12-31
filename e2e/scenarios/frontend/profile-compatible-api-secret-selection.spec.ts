import { expect, test } from '@playwright/test'

test('reuses one compatible API secret while selecting providers independently @profile-compatible-api-secret-selection', async ({ page }, testInfo) => {
  const owner = 'gateway-ui-e2e'
  const profileID = 'gateway-profile'
  const tagged = (id: string, name: string) => ({ id, name, tags: ['compatible-api-settings'], keys: ['base_url', 'api_key'], version: 1 })
  let config: Record<string, unknown> = {}
  const secretRequests: unknown[] = []
  const profileRequests: string[] = []
  const newSecret = tagged('shared', 'Shared gateway')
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
        { ...tagged('legacy-codex', 'Legacy Codex gateway'), keys: ['codex_base_url', 'codex_api_key'] },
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
  await expect(claudeSecret).toHaveCount(0)
  await expect(piSecret).toHaveCount(0)

  await page.getByRole('button', { name: '互換 API シークレットを新規作成' }).click()
  const dialog = page.getByRole('dialog', { name: '互換 API シークレットを新規作成' })
  await expect(dialog.getByLabel('対象エージェント')).toHaveCount(0)
  await dialog.getByLabel('シークレット名（任意）').fill(newSecret.name)
  await dialog.getByLabel('Base URL', { exact: true }).fill('https://gateway.example/v1')
  await dialog.getByLabel('API キー', { exact: true }).fill('e2e-shared-fixture-key')
  await dialog.getByText('エージェント別の API パス（任意）').click()
  await dialog.getByLabel('Codex API パス').fill('/custom/responses')
  await dialog.getByLabel('Claude Code API パス').fill('/custom/messages')
  await dialog.getByRole('button', { name: 'シークレットを作成' }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByRole('status')).toContainText('「Shared gateway」を作成しました。')
  expect(profileRequests).toHaveLength(0)
  expect(secretRequests).toEqual([{
    name: newSecret.name,
    tags: newSecret.tags,
    values: {
      base_url: 'https://gateway.example/v1', api_key: 'e2e-shared-fixture-key',
      codex_endpoint_path: '/custom/responses', claude_endpoint_path: '/custom/messages',
    },
  }])

  await codexMode.selectOption('openai_compatible')
  await expect(codexSecret.locator('option', { hasText: 'Unrelated token' })).toHaveCount(0)
  await expect(codexSecret.locator('option', { hasText: newSecret.name })).toHaveCount(1)
  await expect(codexSecret.locator('option[value=""]')).toBeDisabled()
  await codexSecret.selectOption('shared')
  await save.click()
  await expect.poll(() => profileRequests.length).toBe(1)
  await expect(save).toBeEnabled()
  await save.click()
  await expect.poll(() => config.compatible_api_secret_ids).toEqual({ codex: 'shared' })

  await claudeMode.selectOption('anthropic_compatible')
  await expect(claudeSecret).toHaveValue('')
  await expect(claudeSecret.locator('option[value="legacy-codex"]')).toHaveText('Legacy Codex gateway')
  await claudeSecret.selectOption('shared')
  await page.getByLabel('Codex のデフォルトモデル').fill('codex-fixture-model')
  await page.getByLabel('Claude Code のデフォルトモデル').fill('claude-fixture-model')
  await page.getByLabel('Pi で互換 API を使う').check()
  await piSecret.selectOption('shared')
  await page.getByLabel('Pi のデフォルトモデル').fill('pi-fixture-model')
  await save.click()
  await expect.poll(() => config.compatible_api_secret_ids).toEqual({ codex: 'shared', claude: 'shared', pi: 'shared' })
  expect(config.params).toMatchObject({
    codex_default_models: { openai_compatible: 'codex-fixture-model' },
    claude_default_models: { anthropic_compatible: 'claude-fixture-model' },
    pi_default_model: 'pi-fixture-model',
  })

  await page.goto(url)
  await expect(page.getByLabel('Codex のデフォルトモデル')).toHaveValue('codex-fixture-model')
  await expect(page.getByLabel('Claude Code のデフォルトモデル')).toHaveValue('claude-fixture-model')
  await expect(page.getByLabel('Pi のデフォルトモデル')).toHaveValue('pi-fixture-model')

  await codexMode.selectOption('auth_json')
  await page.getByLabel('Pi で互換 API を使う').uncheck()
  await save.click()
  await expect.poll(() => config.compatible_api_secret_ids).toEqual({ claude: 'shared' })
  expect(config.params).toMatchObject({ codex_auth_mode: 'auth_json', claude_auth_mode: 'anthropic_compatible' })
  expect(secretRequests).toHaveLength(1)
  for (const request of profileRequests) expect(request).not.toContain('e2e-shared-fixture-key')

  await page.goto(url)
  await expect(codexMode).toHaveValue('auth_json')
  await expect(claudeSecret).toHaveValue('shared')
  await expect(piSecret).toHaveCount(0)
})
