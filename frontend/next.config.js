const withPWA = require('next-pwa')({
  dest: 'public',
  register: true,
  skipWaiting: true,
  clientsClaim: true,
  cleanupOutdatedCaches: true,
  disable: process.env.NODE_ENV === 'development',
  cacheStartUrl: false,
  dynamicStartUrl: false,
  importScripts: ['/sw-push.js'],
  fallbacks: {
    document: '/offline',
  },
  runtimeCaching: [
    {
      // Navigations use the network without caching the response. Workbox only
      // handles them so it can serve the precached offline document on failure.
      // Authentication, API, MCP, and shared-session routes bypass the SW.
      urlPattern: ({ request, url }) => {
        if (request.mode !== 'navigate') return false

        const bypassedPaths = ['/api/', '/mcp', '/s/', '/login']
        return !bypassedPaths.some(path => url.pathname === path || url.pathname.startsWith(path))
      },
      handler: 'NetworkOnly',
      options: {
        precacheFallback: {
          fallbackURL: '/offline',
        },
      },
    },
    {
      urlPattern: ({ request, url }) =>
        !request.headers.get('accept')?.includes('text/event-stream') &&
        url.origin === self.origin &&
        url.pathname.startsWith('/_next/static/'),
      handler: 'CacheFirst',
      options: {
        cacheName: 'immutable-next-static',
        expiration: {
          maxEntries: 256,
          maxAgeSeconds: 365 * 24 * 60 * 60,
        },
      },
    },
    {
      urlPattern: ({ request, url }) => {
        if (request.headers.get('accept')?.includes('text/event-stream')) return false
        if (url.origin !== self.origin) return false

        return (
          url.pathname === '/favicon.ico' ||
          /^\/icon-\d+x\d+\.png$/.test(url.pathname) ||
          url.pathname.startsWith('/brand/')
        )
      },
      handler: 'StaleWhileRevalidate',
      options: {
        cacheName: 'static-public-assets',
        expiration: {
          maxEntries: 32,
          maxAgeSeconds: 30 * 24 * 60 * 60,
        },
      },
    },
  ],
  // manifest.json の自動生成を無効化（manifest.ts を使用）
  publicExcludes: ['!manifest.json'],
  buildExcludes: [/manifest\.json$/],
})

/** @type {import('next').NextConfig} */
const nextConfig = {
  experimental: {
    agentUpgrade: 'security',
  },
  env: {
    AGENTAPI_DEBUG: process.env.AGENTAPI_DEBUG || '',
  },
  output: 'standalone',
  outputFileTracingIncludes: {
    '/': ['./public/**/*'],
  },
  images: {
    remotePatterns: [
      {
        protocol: 'https',
        hostname: 'avatars.githubusercontent.com',
        port: '',
        pathname: '/u/**',
      },
    ],
  },
  async redirects() {
    return [
      { source: '/agents', destination: '/settings/personal/agents', permanent: false },
      { source: '/usage', destination: '/settings/personal/usage', permanent: false },
      { source: '/sandbox-policies', destination: '/settings/personal/sandbox-policies', permanent: false },
      { source: '/settings/sandbox-policies', destination: '/settings/personal/sandbox-policies', permanent: false },
      { source: '/integrations', destination: '/settings/personal/integrations', permanent: false },
    ]
  },
  async headers() {
    return [
      {
        source: '/(.*)',
        headers: [
          {
            key: 'X-Frame-Options',
            value: 'DENY',
          },
          {
            key: 'X-Content-Type-Options',
            value: 'nosniff',
          },
          {
            key: 'Referrer-Policy',
            value: 'strict-origin-when-cross-origin',
          },
          {
            key: 'Content-Security-Policy',
            value: "default-src 'self'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; connect-src 'self' https:; frame-src https:; font-src 'self' data:; object-src 'none'; base-uri 'self';",
          },
          {
            key: 'Permissions-Policy',
            value: 'camera=(), microphone=(), geolocation=(), browsing-topics=()',
          },
        ],
      },
    ];
  },
}

module.exports = withPWA(nextConfig)
