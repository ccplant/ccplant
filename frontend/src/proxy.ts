import { NextResponse } from 'next/server'
import type { NextRequest } from 'next/server'

const sessionReturnCookie = 'ccplant_login_session'
const sessionPage = /^\/sessions\/[a-zA-Z0-9_-]+\/?(?:\?acpFork=[^&#?]*)?$/

export async function proxy(request: NextRequest) {
  const pathname = request.nextUrl.pathname

  // Allow access to login page, API routes and static assets
  if (
    pathname.startsWith('/login') ||
    pathname === '/s' ||
    pathname.startsWith('/s/') ||
    pathname === '/mcp' ||
    pathname.startsWith('/api/') ||
    pathname.startsWith('/_next/') ||
    pathname.startsWith('/static/') ||
    pathname === '/manifest.json' ||
    pathname === '/manifest.webmanifest' ||
    pathname === '/favicon.ico' ||
    pathname.startsWith('/brand/') ||
    /^\/icon-\d+x\d+\.png$/.test(pathname) ||
    pathname.startsWith('/icons/')
  ) {
    return NextResponse.next()
  }

  // Normalize old bookmarks before login so they use the session return flow.
  if (pathname === '/agentapi' || pathname === '/agentapi/') {
    const id = request.nextUrl.searchParams.get('session')
    if (id && id !== 'new' && /^[a-zA-Z0-9_-]+$/.test(id)) {
      const target = request.nextUrl.clone()
      target.pathname = `/sessions/${id}`
      target.searchParams.delete('session')
      return NextResponse.redirect(target)
    }
  }

  // Check if user has auth token
  const authToken = request.cookies.get('agentapi_token')

  if (!authToken) {
    // If no auth token, redirect to login page
    const loginUrl = new URL('/login', request.url)
    const response = NextResponse.redirect(loginUrl)
    if (sessionPage.test(pathname) && pathname !== '/sessions/new' && pathname !== '/sessions/new/') {
      const fork = request.nextUrl.searchParams.get('acpFork')
      const returnTo = fork ? `${pathname}?acpFork=${encodeURIComponent(fork)}` : pathname
      response.cookies.set(sessionReturnCookie, returnTo, {
        httpOnly: true,
        sameSite: 'lax',
        secure: request.nextUrl.protocol === 'https:',
        maxAge: 600,
        path: '/',
      })
    }
    return response
  }

  const pendingSession = request.cookies.get(sessionReturnCookie)?.value
  if (pendingSession && (pathname === '/' || pathname === '/chats' || pathname === '/chats/' || sessionPage.test(pathname))) {
    const shouldReturn = (pathname === '/' || pathname === '/chats' || pathname === '/chats/') && sessionPage.test(pendingSession)
    const response = shouldReturn
      ? NextResponse.redirect(new URL(pendingSession, request.url))
      : NextResponse.next()
    response.cookies.delete(sessionReturnCookie)
    return response
  }

  return NextResponse.next()
}

export const config = {
  matcher: [
    /*
     * Match all request paths except for the ones starting with:
     * - api (API routes)
     * - _next/static (static files)
     * - _next/image (image optimization files)
     * - favicon.ico (favicon file)
     * - manifest.json (PWA manifest - legacy)
     * - manifest.webmanifest (PWA manifest - dynamic)
     * - brand/ (brand logos and marks)
     * - icon-*.png (PWA icon files)
     * - icons/ (icon files)
     *
     * Shared session pages (/s/*) are public and are allowed above.
     */
    '/((?!api|mcp$|_next/static|_next/image|favicon.ico|manifest.json|manifest.webmanifest|brand/|icon-.*\\.png|icons/).*)',
  ],
}
