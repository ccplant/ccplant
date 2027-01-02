import { expect, test } from '@playwright/test'

test('settings secret values can be patched without revealing stored values @settings-secret-values-edit', async ({ page }, testInfo) => {
  const principalID = 'secret-ui-e2e'
  const originalValues = ['keep-original-secret', 'replace-original-secret', 'remove-original-secret']
  let secret = {
    id: 'sec_ui_e2e',
    name: 'E2E editable secret',
    keys: ['keep', 'replace', 'remove'],
    projections: [{ key: 'remove', type: 'env', env_name: 'REMOVE_SECRET' }],
    version: 1,
    created_at: '2026-12-03T00:00:00Z',
    updated_at: '2026-12-03T00:00:00Z',
  }
  let patchBody: Record<string, unknown> | undefined

  const frontendOrigin = new URL(String(testInfo.project.use.baseURL)).origin
  await page.context().addCookies([{ name: 'agentapi_token', value: 'secret-ui-e2e-fixture', url: frontendOrigin }])
  await page.route('**/api/v1/**', async route => {
    const requestURL = new URL(route.request().url())
    const path = requestURL.pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: principalID, username: principalID, teams: [], team_principals: [] } })
      return
    }
    if (path.endsWith(`/settings/${principalID}/secrets/${secret.id}/values`) && route.request().method() === 'PATCH') {
      patchBody = route.request().postDataJSON() as Record<string, unknown>
      secret = {
        ...secret,
        keys: ['added', 'keep', 'replace'],
        projections: [],
        version: 2,
        updated_at: '2026-12-03T00:01:00Z',
      }
      await route.fulfill({ json: secret })
      return
    }
    if (path.endsWith(`/settings/${principalID}/secrets`)) {
      await route.fulfill({ json: { secrets: [secret] } })
      return
    }
    if (path.endsWith(`/settings/${principalID}`)) {
      await route.fulfill({ json: {} })
      return
    }
    if (path.endsWith(`/credentials/${principalID}`)) {
      await route.fulfill({ status: 404, json: { message: 'not found' } })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto('/settings/personal/secrets')
  await expect(page.getByText('E2E editable secret')).toBeVisible()
  for (const value of originalValues) {
    await expect(page.getByText(value)).toHaveCount(0)
  }

  const search = page.getByRole('searchbox', { name: 'シークレットを検索' })
  await search.fill('missing-target')
  await expect(page.getByText('条件に合うシークレットがありません')).toBeVisible()
  await search.fill('REMOVE_SECRET')
  await expect(page.getByText('remove → 環境変数 · REMOVE_SECRET')).toBeVisible()
  await search.clear()
  await page.getByRole('button', { name: 'キーと値を編集' }).click()
  await expect(page.getByRole('heading', { name: 'E2E editable secret のキーと値を編集' })).toBeVisible()
  const form = page.locator('form').last()
  await form.getByLabel('新しい値 2').fill('rotated-secret')
  await form.getByRole('button', { name: '削除' }).nth(2).click()
  await form.getByRole('button', { name: '項目を追加' }).click()
  await form.getByLabel('キー 4').fill('added')
  await form.getByLabel('新しい値 4').fill('added-secret')
  await form.getByRole('button', { name: '変更を保存' }).click()

  await expect.poll(() => patchBody).toEqual({
    values: { replace: 'rotated-secret', remove: null, added: 'added-secret' },
    base_version: 1,
  })
  await expect(page.getByText('キー: added, keep, replace')).toBeVisible()
  await expect(page.getByText('rotated-secret')).toHaveCount(0)
  await expect(page.getByText('added-secret')).toHaveCount(0)
})

test('ordinary env save and optional key reuse @settings-secret-values-edit', async ({ page, baseURL }) => {
  const owner = 'secret-ui-e2e'
  await page.context().addCookies([{ name: 'agentapi_token', value: 'fixture', url: baseURL! }])
  const writes: Record<string, unknown>[] = []
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path.endsWith('/user/info')) return route.fulfill({ json: { principal_id: owner, username: owner, teams: [] } })
    if (path.endsWith('/secrets')) return route.fulfill({ json: { secrets: [{ id: 'sec_example', name: 'Example', keys: ['token'] }] } })
    if (path.endsWith('/settings/' + owner) && request.method() === 'PUT') writes.push(request.postDataJSON())
    await route.fulfill({ json: {} })
  })
  await page.goto('/settings/personal/env-vars')
  const reuse = page.getByRole('button', { name: '既存のシークレットを使う' })
  await expect(reuse).toHaveAttribute('aria-expanded', 'false')
  await page.getByRole('button', { name: '+ 追加' }).click()
  await page.getByPlaceholder('例: MY_API_KEY').fill('NORMAL')
  await page.getByPlaceholder('環境変数の値を入力してください').fill('fixture-value')
  const save = page.getByRole('button', { name: '保存', exact: true })
  await save.click()
  await save.click()
  await expect.poll(() => writes[0]?.env_vars).toEqual({ NORMAL: 'fixture-value' })
  await expect(save).toHaveCount(0)
  await reuse.click()
  await page.getByLabel('シークレットとキー').selectOption({ label: 'Example / token' })
  await page.getByLabel('環境変数名', { exact: true }).fill('REUSED')
  await page.getByRole('button', { name: '割り当てを追加' }).click()
  await reuse.click()
  await expect(page.getByText(/未保存の割り当てが/)).toBeVisible()
  await save.click()
  await expect.poll(() => writes[1]?.secret_bindings).toEqual([{ kind: 'env', name: 'REUSED', secret_id: 'sec_example', key: 'token' }])
})
