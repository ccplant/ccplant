import { afterAll, afterEach, expect, it, vi } from 'vitest'
import { AUTH_COOKIE_NAME, encryptApiKey } from '@/lib/cookie-auth'
import { pushNotificationSettings } from '@/lib/pushNotificationSettings'
import { pushNotificationManager } from '@/utils/pushNotification'
import { GET } from '../route'

const cookies = vi.hoisted(() => {
  // With isolate: false, cookie-auth may already reference the real next/headers.
  vi.resetModules()
  return new Map<string, { value: string }>()
})
vi.mock('next/headers', () => ({ cookies: async () => cookies }))

afterAll(() => {
  vi.doUnmock('next/headers')
  vi.resetModules()
})

afterEach(() => {
  cookies.clear()
  vi.restoreAllMocks()
  vi.unstubAllEnvs()
  vi.unstubAllGlobals()
})

it('gates notification initialization on settings and the Web login cookie', async () => {
  vi.stubEnv('COOKIE_ENCRYPTION_SECRET', 'ab'.repeat(32))
  const fetchStatus = vi.fn(async (path: string) => {
    if (path === '/api/config') return Response.json({ vapidPublicKey: 'test' })
    expect(path).toBe('/api/auth/status')
    return GET()
  })
  vi.stubGlobal('fetch', fetchStatus)
  const enabled = vi.spyOn(pushNotificationSettings, 'isEnabled').mockReturnValue(false)
  vi.spyOn(pushNotificationSettings, 'shouldAutoSubscribe').mockReturnValue(false)
  const initialize = vi.spyOn(pushNotificationManager, 'initialize').mockResolvedValue(true)
  const subscribe = vi.spyOn(pushNotificationManager, 'subscribe').mockResolvedValue(true)

  expect(await pushNotificationManager.autoInitialize()).toBe(false)
  expect(fetchStatus).not.toHaveBeenCalledWith('/api/auth/status')
  enabled.mockReturnValue(true)
  expect(await pushNotificationManager.autoInitialize()).toBe(false)
  expect(initialize).not.toHaveBeenCalled()

  cookies.set(AUTH_COOKIE_NAME, { value: encryptApiKey('test-token') })
  expect(await (await GET()).json()).toEqual({
    authenticated: true, message: 'Authenticated', auth_type: 'api_key',
  })
  expect(await pushNotificationManager.autoInitialize()).toBe(true)
  expect(subscribe).not.toHaveBeenCalled()

  // Browsers omit expired cookies on subsequent requests.
  cookies.delete(AUTH_COOKIE_NAME)
  expect(await (await GET()).json()).toEqual({ authenticated: false, message: 'Not authenticated' })
  expect(await pushNotificationManager.autoInitialize()).toBe(false)
  expect(initialize).toHaveBeenCalledTimes(1)
})
