import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const scriptDirectory = path.dirname(fileURLToPath(import.meta.url))
const frontendDirectory = path.join(scriptDirectory, '..')
const serviceWorkerPath = path.join(frontendDirectory, 'public', 'sw.js')

if (!fs.existsSync(serviceWorkerPath)) {
  throw new Error('public/sw.js is missing; run npm run build first')
}

const serviceWorker = fs.readFileSync(serviceWorkerPath, 'utf8')
const pushWorker = fs.readFileSync(path.join(frontendDirectory, 'public', 'sw-push.js'), 'utf8')
const pushManager = fs.readFileSync(path.join(frontendDirectory, 'src', 'utils', 'pushNotification.ts'), 'utf8')
const forbiddenFragments = [
  'NetworkFirst',
  'cacheName:"apis"',
  'cacheName:"others"',
  'cacheName:"cross-origin"',
  'networkTimeoutSeconds',
]
const requiredFragments = [
  'NetworkOnly',
  'CacheFirst',
  'immutable-next-static',
  'static-public-assets',
  'text/event-stream',
  '/sw-push.js',
  '/offline',
  'skipWaiting',
  'clientsClaim',
]

for (const fragment of forbiddenFragments) {
  if (serviceWorker.includes(fragment)) {
    throw new Error(`generated service worker contains forbidden fragment: ${fragment}`)
  }
}

for (const fragment of requiredFragments) {
  if (!serviceWorker.includes(fragment)) {
    throw new Error(`generated service worker is missing required fragment: ${fragment}`)
  }
}

for (const legacyCache of ["'apis'", "'others'", "'cross-origin'"]) {
  if (!pushWorker.includes(legacyCache)) {
    throw new Error(`push worker does not delete legacy cache: ${legacyCache}`)
  }
}

if (!pushManager.includes("serviceWorker.register('/sw.js'")) {
  throw new Error('push notifications are not using the generated PWA service worker')
}

console.log('Verified generated service worker runtime caching policy')
