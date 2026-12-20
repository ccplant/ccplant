import { expect, test } from '@playwright/test'

test('migrates a saved profile connection from the authentication section @profile-compatible-api-secret-migration', async ({ page }, testInfo) => {
  const id = 'legacy-gateway'
  const owner = 'migration-fixture'
  const params = { codex_auth_mode: 'openai_compatible' }
  const profile = { id, name: 'Legacy gateway', scope: 'user', created_at: '', updated_at: '' }
  const legacy = {
    ...profile, version: 5,
    config: {
      params,
      codex_connection: {
        mode: 'openai_compatible', authentication: 'api_key', has_api_key: true,
        base_url: 'https://legacy.example', endpoint_path: '/legacy-responses', model: 'fixture-model',
      },
    },
  }
  const secret = {
    id: 'sec_migrated', name: 'Migrated gateway', tags: ['compatible-api-settings'],
    keys: ['base_url', 'api_key'], version: 1,
  }
  const migrated = { ...profile, version: 6, config: { params, compatible_api_secret_ids: { codex: secret.id } } }
  const writes: Array<{
    migrate_compatible_api?: string[]
    migration_base_version?: number
    migration_secret_names?: Record<string, string>
    config: Record<string, unknown>
  }> = []
  let saved = false

  await page.context().addCookies([{ name: 'agentapi_token', value: 'migration-fixture', url: new URL(String(testInfo.project.use.baseURL)).origin }])
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: owner, username: owner, teams: [], team_principals: [] } })
    } else if (path.endsWith('/settings/' + owner + '/secrets')) {
      await route.fulfill({ json: { secrets: saved ? [secret] : [] } })
    } else if (path.endsWith('/session-profiles/' + id)) {
      if (request.method() === 'PUT') {
        writes.push(request.postDataJSON())
        saved = Boolean(writes.at(-1)?.migrate_compatible_api?.length)
      }
      await route.fulfill({ json: saved ? migrated : legacy })
    } else {
      await route.fulfill({ json: {} })
    }
  })

  const url = '/session-profiles/' + id + '?section=authentication'
  await page.goto(url)
  const select = page.getByLabel('Codex の互換 API シークレット')
  const save = page.getByRole('button', { name: '保存', exact: true })
  await expect(select.locator('option:checked')).toHaveText('現在の接続を維持')
  await expect(page.getByText('https://legacy.example', { exact: true })).toBeVisible()
  await expect(page.getByText('/legacy-responses', { exact: true })).toBeVisible()
  await expect(page.getByText('fixture-model', { exact: true })).toBeVisible()
  await expect(page.getByText('••••••••（登録済み）', { exact: true })).toBeVisible()
  await save.click()
  await expect.poll(() => writes.length).toBe(1)
  expect(writes[0]).not.toHaveProperty('migrate_compatible_api')
  await expect(save).toBeEnabled()

  await select.selectOption({ label: '保存済みの接続をシークレットに移行' })
  await page.getByLabel('Codex の移行先シークレット名').fill(secret.name)
  await save.click()
  await expect.poll(() => writes.length).toBe(2)
  expect(writes[1]).toMatchObject({
    migrate_compatible_api: ['codex'], migration_base_version: 5, migration_secret_names: { codex: secret.name },
  })
  expect(writes[1].config).not.toHaveProperty('codex_connection')

  await page.goto(url)
  await expect(select).toHaveValue(secret.id)
  await expect(select.locator('option:checked')).toHaveText(secret.name)
  await expect(select.locator('option', { hasText: '保存済みの接続をシークレットに移行' })).toHaveCount(0)
})
