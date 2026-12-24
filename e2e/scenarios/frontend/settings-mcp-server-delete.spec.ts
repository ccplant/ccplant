import { expect, test } from '@playwright/test'

test('deleting the last MCP server persists after reload @settings-mcp-server-delete', async ({ page }, testInfo) => {
  const principalID = 'mcp-delete-e2e'
  const serverName = 'E2E MCP server'
  let servers: Record<string, { type: string; url: string }> = {
    [serverName]: { type: 'http', url: 'https://example.com/mcp' },
  }

  await page.context().addCookies([{
    name: 'agentapi_token',
    value: 'mcp-delete-e2e-fixture',
    url: new URL(String(testInfo.project.use.baseURL)).origin,
  }])
  await page.route('**/api/v1/**', async route => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (path.endsWith('/user/info')) {
      await route.fulfill({ json: { principal_id: principalID, username: principalID, teams: [] } })
      return
    }
    if (path.endsWith(`/settings/${principalID}`)) {
      if (request.method() === 'PUT') {
        const body = request.postDataJSON()
        servers = body.mcp_servers ?? servers
      }
      await route.fulfill({ json: Object.keys(servers).length ? { mcp_servers: servers } : {} })
      return
    }
    await route.fulfill({ json: {} })
  })

  await page.goto('/settings/personal/mcp-servers')
  await expect(page.getByRole('heading', { name: serverName })).toBeVisible()
  page.once('dialog', dialog => dialog.accept())
  await page.getByRole('button', { name: 'Delete', exact: true }).click()

  const saved = page.waitForResponse(response =>
    response.request().method() === 'PUT' &&
    new URL(response.url()).pathname.endsWith(`/settings/${principalID}`)
  )
  await page.getByRole('button', { name: '保存', exact: true }).click()
  expect((await saved).request().postDataJSON().mcp_servers).toEqual({})
  await expect(page.getByRole('button', { name: '保存', exact: true })).toHaveCount(0)

  await page.reload()
  await expect(page.getByText('No MCP servers configured')).toBeVisible()
  await expect(page.getByRole('heading', { name: serverName })).toHaveCount(0)
})
