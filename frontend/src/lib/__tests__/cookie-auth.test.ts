import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  AUTH_COOKIE_VERSION,
  decryptApiKey,
  decryptAuthCookie,
  encryptApiKey,
  encryptOAuthSession,
  encryptGitHubSession,
  getApiKeyFromCookie,
  renewApiKeyCookie,
} from '../cookie-auth'

const getCookie = vi.hoisted(() => vi.fn())
vi.mock('next/headers', () => ({ cookies: async () => ({ get: getCookie }) }))

describe('versioned authentication cookie', () => {
  const cookieGet = vi.fn()
  const cookieSet = vi.fn()
  const cookieStore = { get: cookieGet, set: cookieSet }

  beforeEach(() => {
    vi.stubEnv('COOKIE_ENCRYPTION_SECRET', '11'.repeat(32))
    cookieGet.mockReset()
    cookieSet.mockReset()
  })

  afterEach(() => {
    vi.unstubAllEnvs()
  })

  it('stores an API key in the versioned schema', () => {
    const encrypted = encryptApiKey('api-key-value')

    expect(encrypted).not.toContain('api-key-value')
    expect(decryptAuthCookie(encrypted)).toEqual({
      version: AUTH_COOKIE_VERSION,
      type: 'api_key',
      access_token: 'api-key-value',
    })
    expect(decryptApiKey(encrypted)).toBe('api-key-value')
  })

  it('keeps the OAuth session id and access token in one encrypted payload', () => {
    const encrypted = encryptOAuthSession('session-123', 'github-access-token')

    expect(encrypted).not.toContain('github-access-token')
    expect(decryptAuthCookie(encrypted)).toEqual({
      version: AUTH_COOKIE_VERSION,
      type: 'github_oauth',
      session_id: 'session-123',
      access_token: 'github-access-token',
    })
  })

  it('forwards only the ccplant token after GitHub login', async () => {
    const token = 'ccp-session-v1.' + 'A'.repeat(43)
    const id = 'login-' + 'a'.repeat(64)
    getCookie.mockReturnValue({ value: encryptGitHubSession(id, token) })
    expect(await getApiKeyFromCookie()).toBe(token)
    expect(() => encryptGitHubSession(id, 'gho_provider')).toThrow()
  })

  it.each(['gho_old', 'ghp_old', 'github_pat_old', 'ccp-gh-v1.old', 'opaque-legacy-token'])('preserves an existing %s cookie across upgrades', async token => {
    getCookie.mockReturnValue({ value: encryptOAuthSession('old-session', token) })
    expect(await getApiKeyFromCookie()).toBe(token)
  })

  it.each(['gho_example', 'ccp-gh-v1.example'])('accepts legacy login for %s', async token => {
    getCookie.mockReturnValue({ value: encryptGitHubSession('legacy', token, true) })
    expect(await getApiKeyFromCookie()).toBe(token)
    expect(() => encryptGitHubSession('legacy', token)).toThrow()
  })

  it('keeps existing Google login API keys', async () => {
    const key = 'a'.repeat(64)
    getCookie.mockReturnValue({ value: encryptOAuthSession('google', key) })
    expect(await getApiKeyFromCookie()).toBe(key)
  })

  it('rejects tampered ciphertext', () => {
    const encrypted = encryptOAuthSession('session-123', 'github-access-token')
    const tampered = `${encrypted.slice(0, -2)}AA`

    expect(() => decryptAuthCookie(tampered)).toThrow()
  })

  it('rejects a non-hex encryption key', () => {
    vi.stubEnv('COOKIE_ENCRYPTION_SECRET', 'z'.repeat(64))

    expect(() => encryptApiKey('token')).toThrow('64 hex characters')
  })

  it('renews an existing authentication cookie when the renewal marker has expired', async () => {
    cookieGet.mockImplementation((name: string) => (
      name === 'agentapi_token' ? { value: 'encrypted-cookie' } : undefined
    ))

    await renewApiKeyCookie(cookieStore as never)

    expect(cookieSet).toHaveBeenCalledTimes(2)
    expect(cookieSet).toHaveBeenNthCalledWith(
      1,
      'agentapi_token',
      'encrypted-cookie',
      expect.objectContaining({ maxAge: 30 * 24 * 60 * 60 }),
    )
    expect(cookieSet).toHaveBeenNthCalledWith(
      2,
      'agentapi_token_renewed',
      '1',
      expect.objectContaining({ maxAge: 24 * 60 * 60 }),
    )
  })

  it('does not emit cookies again while the renewal marker is present', async () => {
    cookieGet.mockImplementation((name: string) => (
      name === 'agentapi_token' ? { value: 'encrypted-cookie' } : { value: '1' }
    ))

    await renewApiKeyCookie(cookieStore as never)

    expect(cookieSet).not.toHaveBeenCalled()
  })
})
