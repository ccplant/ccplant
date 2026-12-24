import { expect, test } from '@playwright/test'

test('edits the custom webhook clone repository @custom-webhook-repository', async ({ page, baseURL }) => {
  const trigger = {
    id: 'trigger-fixture',
    name: 'Clone repository',
    enabled: true,
    conditions: { go_template: 'true' },
    session_config: {
      tags: { repository: 'owner/previous', branch: 'main' } as Record<string, string>,
    },
  }
  const webhook = {
    id: 'webhook-fixture',
    name: 'Custom webhook fixture',
    type: 'custom',
    status: 'active',
    signature_type: 'hmac',
    triggers: [trigger],
  }

  await page.context().addCookies([{
    name: 'agentapi_token',
    value: 'webhook-e2e-fixture',
    url: new URL(baseURL!).origin,
  }])
  await page.route('**/api/user/info', route =>
    route.fulfill({ json: { proxy: { teams: [], team_principals: [], repositories: [] } } })
  )
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: 'webhook-e2e', username: 'webhook-e2e', teams: [] } })
      return
    }
    if (path.endsWith('/addon-catalog')) {
      await route.fulfill({ json: { addons: [] } })
      return
    }
    if (path.endsWith('/webhooks')) {
      await route.fulfill({ json: { webhooks: [webhook] } })
      return
    }
    if (path.endsWith(`/webhooks/${webhook.id}`) && request.method() === 'PUT') {
      trigger.session_config = request.postDataJSON().triggers[0].session_config
      await route.fulfill({ json: webhook })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto('/webhooks')
  const edit = page.getByRole('button', { name: '編集', exact: true })
  const repository = page.getByLabel('クローンするリポジトリ', { exact: true })
  const save = async (tags: Record<string, string>) => {
    const saved = page.waitForResponse(response =>
      response.request().method() === 'PUT' &&
      new URL(response.url()).pathname.endsWith(`/webhooks/${webhook.id}`)
    )
    await page.getByRole('button', { name: '更新', exact: true }).click()
    expect((await saved).request().postDataJSON().triggers[0].session_config.tags).toEqual(tags)
    await expect(repository).toHaveCount(0)
  }

  await edit.click()
  await expect(repository).toHaveValue('owner/previous')
  await repository.fill(' {{.repository.full_name}} ')
  await save({ repository: '{{.repository.full_name}}', branch: 'main' })

  await edit.click()
  await expect(repository).toHaveValue('{{.repository.full_name}}')
  await repository.clear()
  await save({ branch: 'main' })

  await edit.click()
  await expect(repository).toHaveValue('')
})
