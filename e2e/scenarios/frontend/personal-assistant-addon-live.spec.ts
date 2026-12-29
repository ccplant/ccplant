import { expect, test } from '@playwright/test'

// The suite's default header would also reach the cross-origin iframe. The
// real login endpoint sets a host-only cookie for ccplant instead.
test.use({ extraHTTPHeaders: {}, trace: 'off', screenshot: 'off', video: 'off' })

const addon = 'personal-assistant'
const addonPath = '/addons/' + addon
const instanceLabel = 'ccplant.io/addon-instance'
const resourceID = /^[A-Za-z0-9_-]{1,256}$/
type Execution = { execution_id: string; session_id?: string; status: string; session_reused?: boolean }
type Schedule = {
  id: string; user_id: string; scope: string; team_id?: string; labels: Record<string, string>
  status: string; scheduled_at?: string; cron_expr?: string
  session_config: { session_profile_id?: string; reuse_session?: boolean }
  execution_count: number; last_execution?: Execution; execution_history?: Execution[]
}
type Session = { session_id: string; user_id: string; scope: string; team_id?: string; tags?: Record<string, string> }

function origin(name: string) {
  const value = process.env[name]?.trim().replace(/\/$/, '')
  if (!value || !value.startsWith('https://') || new URL(value).origin !== value) {
    throw new Error(name + ' must be the HTTPS origin of a dedicated preview')
  }
  return value
}

test('open and revisit the same personal assistant chat @personal-assistant-addon-live', async ({ browser }) => {
  test.setTimeout(480_000)
  if (process.env.E2E_PARAM_LIVE_SESSION !== 'true') throw new Error('E2E_PARAM_LIVE_SESSION=true is required')
  const frontend = origin('E2E_TARGET_FRONTEND_URL')
  const addonOrigin = origin('E2E_PARAM_ADDON_ORIGIN')
  if (new URL(frontend).hostname === new URL(addonOrigin).hostname) throw new Error('The addon needs its own hostname')
  const profile = process.env.E2E_PARAM_SESSION_PROFILE_ID?.trim()
  const token = process.env.E2E_AUTH_VALUE?.trim()
  if (!profile || !token || process.env.E2E_AUTH_TYPE !== 'bearer') {
    throw new Error('Set E2E_PARAM_SESSION_PROFILE_ID, E2E_AUTH_TYPE=bearer and E2E_AUTH_VALUE')
  }

  const context = await browser.newContext({ baseURL: frontend, extraHTTPHeaders: {}, serviceWorkers: 'block' })
  context.setDefaultTimeout(20_000)
  const api = context.request
  const options = { maxRedirects: 0, timeout: 15_000 }
  async function get(path: string) {
    const response = await api.get('/api/v1' + path, options)
    expect(response.status(), 'GET ' + path).toBe(200)
    return response.json()
  }
  async function schedules(): Promise<Schedule[]> {
    const selector = encodeURIComponent('ccplant.io/addon=' + addon)
    return (await get('/schedules?scope=user&label=' + selector)).schedules
  }
  async function remove(resource: 'sessions' | 'schedules', id: string) {
    expect(resourceID.test(id)).toBe(true)
    await expect.poll(async () => {
      const response = await api.delete('/api/v1/' + resource + '/' + id, options)
      return response.ok() || response.status() === 404 ? 'removed' : response.status()
    }, { message: 'Cleanup ' + resource + '/' + id, timeout: 20_000 }).toBe('removed')
  }

  const instances = new Set<string>()
  let owner = ''
  const owned = (item: Schedule) => item.scope === 'user' && !item.team_id && item.user_id === owner &&
    item.labels?.['ccplant.io/addon'] === addon && item.labels['ccplant.io/addon-component'] === 'assistant' &&
    item.labels.purpose === addon && instances.has(item.labels[instanceLabel]) && resourceID.test(item.id)

  try {
    const login = await api.post('/api/auth/login', { ...options, data: { apiKey: token } })
    expect(login.status(), 'Preview login failed').toBe(200)
    owner = (await get('/user/info')).principal_id
    expect(Boolean(owner) && owner !== 'anonymous').toBe(true)
    const catalog = await get('/addon-catalog')
    const entry = catalog.addons.find((item: { name: string }) => item.name === addon)
    expect(entry?.scope).toBe('operator')
    expect(entry.ui_origin).toBe(addonOrigin)
    expect(entry.tag_policy?.required?.purpose).toBe(addon)
    expect(entry.capabilities).toEqual(expect.arrayContaining([
      'schedules.read', 'schedules.create', 'schedules.openchat', 'session-profiles.read',
    ]))
    expect((await schedules()).length, 'Use a dedicated preview account without an existing assistant').toBe(0)

    const page = await context.newPage()
    const credentialChecks: Promise<boolean>[] = []
    let creates = 0
    let starts = 0
    page.on('request', request => {
      const url = new URL(request.url())
      if (url.origin === addonOrigin) {
        credentialChecks.push(request.allHeaders().then(headers =>
          !headers.authorization && !headers['x-api-key'] && !headers.cookie, () => false))
      }
      if (url.origin !== frontend || request.method() !== 'POST') return
      if (url.pathname === '/api/v1/schedules') {
        creates++
        // Remember the broker-issued instance before the response, including
        // when a successful create loses its response.
        const instance = request.postDataJSON()?.labels?.[instanceLabel]
        if (typeof instance === 'string' && resourceID.test(instance)) instances.add(instance)
      }
      if (/^\/api\/v1\/(start|schedules\/[^/]+\/trigger)$/.test(url.pathname)) starts++
    })

    await page.goto(addonPath, { waitUntil: 'domcontentloaded' })
    const frame = page.frameLocator('iframe[src="' + addonOrigin + '/"]')
    await expect(frame.getByRole('heading', { name: 'パーソナルアシスタント' })).toBeVisible({ timeout: 30_000 })
    await expect(frame.getByRole('checkbox', { name: '平日のフォローを希望する' })).not.toBeChecked()
    await frame.getByRole('combobox', { name: '個人用プロファイル' }).selectOption(profile)
    const [response] = await Promise.all([
      page.waitForResponse(r => r.url() === frontend + '/api/v1/schedules' && r.request().method() === 'POST', { timeout: 40_000 }),
      frame.getByRole('button', { name: '作成して会話を始める' }).click(),
    ])
    expect(response.status()).toBe(201)
    const created: Schedule = await response.json()
    expect(owned(created)).toBe(true)
    expect(created.scheduled_at).toBeTruthy()
    expect(created.cron_expr).toBeFalsy()
    expect(created.session_config.session_profile_id).toBe(profile)
    expect(created.session_config.reuse_session).toBe(true)

    const chat = page.getByRole('textbox', { name: 'Message', exact: true })
    await Promise.race([
      page.waitForURL(url => url.origin === frontend && /^\/sessions\/[A-Za-z0-9_-]+$/.test(url.pathname), { timeout: 310_000 }),
      frame.getByRole('alert').waitFor({ state: 'visible', timeout: 310_000 }).then(() => {
        throw new Error('The addon reported a startup failure before opening the chat')
      }),
    ])
    await expect(chat).toBeVisible({ timeout: 30_000 })
    const firstURL = page.url()
    const sessionID = new URL(firstURL).pathname.split('/').pop()
    async function execution() {
      const schedule: Schedule = await get('/schedules/' + created.id)
      expect(owned(schedule)).toBe(true)
      expect(schedule.status).toBe('completed')
      expect(schedule.execution_count).toBe(1)
      expect(schedule.last_execution?.status).toBe('success')
      expect(schedule.last_execution?.session_id).toBe(sessionID)
      expect(schedule.last_execution?.session_reused).toBeFalsy()
      expect(schedule.last_execution?.execution_id).toBeTruthy()
      return schedule.last_execution?.execution_id
    }
    const initialExecution = await execution()

    await page.goto(addonPath, { waitUntil: 'domcontentloaded' })
    await expect(page).toHaveURL(firstURL, { timeout: 30_000 })
    await expect(chat).toBeVisible({ timeout: 20_000 })
    expect(await execution()).toBe(initialExecution)
    expect((await schedules()).map(item => item.id)).toEqual([created.id])
    expect(creates).toBe(1)
    expect(starts).toBe(0)
    expect(credentialChecks.length).toBeGreaterThan(0)
    expect((await Promise.all(credentialChecks)).every(Boolean), 'Addon request carried credentials').toBe(true)
  } finally {
    try {
      // Do not trust a navigation URL as deletion authority. Stop the schedule
      // first, then include sessions still waiting for their execution record.
      if (instances.size) {
        for (const item of (await schedules()).filter(owned)) {
          const records = [...(item.execution_history ?? []), ...(item.last_execution ? [item.last_execution] : [])]
          const ids = new Set<string>()
          for (const record of records) {
            if (record.session_id && !record.session_reused) ids.add(record.session_id)
          }
          try {
            await remove('schedules', item.id)
            // A worker can already be provisioning a session before it writes
            // the first execution record. Only accept exact personal tag matches.
            if (item.status !== 'completed' || !ids.size) {
              const sessions: Session[] = (await get('/search?scope=user&tag.schedule_id=' + item.id)).sessions
              for (const session of sessions) {
                if (session.user_id === owner && session.scope === 'user' && !session.team_id &&
                  session.tags?.schedule_id === item.id && !records.some(r => r.session_id === session.session_id && r.session_reused)) {
                  ids.add(session.session_id)
                }
              }
            }
          } finally {
            for (const id of ids) await remove('sessions', id)
          }
        }
      }
    } finally {
      await context.close()
    }
  }
})
