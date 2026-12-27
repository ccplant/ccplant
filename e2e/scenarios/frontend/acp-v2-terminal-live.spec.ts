import { readFileSync } from 'node:fs'
import { randomUUID } from 'node:crypto'
import { join } from 'node:path'
import { expect, test } from '@playwright/test'

test('negotiated ACP runtime delivers display terminals to the session UI @acp-v2-terminal-live', async ({ page }) => {
  test.setTimeout(300_000)
  const pool = process.env.E2E_PARAM_POOL
  expect(pool, 'E2E_PARAM_POOL').toBeTruthy()
  const authValue = process.env.E2E_AUTH_VALUE
  expect(authValue, 'E2E_AUTH_VALUE').toBeTruthy()
  const request = page.request
  const login = await request.post('/api/auth/login', { data: { apiKey: authValue } })
  expect(login.ok()).toBeTruthy()

  const fixture = readFileSync(join(__dirname, 'acp-v2-terminal-adapter.cjs')).toString('base64')
  const wrapper = [
    'set -eu',
    'set -- {{ .Command }}',
    'fixture="$(mktemp -d)"',
    `printf '%s' '${fixture}' | base64 -d > "$fixture/adapter.cjs"`,
    'exec "$1" acp-server --negotiate-protocol --socket "$AGENTAPI_LOCAL_SOCKET" --session-file "$fixture/session" -- node "$fixture/adapter.cjs"',
  ].join('\n')
  const profileResponse = await request.post('/api/v1/session-profiles', {
    data: {
      name: `e2e-terminal-${randomUUID()}`, scope: 'user', is_default: false,
      config: { pool, command_wrapper_template: wrapper, params: { agent_type: 'codex-acp', session_ttl: '10m' } },
    },
  })
  expect(profileResponse.status()).toBe(201)
  const { id: profileID } = await profileResponse.json()
  let sessionID: string | undefined
  try {
    const started = await request.post('/api/v1/start', {
      data: {
        scope: 'user', session_profile_id: profileID,
        params: { pool, agent_type: 'codex-acp', session_ttl: '10m', docker: { enabled: false } },
      },
    })
    expect(started.ok()).toBeTruthy()
    const startedSession = await started.json()
    sessionID = startedSession.session_id
    expect(sessionID).toBeTruthy()
    const runtime = `/api/v1/${sessionID}`
    await expect.poll(async () => {
      const response = await request.get(`${runtime}/session`, { timeout: 8000 })
      return response.ok() ? (await response.json()).protocolVersion : response.status()
    }, { timeout: 210_000, intervals: [1000, 2000] }).toBe(2)

    const rpc = async (method: string, params = {}) => {
      const response = await request.post(`${runtime}/rpc`, {
        data: { jsonrpc: '2.0', id: 1, method, params: { sessionId: 'terminal-fixture', ...params } },
      })
      expect(response.ok()).toBeTruthy()
      expect(await response.json()).not.toHaveProperty('error')
    }
    const prompt = (text: string) => rpc('session/prompt', { prompt: [{ type: 'text', text }] })
    const history = async () => {
      const response = await request.get(`${runtime}/messages?view=browser`)
      expect(response.ok()).toBeTruthy()
      return response.json()
    }

    const initialHistory = page.waitForResponse(response =>
      response.url().endsWith(`${runtime}/messages?view=browser`) && response.ok(),
      { timeout: 0 },
    )
    await page.goto(`/sessions/${sessionID}`)
    await initialHistory
    await expect(page.getByRole('textbox', { name: 'Message', exact: true })).toBeVisible()
    await prompt('create')
    const tool = page.getByRole('button', { name: /Run display fixture/ })
    await tool.click()
    const terminal = page.getByRole('region', { name: 'Display terminal' })
    await expect(terminal).toContainText('original')
    await expect(terminal).toContainText('Working directory: /workspace')
    const checkpoint = await history()

    await prompt('update')
    await expect(terminal).toContainText('replacement')
    await expect(terminal).toContainText('visible tail')
    await expect(terminal).toContainText('Size: 80 × 24')
    await expect(terminal).toContainText('Exit code: 7')
    await expect(terminal).not.toContainText(/original|hidden control text|foreign output/)

    await rpc('session/close')
    await expect(terminal).toContainText('Disposed')
    await expect(terminal).not.toContainText('after close')
    const final = await history()
    const native = await request.get(`${runtime}/messages`)
    expect(native.ok()).toBeTruthy()
    expect(await native.json()).toEqual(expect.arrayContaining([
      expect.objectContaining({ params: expect.objectContaining({
        update: expect.objectContaining({ sessionUpdate: 'terminal_output_chunk',
          data: Buffer.from('hidden control text\x07\nvisible tail').toString('base64') }),
      }) }),
    ]))
    const delta = final.messages.slice(checkpoint.messages.length)
    expect(final.lastEventId - checkpoint.lastEventId).toBe(delta.length)

    // Read the missed events over the browser's actual SSE route and cancel
    // the connection once the saved cursor has caught up.
    const replay = await page.evaluate(async ({ runtime, cursor, count }) => {
      const response = await fetch(`${runtime}/sse?view=browser&lastEventId=${cursor}`, {
        headers: { Accept: 'text/event-stream' },
        signal: AbortSignal.timeout(10_000),
      })
      if (!response.ok || !response.body) throw new Error(`SSE: ${response.status}`)
      const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
      const events: { id: number; message: unknown }[] = []
      let buffer = ''
      try {
        while (events.length < count) {
          const { done, value } = await reader.read()
          if (done) break
          buffer += value
          let end: number
          while ((end = buffer.indexOf('\n\n')) >= 0) {
            const frame = buffer.slice(0, end)
            buffer = buffer.slice(end + 2)
            const lines = frame.split('\n')
            const id = lines.find(line => line.startsWith('id: '))
            const data = lines.find(line => line.startsWith('data: '))
            if (id && data) events.push({ id: Number(id.slice(4)), message: JSON.parse(data.slice(6)) })
          }
        }
        return events
      } finally {
        await reader.cancel()
      }
    }, { runtime, cursor: checkpoint.lastEventId, count: delta.length })
    expect(replay.map(event => event.id)).toEqual(delta.map((_: unknown, index: number) => checkpoint.lastEventId + index + 1))
    expect(replay.map(event => event.message)).toEqual(delta)

    await page.reload()
    await tool.click()
    await expect(terminal).toContainText('Disposed')
    expect((await terminal.innerText()).match(/visible tail/g)).toHaveLength(1)
    expect(final.messages.filter((message: { params?: { update?: { sessionUpdate?: string } } }) =>
      /^terminal_/.test(message.params?.update?.sessionUpdate ?? ''),
    )).toHaveLength(0)
  } finally {
    try {
      if (sessionID) {
        const deleted = await request.delete(`/api/v1/sessions/${sessionID}`)
        expect(deleted.ok()).toBeTruthy()
      }
    } finally {
      const deleted = await request.delete(`/api/v1/session-profiles/${profileID}`)
      expect(deleted.ok()).toBeTruthy()
    }
  }
})
