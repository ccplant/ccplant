import { afterEach, expect, it, vi } from 'vitest'
import { NextRequest } from 'next/server'
import { GET as callback } from '@/app/api/auth/github/callback/route'
import { POST as authorize } from '@/app/api/auth/github/authorize/route'
import { GET as info } from '@/app/api/user/info/route'
import { isAuthenticationRequiredError } from '../auth-error-handler'

vi.mock('@/lib/server-backend-url', () => ({ getRequestBackendBaseUrl: () => 'https://backend.test' }))
vi.mock('@/lib/cookie-auth', () => ({ getAuthSessionFromCookie: () => ({ access_token: 'token' }) }))

afterEach(() => vi.unstubAllGlobals())

it.each([401, 403, 429, 503, 504])('preserves %i and only logs out on expiration', async status => {
  vi.stubGlobal('fetch', async () => new Response('private', { status, headers: { 'Retry-After': '60' } }))
  const response = await info(new NextRequest('https://web.test/api/user/info'))
  expect(response.status).toBe(status)
  expect(await response.text()).not.toContain('private')
  expect(isAuthenticationRequiredError(status, { message: 'Authentication required' })).toBe(status === 401)
})

it('delays OAuth retries without exposing the callback code', async () => {
  const fetch = vi.fn(async () => new Response('', { status: 429, headers: { 'Retry-After': '60' } }))
  vi.stubGlobal('fetch', fetch)
  const request = new NextRequest('https://web.test/api/auth/github/callback?code=private&state=s')
  request.cookies.set('oauth_state', 's')
  const response = await callback(request)
  const location = new URL(response.headers.get('location')!)
  expect(location.searchParams.get('error')).toBe('limited')
  expect(location.href).not.toContain('private')
  const retry = response.cookies.get('github_retry_at')!.value
  expect(location.searchParams.get('retryAt')).toBe(retry)
  const attempt = new NextRequest('https://web.test/api/auth/github/authorize', {
    method: 'POST',
  })
  attempt.cookies.set('github_retry_at', retry)
  const denied = await authorize(attempt)
  expect(denied.status).toBe(503)
  expect(fetch).toHaveBeenCalledTimes(1)
})
