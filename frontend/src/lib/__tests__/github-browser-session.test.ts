import { NextRequest } from 'next/server'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { GET } from '@/app/api/auth/github/callback/route'
import { AUTH_COOKIE_NAME, decryptAuthCookie } from '../cookie-auth'

vi.hoisted(() => vi.resetModules())
vi.unmock('@/lib/cookie-auth')
vi.mock('@/lib/server-backend-url', () => ({
  getRequestBackendBaseUrl: async () => 'https://backend.example.test',
}))

const sessionId = 'login-' + 'a'.repeat(64)
const apiToken = 'ccp-session-v1.' + 'b'.repeat(43)

beforeEach(() => vi.stubEnv('COOKIE_ENCRYPTION_SECRET', '11'.repeat(32)))
afterEach(() => {
  vi.unstubAllEnvs()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

async function callback(token: string, connection: boolean, legacy = false) {
  const request = new NextRequest('https://ui.example.test/api/auth/github/callback?state=abc&code=code')
  request.cookies.set('oauth_state', 'abc')
  if (connection) request.cookies.set('oauth_connection_login', '1')
  const fetchCallback = vi.fn(async (url: URL) =>
    ({ url, ok: true, json: async () => ({ session_id: legacy ? 'old-session' : sessionId, access_token: token, legacy_github_token: legacy }) }))
  vi.stubGlobal('fetch', fetchCallback)
  const response = await GET(request)
  expect(fetchCallback.mock.calls[0][0].pathname).toBe(
    connection ? '/auth/github-connections/callback' : '/oauth/callback',
  )
  return response
}

it.each([false, true])('stores only a ccplant token after login (connection=%s)', async connection => {
  const response = await callback(apiToken, connection)
  expect(response.headers.get('location')).toMatch(/\/chats$/)
  const cookie = response.cookies.get(AUTH_COOKIE_NAME)
  expect(cookie?.httpOnly).toBe(true)
  expect(decryptAuthCookie(cookie!.value)).toMatchObject({ session_id: sessionId, access_token: apiToken })
})

it('does not persist a provider credential returned during an upgrade', async () => {
  vi.spyOn(console, 'error').mockImplementation(() => {})
  const response = await callback('gho_old', false)
  expect(response.cookies.get(AUTH_COOKIE_NAME)).toBeUndefined()
  expect(response.headers.get('location')).toContain('/login/github/error')
})

it.each([false,true])('accepts explicitly enabled legacy login (connection=%s)', async connection => {
  const token = connection ? 'ccp-gh-v1.example' : 'gho_example'
  const response = await callback(token, connection, true)
  const cookie = response.cookies.get(AUTH_COOKIE_NAME)
  expect(decryptAuthCookie(cookie!.value)).toMatchObject({ legacy_github_token: true, access_token: token })
})
