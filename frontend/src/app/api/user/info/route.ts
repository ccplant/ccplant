import { authFailureMessage, retryTime } from '@/lib/github-auth-error'
import { NextRequest, NextResponse } from 'next/server'
import { getAuthSessionFromCookie } from '@/lib/cookie-auth'
import { getRequestBackendBaseUrl } from '@/lib/server-backend-url'
import { UserInfo, ProxyUserInfo } from '@/types/user'

export async function GET(request: NextRequest) {
  try {
    const authSession = await getAuthSessionFromCookie()
    if (!authSession) {
      return NextResponse.json(
        { error: 'Not authenticated' },
        { status: 401 }
      )
    }

    const backendBaseUrl = await getRequestBackendBaseUrl(request.nextUrl.hostname)
    const response = await fetch(`${backendBaseUrl}/user/info`, {
      headers: {
        Authorization: `Bearer ${authSession.access_token}`,
        Accept: 'application/json',
      },
      cache: 'no-store',
      signal: AbortSignal.timeout(10000),
    })
    if (!response.ok) {
      const status = [401, 403, 429, 503, 504].includes(response.status) ? response.status : 502
      const retryAt = retryTime(response)
      return NextResponse.json(
        { error: status === 401 ? 'Not authenticated' : authFailureMessage(status, retryAt) },
        { status, headers: status === 429 || status >= 500
          ? { 'Retry-After': String(Math.max(1, Math.ceil((retryAt - Date.now()) / 1000))) } : {} },
      )
    }

    const proxyUserInfo = await response.json() as ProxyUserInfo
    const userInfo: UserInfo = {
      type: authSession.type === 'github_oauth' ? 'github' : 'proxy',
      user: {
        authenticated: true,
        ...(authSession.type === 'github_oauth' ? { login: proxyUserInfo.username } : {}),
      },
      proxy: proxyUserInfo
    }
    return NextResponse.json(userInfo)
  } catch {
    console.error('User info request failed')
    return NextResponse.json(
      { error: authFailureMessage(503, Date.now() + 10000) },
      { status: 503, headers: { 'Retry-After': '10' } }
    )
  }
}
