import { expect, test } from '@playwright/test'

test('deployed code review addon creates and cleans up a scoped webhook @code-review-addon-live', async ({ browser }, testInfo) => {
  test.setTimeout(120_000)
  const frontendURL = String(testInfo.project.use.baseURL)
  const frontendOrigin = new URL(frontendURL).origin
  const addonID = process.env.E2E_PARAM_ADDON_ID?.trim()
  const addonOrigin = process.env.E2E_PARAM_ADDON_ORIGIN?.trim()
  const addonScope = process.env.E2E_PARAM_ADDON_SCOPE?.trim() || 'team'
  const teamID = process.env.E2E_PARAM_TEAM_ID?.trim()
  const profileID = process.env.E2E_PARAM_SESSION_PROFILE_ID?.trim()
  const authValue = process.env.E2E_AUTH_VALUE?.trim()
  if (!addonID || !addonOrigin || !profileID || !authValue || !['operator', 'team'].includes(addonScope)) {
    throw new Error('E2E_PARAM_ADDON_ID, E2E_PARAM_ADDON_ORIGIN, E2E_PARAM_SESSION_PROFILE_ID, E2E_PARAM_ADDON_SCOPE (operator or team), and E2E_AUTH_VALUE are required')
  }
  if (addonScope === 'team' && !teamID) {
    throw new Error('E2E_PARAM_TEAM_ID is required for a team addon')
  }

  // A fresh context deliberately avoids the project-wide Authorization header.
  // Log in through the frontend so its origin receives only the scoped session
  // cookie; cross-origin addon requests must never receive ccplant credentials.
  const context = await browser.newContext({ baseURL: frontendURL, extraHTTPHeaders: {} })
  const login = await context.request.post('/api/auth/login', { data: { apiKey: authValue } })
  expect(login.ok()).toBeTruthy()
  const page = await context.newPage()
  const addonRequests: Array<{ hasAuthorization: boolean; hasCookie: boolean }> = []
  page.on('request', request => {
    if (request.url().startsWith(addonOrigin)) {
      const headers = request.headers()
      addonRequests.push({ hasAuthorization: Boolean(headers.authorization), hasCookie: Boolean(headers.cookie) })
    }
  })

  let webhookID = ''
  try {
    const assetResponse = await context.request.get(addonOrigin)
    expect(assetResponse.ok()).toBeTruthy()
    const csp = assetResponse.headers()['content-security-policy'] || ''
    expect(csp).toContain("default-src 'none'")
    expect(csp).toContain("connect-src 'none'")
    expect(csp).toContain(`frame-ancestors ${frontendOrigin}`)

    await page.goto(`/addons/${encodeURIComponent(addonID)}`)
    const frame = page.frameLocator('iframe[title="Code review"]')
    await expect(frame.getByRole('heading', { name: 'コードレビュー', exact: true })).toBeVisible()
    await expect(frame.getByRole('heading', { name: 'レビュー設定' })).toBeVisible()
    await frame.getByRole('button', { name: '新規作成' }).click()
    await expect(frame.getByRole('heading', { name: 'レビュー設定を新規作成' })).toBeVisible()
    await frame.locator('input[name="repository"]').fill('ccplant/addons')
    await frame.locator('#guide-next').click()

    await expect(frame.getByRole('heading', { name: 'レビューを始めるタイミング' })).toBeVisible()
    await frame.locator('input[name="trigger"][value="labeled"]').check({ force: true })
    await frame.locator('input[name="label"]').fill('code-review')
    await frame.locator('input[name="trigger"][value="commented"]').check({ force: true })
    await frame.locator('input[name="authorOnly"]').check({ force: true })
    await frame.locator('#guide-next').click()

    await expect(frame.getByRole('heading', { name: 'レビューで実行する内容' })).toBeVisible()
    const profile = frame.locator('#profile')
    await expect(profile.locator(`option[value="${profileID}"]`)).toHaveText(/デフォルト/)
    await profile.selectOption(profileID)
    await frame.locator('textarea[name="commands"]').fill('/review-pr')
    await frame.locator('#guide-next').click()
    await expect(frame.getByRole('heading', { name: '設定内容を確認' })).toBeVisible()
    const invalidFields = await frame.locator('#review-form').evaluate((form: HTMLFormElement) =>
      Array.from(form.elements)
        .filter((field): field is HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement => 'checkValidity' in field && !field.checkValidity())
        .map(field => ({ name: field.name, message: field.validationMessage })),
    )
    expect(invalidFields).toEqual([])

    const createdResponsePromise = page.waitForResponse(
      response => response.url().includes('/api/v1/webhooks') && response.request().method() === 'POST',
      { timeout: 40_000 },
    ).then(response => ({ kind: 'response' as const, response }), error => ({ kind: 'response-timeout' as const, error }))
    const addonStatusPromise = frame.locator('#status').waitFor({ state: 'visible', timeout: 40_000 })
      .then(async () => ({ kind: 'addon-status' as const, text: await frame.locator('#status').innerText() }), error => ({ kind: 'status-timeout' as const, error }))
    await frame.locator('#create').click()
    const outcome = await Promise.race([createdResponsePromise, addonStatusPromise])
    if (outcome.kind !== 'response') throw new Error(`addon did not create a webhook: ${outcome.kind === 'addon-status' ? outcome.text : outcome.error}`)
    const createdResponse = outcome.response
    expect(createdResponse.ok()).toBeTruthy()
    const requestPayload = createdResponse.request().postDataJSON()
    expect(requestPayload).toMatchObject({
      labels: { repository: 'ccplant/addons' },
      github: {
        allowed_events: ['pull_request', 'issue_comment'],
        allowed_repositories: ['ccplant/addons'],
      },
    })
    if (addonScope === 'team') {
      expect(requestPayload).toMatchObject({ scope: 'team', team_id: teamID })
    } else {
      expect(requestPayload.scope).toBeUndefined()
      expect(requestPayload.team_id).toBeUndefined()
    }
    expect(requestPayload.triggers).toHaveLength(3)
    expect(requestPayload.triggers).toEqual(expect.arrayContaining([
      expect.objectContaining({
        name: 'PR created',
        session_config: expect.objectContaining({ session_profile_id: profileID, params: { message: '/review-pr', oneshot: true } }),
      }),
      expect.objectContaining({ name: 'Label added', conditions: expect.objectContaining({ github: expect.objectContaining({ labels: ['code-review'] }) }) }),
      expect.objectContaining({ name: 'PR commented' }),
    ]))

    const created = await createdResponse.json() as { id?: string }
    webhookID = created.id || ''
    expect(webhookID).not.toBe('')
    await expect(frame.locator('#status')).toContainText('レビュー設定を作成しました')
    await expect(frame.locator('#webhook-list')).toContainText('ccplant/addons code review')
    expect(addonRequests.length).toBeGreaterThan(0)
    expect(addonRequests).toEqual(addonRequests.map(() => ({ hasAuthorization: false, hasCookie: false })))
  } finally {
    if (webhookID) {
      const cleanup = await context.request.delete(`/api/v1/webhooks/${encodeURIComponent(webhookID)}`)
      expect([200, 202, 204, 404]).toContain(cleanup.status())
    }
    await context.close().catch(() => {})
  }
})
