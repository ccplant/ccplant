import { retryTime } from '@/lib/github-auth-error'
import { NextRequest, NextResponse } from 'next/server'
import {
  AUTH_COOKIE_NAME,
  AUTH_COOKIE_OPTIONS,
  encryptGitHubSession,
} from '@/lib/cookie-auth'
import { getPublicBaseUrl, getPublicUrl } from '@/lib/public-url'
import { getRequestBackendBaseUrl } from '@/lib/server-backend-url'

function redirectToError(request: NextRequest, error: string, retryAt?: number) {
  const url = getPublicUrl(request, '/login/github/error')
  url.searchParams.set('error', error)
  if (retryAt) url.searchParams.set('retryAt', String(retryAt))
  const result = NextResponse.redirect(url)
  if (retryAt) {
    result.cookies.set('github_retry_at', String(retryAt), {
      path: '/api/auth/github', httpOnly: true, sameSite: 'lax',
      secure: process.env.NODE_ENV === 'production',
      maxAge: Math.ceil((retryAt - Date.now()) / 1000),
    })
  }
  return result
}

export async function GET(request: NextRequest) {
  try {
    const searchParams = request.nextUrl.searchParams
    const code = searchParams.get('code')
    const state = searchParams.get('state')

    if (!code || !state) {
      return redirectToError(request, 'missing_params')
    }

    // stateの検証（CSRF対策）
    const cookies = request.cookies
    const savedState = cookies.get('oauth_state')?.value

    if (!savedState || savedState !== state) {
      return redirectToError(request, 'invalid_state')
    }

    const backendBaseUrl = await getRequestBackendBaseUrl(request.nextUrl.hostname)
    const connectionLogin = cookies.get('oauth_connection_login')?.value === '1'
    const callbackUrl = new URL(`${backendBaseUrl}${connectionLogin ? '/auth/github-connections/callback' : '/oauth/callback'}`)
    callbackUrl.searchParams.set('code', code)
    callbackUrl.searchParams.set('state', state)
    const response = await fetch(callbackUrl, {
      method: 'GET',
      cache: 'no-store',
    })

    if (!response.ok) {
      console.error('OAuth callback error:', response.status, 'Response details omitted for security')
      if (response.status === 403) return redirectToError(request, 'forbidden')
      if (response.status === 429 || response.status >= 500) {
        return redirectToError(request, response.status === 429 ? 'limited' : 'server_error', retryTime(response))
      }
      return redirectToError(request, 'auth_failed')
    }

    const data = await response.json()
    if (
      typeof data.session_id !== 'string'
      || data.session_id.length === 0
      || typeof data.access_token !== 'string'
      || data.access_token.length === 0
    ) {
      console.error('OAuth callback returned an invalid session response')
      return redirectToError(request, 'auth_failed')
    }

    // ホームページにリダイレクト - 適切なホスト名を使用
    const redirectUrl = getPublicBaseUrl(request)
    const redirectResponse = NextResponse.redirect(new URL('/chats', redirectUrl))
    redirectResponse.cookies.set(
      AUTH_COOKIE_NAME,
      encryptGitHubSession(data.session_id, data.access_token, data.legacy_github_token === true),
      AUTH_COOKIE_OPTIONS,
    )
    redirectResponse.cookies.set('oauth_state', '', {
      httpOnly: true,
      secure: process.env.NODE_ENV === 'production',
      sameSite: 'lax',
      maxAge: 0,
      path: '/',
    })
    redirectResponse.cookies.set('oauth_connection_login', '', {
      httpOnly: true,
      secure: process.env.NODE_ENV === 'production',
      sameSite: 'lax',
      maxAge: 0,
      path: '/',
    })

    return redirectResponse
  } catch {
    console.error('OAuth callback request failed')
    return redirectToError(request, 'server_error', Date.now() + 10000)
  }
}
