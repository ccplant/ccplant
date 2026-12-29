'use client'

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import Link from 'next/link'
import { ArrowLeft, Copy, LoaderCircle, TriangleAlert, X } from 'lucide-react'
import { useParams, useRouter } from 'next/navigation'
import { AddonBrokerError, AddonCapabilityBroker, isAddonRequestMessage } from '@/lib/addon-broker'
import { createCurrentDeploymentAgentAPIProxyClient, getAgentAPIProxyConfigFromStorage } from '@/lib/agentapi-proxy-client'
import type { AddonCatalogEntry, AddonResponseMessage } from '@/types/addon'
import NavigationTabs from '../../components/NavigationTabs'
import TopBar from '../../components/TopBar'
import { ResourceSidebar, getAddonAppearance } from '@/design-system'

type GeneratedSecret = { type: 'webhook'; id: string; name: string; secret: string }

// The chat route uses the user's saved endpoint. Keep deployment-local session IDs on this deployment.
const endpointError = 'チャットを開くには、接続先をこの ccplant の標準プロキシに戻してください。'
function chatUsesCurrentDeployment() {
  const { baseURL } = getAgentAPIProxyConfigFromStorage()
  return new URL(baseURL, window.location.href).href.replace(/\/$/, '') === `${window.location.origin}/api/v1`
}

export default function AddonShellPage() {
  const params = useParams<{ addon: string }>()
  const router = useRouter()
  const addonName = params.addon
  const iframeRef = useRef<HTMLIFrameElement>(null)
  const responses = useRef(new Map<string, Promise<AddonResponseMessage>>())
  const [addon, setAddon] = useState<AddonCatalogEntry | null>(null)
  const [loading, setLoading] = useState(true)
  const [frameLoaded, setFrameLoaded] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [generatedSecret, setGeneratedSecret] = useState<GeneratedSecret | null>(null)
  const api = useMemo(() => createCurrentDeploymentAgentAPIProxyClient(), [])

  useEffect(() => {
    let active = true
    setAddon(null)
    setLoading(true)
    setError(null)
    setFrameLoaded(false)
    setGeneratedSecret(null)
    responses.current.clear()
    api.getAddonCatalog().then(async (catalog) => {
      const found = catalog.addons.find((item) => item.name === addonName)
      if (!found) throw new Error('このaddonは無効か、利用権限がありません')
      if (found.capabilities.includes('schedules.openchat') && !chatUsesCurrentDeployment()) throw new Error(endpointError)
      if (new URL(found.ui_origin).origin === window.location.origin) throw new Error('Addonはccplantと別originで配信する必要があります')
      const approval = await api.validateAddonManifest(found.name)
      if (!approval.valid || !found.revision || approval.revision !== found.revision) {
        throw new Error('Addon の登録が変更されました。再読み込みしてください')
      }
      if (active) setAddon(found)
    }).catch((reason) => {
      if (active) setError(reason instanceof Error ? reason.message : 'Addonを読み込めませんでした')
    }).finally(() => {
      if (active) setLoading(false)
    })
    return () => { active = false }
  }, [addonName, api])

  useEffect(() => {
    if (!addon || addon.name !== addonName) return
    let active = true
    const broker = new AddonCapabilityBroker({
      addon,
      api,
      confirm: (message) => active && window.confirm(message),
      openSessionChat: (sessionID) => {
        if (!active) return
        if (!chatUsesCurrentDeployment()) {
          setError(endpointError)
          return
        }
        router.replace(`/sessions/${encodeURIComponent(sessionID)}`)
      },
      onGeneratedSecret: setGeneratedSecret,
    })
    const listener = (event: MessageEvent) => {
      if (event.source !== iframeRef.current?.contentWindow || event.origin !== addon.ui_origin || !isAddonRequestMessage(event.data) || event.data.addon !== addon.name) return
      let response = responses.current.get(event.data.request_id)
      if (!response) {
        response = broker.request(event.data).then((result): AddonResponseMessage => ({ version: 1, addon: addon.name, request_id: event.data.request_id, ok: true, result })).catch((reason): AddonResponseMessage => ({
          version: 1, addon: addon.name, request_id: event.data.request_id, ok: false,
          error: { code: reason instanceof AddonBrokerError ? reason.code : 'request_failed', message: reason instanceof Error ? reason.message : 'Request failed' },
        }))
        if (responses.current.size >= 256) {
          const oldest = responses.current.keys().next().value
          if (oldest) responses.current.delete(oldest)
        }
        responses.current.set(event.data.request_id, response)
      }
      void response.then((value) => {
        if (active) iframeRef.current?.contentWindow?.postMessage(value, addon.ui_origin)
      })
    }
    window.addEventListener('message', listener)
    return () => {
      active = false
      window.removeEventListener('message', listener)
    }
  }, [addon, addonName, api, router])

  const notifyReady = useCallback(() => {
    setFrameLoaded(true)
    if (!addon) return
    iframeRef.current?.contentWindow?.postMessage({ version: 1, type: 'ccplant.addon.ready', addon: addon.name, capabilities: addon.capabilities, tag_policy: addon.tag_policy, scope: addon.scope, team_id: addon.team_id, appearance: getAddonAppearance() }, addon.ui_origin)
  }, [addon])

  return (
    <main className="flex h-dvh min-h-0 flex-col overflow-hidden bg-slate-50 dark:bg-slate-950">
      <div className="shrink-0">
        <TopBar title={addon?.display_name || 'Addons'} showSettingsButton>
          <div className="md:hidden"><NavigationTabs /></div>
        </TopBar>
      </div>
      <div className="flex min-h-0 min-w-0 flex-1">
        <ResourceSidebar open={false} onClose={() => {}} navigation={<NavigationTabs />} title="Addon" className="!h-full"><p className="text-sm leading-6 text-[var(--cc-color-text-muted)]">Addon は ccplant から分離された画面で実行されます。</p></ResourceSidebar>
        <section className="relative min-h-0 min-w-0 flex-1 bg-white dark:bg-slate-950" aria-label="Addon content">
          {loading ? (
            <div className="absolute inset-0 grid place-items-center"><LoaderCircle className="h-7 w-7 animate-spin text-teal-800 dark:text-teal-300" aria-label="読み込み中" /></div>
          ) : error || !addon ? (
            <div className="absolute inset-0 grid place-items-center overflow-y-auto px-6 py-10"><div className="max-w-md text-center"><TriangleAlert className="mx-auto h-9 w-9 text-amber-500" /><h1 className="mt-4 text-xl font-semibold text-slate-950 dark:text-white">Addonを開けません</h1><p className="mt-2 text-sm text-slate-600 dark:text-slate-300">{error}</p><Link href="/addons" className="mt-6 inline-flex items-center gap-2 rounded-md bg-slate-950 px-4 py-2 text-sm font-medium text-white dark:bg-white dark:text-slate-950"><ArrowLeft className="h-4 w-4" />一覧へ戻る</Link></div></div>
          ) : (
            <>
              {!frameLoaded && <div className="absolute inset-0 z-10 grid place-items-center bg-slate-100 dark:bg-slate-950"><div className="text-center"><LoaderCircle className="mx-auto h-7 w-7 animate-spin text-teal-800 dark:text-teal-300" /><p className="mt-3 text-sm text-slate-600 dark:text-slate-300">Addonを読み込んでいます</p></div></div>}
              <iframe ref={iframeRef} src={`${addon.ui_origin}/`} title={addon.display_name} sandbox="allow-scripts allow-same-origin" referrerPolicy="no-referrer" allow="" onLoad={notifyReady} className="h-full w-full border-0" />
            </>
          )}
        </section>
      </div>
      {generatedSecret && <div className="fixed inset-0 z-50 grid place-items-center bg-slate-950/70 px-4"><section role="dialog" aria-modal="true" aria-labelledby="generated-secret-title" className="w-full max-w-lg rounded-lg bg-white p-6 shadow-2xl"><div className="flex items-start justify-between gap-4"><div><p className="text-xs font-medium text-teal-800">ccplant trusted UI</p><h2 id="generated-secret-title" className="mt-1 text-lg font-semibold text-slate-950">Webhook secretを保存してください</h2></div><button onClick={() => setGeneratedSecret(null)} className="rounded p-1 text-slate-500 hover:bg-slate-100" aria-label="閉じる"><X className="h-5 w-5" /></button></div><p className="mt-3 text-sm leading-6 text-slate-600">{generatedSecret.name} のsecretはaddonには渡されません。この画面を閉じると再表示できません。</p><div className="mt-4 flex items-center gap-2 rounded-md bg-slate-950 p-3 text-white"><code className="min-w-0 flex-1 break-all text-sm">{generatedSecret.secret}</code><button onClick={() => void navigator.clipboard.writeText(generatedSecret.secret)} className="rounded p-2 hover:bg-white/10" aria-label="secretをコピー"><Copy className="h-4 w-4" /></button></div><button onClick={() => setGeneratedSecret(null)} className="mt-5 w-full rounded-md bg-teal-800 px-4 py-2 text-sm font-medium text-white hover:bg-teal-700">保存しました</button></section></div>}
    </main>
  )
}
