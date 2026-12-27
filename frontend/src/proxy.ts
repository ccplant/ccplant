import { NextResponse } from 'next/server'
import type { NextRequest } from 'next/server'

const sessionReturnCookie = 'ccplant_login_session'
const sessionPage = /^\/sessions\/[a-zA-Z0-9_-]+\/?$/

export async function proxy(request: NextRequest) {
  const pathname = request.nextUrl.pathname
  // Dedicated PR origins expose only a fixed declaration for manifest E2E.
  if (pathname === "/.well-known/ccplant-addon.json" && request.method === "GET" &&
      /^ccplant-pr-[0-9]+\.[a-z0-9-]+\.workers\.dev$/.test(request.nextUrl.hostname)) {
    return NextResponse.json({ version: 1, permissions: { capabilities: ["schedules.read"] } })
  }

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

  // Check if user has auth token
  const authToken = request.cookies.get('agentapi_token')

  if (!authToken) {
    // If no auth token, redirect to login page
    const loginUrl = new URL('/login', request.url)
    const response = NextResponse.redirect(loginUrl)
    if (sessionPage.test(pathname) && pathname !== '/sessions/new' && pathname !== '/sessions/new/') {
      response.cookies.set(sessionReturnCookie, pathname, {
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
